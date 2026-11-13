package gcc_test

import (
	"encoding/binary"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/rtcbench/rtcbench/pkg/gcc"
	"github.com/rtcbench/rtcbench/pkg/pionutil"
)

type rtxLossInterceptor struct {
	interceptor.NoOp
	rtxCopies atomic.Int32
}

func (l *rtxLossInterceptor) NewInterceptor(string) (interceptor.Interceptor, error) { return l, nil }

func (l *rtxLossInterceptor) BindLocalStream(info *interceptor.StreamInfo, writer interceptor.RTPWriter) interceptor.RTPWriter {
	return interceptor.RTPWriterFunc(func(header *rtp.Header, payload []byte, attributes interceptor.Attributes) (int, error) {
		if header.SSRC == info.SSRC && header.SequenceNumber >= 100 && header.SequenceNumber <= 102 {
			return header.MarshalSize() + len(payload), nil
		}
		if info.SSRCRetransmission != 0 && header.SSRC == info.SSRCRetransmission && len(payload) >= 2 &&
			binary.BigEndian.Uint16(payload) == 101 && l.rtxCopies.Add(1) == 1 {
			return header.MarshalSize() + len(payload), nil
		}
		return writer.Write(header, payload, attributes)
	})
}

func TestViewerNeverNACKsTheRepairStream(t *testing.T) {
	settings := webrtc.SettingEngine{}
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	settings.SetIncludeLoopbackCandidate(true)
	factories, _, err := gcc.SenderFactories(nil, 1_000_000, 2_000_000)
	if err != nil {
		t.Fatal(err)
	}
	loss := &rtxLossInterceptor{}
	sendAPI, err := pionutil.NewAPI("127.0.0.1", 98, pionutil.WithInterceptors(append([]interceptor.Factory{loss}, factories...)), pionutil.WithAPIOption(webrtc.WithSettingEngine(settings)))
	if err != nil {
		t.Fatal(err)
	}
	recvAPI, err := pionutil.NewAPI("127.0.0.1", 98, pionutil.WithAPIOption(webrtc.WithSettingEngine(settings)))
	if err != nil {
		t.Fatal(err)
	}
	sendPC, err := sendAPI.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer sendPC.Close()
	recvPC, err := recvAPI.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer recvPC.Close()
	var mediaSSRC, rtxSSRC atomic.Uint32
	recvPC.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		mediaSSRC.Store(uint32(remote.SSRC()))
		for {
			packet, attributes, err := remote.ReadRTP()
			if err != nil {
				return
			}
			rtxSSRC.Store(uint32(remote.RtxSSRC()))
			gcc.ObserveNACKRepair(attributes, packet.SSRC, packet.SequenceNumber, uint32(remote.RtxSSRC()))
		}
	})
	track, err := pionutil.NewVP9RTPTrack("rtx")
	if err != nil {
		t.Fatal(err)
	}
	sender, err := sendPC.AddTrack(track)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	nackSSRCs := map[uint32]int{}
	nackedSequences := map[uint16]int{}
	go func() {
		for {
			packets, _, err := sender.ReadRTCP()
			if err != nil {
				return
			}
			mu.Lock()
			for _, packet := range packets {
				if nack, ok := packet.(*rtcp.TransportLayerNack); ok {
					nackSSRCs[nack.MediaSSRC]++
					for _, pair := range nack.Nacks {
						pair.Range(func(sequence uint16) bool { nackedSequences[sequence]++; return true })
					}
				}
			}
			mu.Unlock()
		}
	}()
	connected := make(chan struct{})
	var once sync.Once
	sendPC.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateConnected {
			once.Do(func() { close(connected) })
		}
	})
	signal := func(from, to *webrtc.PeerConnection, description webrtc.SessionDescription) {
		gathered := webrtc.GatheringCompletePromise(from)
		if err := from.SetLocalDescription(description); err != nil {
			t.Fatal(err)
		}
		<-gathered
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
	payload := []byte{0x0c, 0x86, 1, 2, 3}
	sequence := uint16(90)
	for end := time.Now().Add(1500 * time.Millisecond); time.Now().Before(end); sequence++ {
		if err := track.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: sequence, Timestamp: uint32(sequence) * 3000}, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if loss.rtxCopies.Load() < 2 || rtxSSRC.Load() == 0 {
		t.Fatalf("lost repair was not requested again: copies=%d rtx=%d", loss.rtxCopies.Load(), rtxSSRC.Load())
	}
	if nackSSRCs[rtxSSRC.Load()] != 0 || nackSSRCs[mediaSSRC.Load()] == 0 {
		t.Fatalf("NACKs by SSRC: %v (media %d, repair %d)", nackSSRCs, mediaSSRC.Load(), rtxSSRC.Load())
	}
	for _, repaired := range []uint16{100, 102} {
		if nackedSequences[repaired] > 3 {
			t.Fatalf("repaired sequence %d NACKed %d times", repaired, nackedSequences[repaired])
		}
	}
}
