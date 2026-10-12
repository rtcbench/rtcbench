package viewer

import (
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/rtcbench/rtcbench/pkg/pionutil"
	"github.com/rtcbench/rtcbench/pkg/vp9_stats"
)

func TestViewerPublishesDuringStallSkipsPaddingAndStops(t *testing.T) {
	newPC := func() *webrtc.PeerConnection {
		settings := webrtc.SettingEngine{}
		settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		settings.SetIncludeLoopbackCandidate(true)
		api, err := pionutil.NewAPI("127.0.0.1", 98, pionutil.WithAPIOption(webrtc.WithSettingEngine(settings)))
		if err != nil {
			t.Fatal(err)
		}
		pc, err := api.NewPeerConnection(webrtc.Configuration{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pc.Close() })
		return pc
	}
	sendPC, recvPC := newPC(), newPC()
	connected := make(chan struct{}, 1)
	sendPC.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateConnected {
			select {
			case connected <- struct{}{}:
			default:
			}
		}
	})
	track, err := pionutil.NewVP9RTPTrack("timers")
	if err != nil {
		t.Fatal(err)
	}
	sender, err := sendPC.AddTrack(track)
	if err != nil {
		t.Fatal(err)
	}
	go pionutil.ReadSenderRTCP(sender)
	samples := make(chan vp9_stats.VideoQualitySample, 64)
	pub := vp9_stats.NewPublisher(samples)
	requests := make(chan int64, 32)
	done, started := make(chan struct{}), make(chan struct{})
	finished := make(chan error, 1)
	recvPC.OnTrack(func(remote *webrtc.TrackRemote, receiver *webrtc.RTPReceiver) {
		cfg := validConfig()
		cfg.PacketsPerSample, cfg.SampleInterval = 1000, 100*time.Millisecond
		v, err := newViewer(remote, receiver, samples, "stall", &cfg, nil, pub, nil, func(now int64) { requests <- now })
		if err != nil {
			finished <- err
			return
		}
		close(started)
		finished <- v.run(done)
	})
	signal := func(from, to *webrtc.PeerConnection, description webrtc.SessionDescription) {
		gathered := webrtc.GatheringCompletePromise(from)
		if err := from.SetLocalDescription(description); err != nil {
			t.Fatal(err)
		}
		select {
		case <-gathered:
		case <-time.After(3 * time.Second):
			t.Fatal("ICE gathering timed out")
		}
		if err := to.SetRemoteDescription(*from.LocalDescription()); err != nil {
			t.Fatal(err)
		}
	}
	offer, err := sendPC.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	signal(sendPC, recvPC, offer)
	answer, err := recvPC.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	signal(recvPC, sendPC, answer)
	select {
	case <-connected:
	case <-time.After(5 * time.Second):
		t.Fatal("peers did not connect")
	}
	if err := track.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: 1, Timestamp: 90000, Marker: true}, Payload: []byte{0x4c, 0x86}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("viewer did not start")
	}
	if err := track.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, Padding: true, SequenceNumber: 2, Timestamp: 90000}, PaddingSize: 16}); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(4 * time.Second)
	var totalBytes int64
	var intervals, requestCount int
	for intervals < 2 || requestCount < 2 {
		select {
		case sample := <-samples:
			totalBytes += sample.Sample.TotalBytes
			if sample.IntervalEndUS != 0 {
				if sample.IntervalBitrate > 0 {
					intervals = 1
				} else if intervals == 1 {
					intervals = 2
				}
			}
		case <-requests:
			requestCount++
		case err := <-finished:
			t.Fatalf("viewer exited while stalled: %v", err)
		case <-deadline:
			t.Fatalf("stall did not publish or request: intervals=%d requests=%d", intervals, requestCount)
		}
	}
	close(done)
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("read deadline did not allow shutdown")
	}
	if totalBytes != 2 || len(pub.Errors()) != 0 {
		t.Fatalf("padding or timeouts counted as data/errors: bytes=%d errors=%v", totalBytes, pub.Errors())
	}
}
