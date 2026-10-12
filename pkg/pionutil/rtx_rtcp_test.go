package pionutil

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
)

// Transport feedback names the SSRC of the last packet it covers, so with RTX padding much of it is
// addressed to the RTX SSRC. Stock pion drops RTCP for that SSRC; third_party/pion-webrtc/rtx-rtcp.patch
// makes the sender read it.
func TestSenderReadsRTCPForItsRTXSSRC(t *testing.T) {
	newPC := func() *webrtc.PeerConnection {
		se := webrtc.SettingEngine{}
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		se.SetIncludeLoopbackCandidate(true)
		api, err := NewAPI("127.0.0.1", 98, WithAPIOption(webrtc.WithSettingEngine(se)))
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
	track, err := NewVP9RTPTrack("rtx-rtcp")
	if err != nil {
		t.Fatal(err)
	}
	sender, err := sendPC.AddTrack(track)
	if err != nil {
		t.Fatal(err)
	}
	rtxSSRC := uint32(sender.GetParameters().Encodings[0].RTX.SSRC)
	if rtxSSRC == 0 {
		t.Fatal("RTX was not negotiated")
	}
	connected := make(chan struct{})
	receiverConnected := make(chan struct{})
	var once sync.Once
	var receiverOnce sync.Once
	recvPC.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateConnected {
			receiverOnce.Do(func() { close(receiverConnected) })
		}
	})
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
		t.Fatal("peer connection timed out")
	}
	select {
	case <-receiverConnected:
	case <-time.After(5 * time.Second):
		t.Fatal("receiver DTLS transport timed out")
	}

	// The receiver reports on the RTX stream it was told about.
	found := make(chan struct{})
	go func() {
		buf := make([]byte, 1500)
		for {
			n, _, err := sender.Read(buf)
			if err != nil {
				return
			}
			packets, err := rtcp.Unmarshal(buf[:n])
			if err != nil {
				continue
			}
			for _, packet := range packets {
				if slices.Contains(packet.DestinationSSRC(), rtxSSRC) {
					close(found)
					return
				}
			}
		}
	}()
	if err := recvPC.WriteRTCP([]rtcp.Packet{&rtcp.ReceiverReport{
		SSRC: 1, Reports: []rtcp.ReceptionReport{{SSRC: rtxSSRC}},
	}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-found:
	case <-time.After(10 * time.Second):
		t.Fatal("sender never read RTCP addressed to its RTX SSRC; is pion built from third_party/pion-webrtc?")
	}
}
