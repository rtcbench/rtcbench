package pionutil

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

func TestNewAPIWithInterceptorsFeedback(t *testing.T) {
	for _, option := range []Option{WithInterceptors(nil), WithKeyframeRequested(&atomic.Bool{})} {
		api, err := NewAPI("127.0.0.1", 98, option)
		if err != nil {
			t.Fatal(err)
		}
		pc, err := api.NewPeerConnection(webrtc.Configuration{})
		if err != nil {
			t.Fatal(err)
		}
		defer pc.Close()
		track, err := NewVP9RTPTrack("test")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pc.AddTrack(track); err != nil {
			t.Fatal(err)
		}
		offer, err := pc.CreateOffer(nil)
		if err != nil {
			t.Fatal(err)
		}
		var feedback []string
		for _, line := range strings.Split(offer.SDP, "\r\n") {
			if strings.HasPrefix(line, "a=rtcp-fb:") {
				feedback = append(feedback, line)
			}
		}
		want := []string{"a=rtcp-fb:98 goog-remb", "a=rtcp-fb:98 transport-cc", "a=rtcp-fb:98 ccm fir", "a=rtcp-fb:98 nack", "a=rtcp-fb:98 nack pli"}
		if strings.Join(feedback, "\n") != strings.Join(want, "\n") {
			t.Errorf("offer feedback %q, want %q", feedback, want)
		}
		if !strings.Contains(offer.SDP, "a=rtpmap:99 rtx/90000\r\n") {
			t.Errorf("offer without RTX on 99")
		}
	}
}

func TestKeyframeOptionPreservesDefaultInterceptors(t *testing.T) {
	requested := &atomic.Bool{}
	newPC := func(opts ...Option) *webrtc.PeerConnection {
		se := webrtc.SettingEngine{}
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		se.SetIncludeLoopbackCandidate(true)
		opts = append(opts, WithAPIOption(webrtc.WithSettingEngine(se)))
		api, err := NewAPI("127.0.0.1", 98, opts...)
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
	sendPC := newPC(WithKeyframeRequested(requested))
	recvPC := newPC()
	track, err := NewVP9RTPTrack("test")
	if err != nil {
		t.Fatal(err)
	}
	sender, err := sendPC.AddTrack(track)
	if err != nil {
		t.Fatal(err)
	}
	go ReadSenderRTCP(sender)
	gotPacket := make(chan uint16, 8)
	gotReport := make(chan struct{}, 1)
	remoteSSRC := make(chan uint32, 1)
	recvPC.OnTrack(func(remote *webrtc.TrackRemote, receiver *webrtc.RTPReceiver) {
		remoteSSRC <- uint32(remote.SSRC())
		go func() {
			for {
				packets, _, err := receiver.ReadRTCP()
				if err != nil {
					return
				}
				for _, packet := range packets {
					if _, ok := packet.(*rtcp.SenderReport); ok {
						select {
						case gotReport <- struct{}{}:
						default:
						}
					}
				}
			}
		}()
		for {
			packet, _, err := remote.ReadRTP()
			if err != nil {
				return
			}
			select {
			case gotPacket <- packet.SequenceNumber:
			default:
			}
		}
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
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(3 * time.Second)
	var ssrc uint32
	seqNo := uint16(10)
	for ssrc == 0 {
		select {
		case ssrc = <-remoteSSRC:
		case <-ticker.C:
			if err := track.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: seqNo, Timestamp: 90000}, Payload: []byte{0x0c, 0x86}}); err != nil {
				t.Fatal(err)
			}
			seqNo++
		case <-deadline:
			t.Fatal("media did not arrive")
		}
	}
	var firstSeq uint16
	select {
	case firstSeq = <-gotPacket:
	case <-deadline:
		t.Fatal("first packet was not read")
	}
	if err := recvPC.WriteRTCP([]rtcp.Packet{
		&rtcp.PictureLossIndication{MediaSSRC: ssrc},
		&rtcp.TransportLayerNack{MediaSSRC: ssrc, Nacks: []rtcp.NackPair{{PacketID: firstSeq}}},
	}); err != nil {
		t.Fatal(err)
	}
	var retransmitted, reported bool
	for !requested.Load() || !retransmitted || !reported {
		select {
		case seq := <-gotPacket:
			retransmitted = retransmitted || seq == firstSeq
		case <-gotReport:
			reported = true
		case <-ticker.C:
			if err := track.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: seqNo, Timestamp: 90000}, Payload: []byte{0x0c, 0x86}}); err != nil {
				t.Fatal(err)
			}
			seqNo++
		case <-deadline:
			t.Fatalf("requested=%v retransmitted=%v reported=%v", requested.Load(), retransmitted, reported)
		}
	}
}

func TestReadSenderRTCPExitsOnClose(t *testing.T) {
	api, err := NewAPI("127.0.0.1", 98)
	if err != nil {
		t.Fatal(err)
	}
	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	track, err := NewVP9RTPTrack("test")
	if err != nil {
		t.Fatal(err)
	}
	sender, err := pc.AddTrack(track)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		ReadSenderRTCP(sender)
		close(done)
	}()
	if err := pc.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("ReadSenderRTCP did not exit")
	}
}
