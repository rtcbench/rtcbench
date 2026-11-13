package pionutil

import (
	"bytes"
	"encoding/binary"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/nack"
	"github.com/pion/interceptor/pkg/twcc"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
	"github.com/rtcbench/rtcbench/pkg/gcc"
)

type rtxDropObserver struct {
	feedback chan *rtcp.TransportLayerCC
	twccID   uint8
	interceptor.NoOp
	dropped       atomic.Bool
	droppedRepair atomic.Bool
	repair        chan rtp.Packet
	repairCount   atomic.Int32
}

type rtxNACKGate struct {
	interceptor.NoOp
	allow  atomic.Bool
	writer interceptor.RTCPWriter
}

func (g *rtxNACKGate) NewInterceptor(string) (interceptor.Interceptor, error) { return g, nil }

func (g *rtxNACKGate) BindRTCPWriter(writer interceptor.RTCPWriter) interceptor.RTCPWriter {
	g.writer = writer
	return interceptor.RTCPWriterFunc(func(packets []rtcp.Packet, attrs interceptor.Attributes) (int, error) {
		if !g.allow.Load() {
			return 0, nil
		}
		return writer.Write(packets, attrs)
	})
}

func (o *rtxDropObserver) NewInterceptor(string) (interceptor.Interceptor, error) { return o, nil }

func (o *rtxDropObserver) BindRTCPReader(reader interceptor.RTCPReader) interceptor.RTCPReader {
	return interceptor.RTCPReaderFunc(func(buf []byte, attrs interceptor.Attributes) (int, interceptor.Attributes, error) {
		n, attrs, err := reader.Read(buf, attrs)
		if err == nil {
			packets, _ := rtcp.Unmarshal(buf[:n])
			for _, packet := range packets {
				if feedback, ok := packet.(*rtcp.TransportLayerCC); ok {
					select {
					case o.feedback <- feedback:
					default:
					}
				}
			}
		}
		return n, attrs, err
	})
}
func (o *rtxDropObserver) BindLocalStream(info *interceptor.StreamInfo, writer interceptor.RTPWriter) interceptor.RTPWriter {
	for _, ext := range info.RTPHeaderExtensions {
		if ext.URI == sdp.TransportCCURI {
			o.twccID = uint8(ext.ID)
		}
	}
	return interceptor.RTPWriterFunc(func(header *rtp.Header, payload []byte, attrs interceptor.Attributes) (int, error) {
		if header.SSRC == info.SSRC && header.SequenceNumber >= 100 && header.SequenceNumber <= 180 {
			o.dropped.Store(true)
			return header.MarshalSize() + len(payload), nil
		}
		if info.SSRCRetransmission != 0 && header.SSRC == info.SSRCRetransmission {
			o.repairCount.Add(1)
			select {
			case o.repair <- rtp.Packet{Header: header.Clone(), Payload: append([]byte(nil), payload...)}:
			default:
			}
			if len(payload) >= 2 && binary.BigEndian.Uint16(payload) == 100 && !o.droppedRepair.Swap(true) {
				return header.MarshalSize() + len(payload), nil
			}
		}
		return writer.Write(header, payload, attrs)
	})
}

func TestNegotiatedRTXRetriesBeyondMediaAndRepairReplayWindows(t *testing.T) {
	newPC := func(factories []interceptor.Factory) *webrtc.PeerConnection {
		se := webrtc.SettingEngine{}
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		se.SetIncludeLoopbackCandidate(true)
		api, err := NewAPI("127.0.0.1", 98, WithInterceptors(factories), WithAPIOption(webrtc.WithSettingEngine(se)))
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
	factories, _, err := gcc.SenderFactories(nil, 1_000_000, 2_000_000)
	if err != nil {
		t.Fatal(err)
	}
	observer := &rtxDropObserver{repair: make(chan rtp.Packet, 128), feedback: make(chan *rtcp.TransportLayerCC, 1)}
	sendPC := newPC(append([]interceptor.Factory{observer}, factories...))
	generator, err := nack.NewGeneratorInterceptor(nack.GeneratorInterval(20 * time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	gate := &rtxNACKGate{}
	recvPC := newPC([]interceptor.Factory{gate, generator})
	connected := make(chan struct{})
	var once sync.Once
	sendPC.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateConnected {
			once.Do(func() { close(connected) })
		}
	})
	received := make(chan *rtp.Packet, 128)
	recvPC.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			packet, attributes, err := remote.ReadRTP()
			if err != nil {
				return
			}
			gcc.ObserveNACKRepair(attributes, packet.SSRC, packet.SequenceNumber, uint32(remote.RtxSSRC()))
			select {
			case received <- packet:
			default:
			}
		}
	})
	track, err := NewVP9RTPTrack("rtx-test")
	if err != nil {
		t.Fatal(err)
	}
	sender, err := sendPC.AddTrack(track)
	if err != nil {
		t.Fatal(err)
	}
	go ReadSenderRTCP(sender)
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
	case <-time.After(3 * time.Second):
		t.Fatal("peer connection timed out")
	}
	payload := []byte{0x0c, 0x86, 1, 2, 3}
	for sequence := uint16(99); sequence <= 260; sequence++ {
		if err := track.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: sequence, Timestamp: uint32(sequence) * 3000}, Payload: payload}); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.After(3 * time.Second)
	var mediaSSRC uint32
	for mediaSSRC == 0 {
		select {
		case packet := <-received:
			if packet.SequenceNumber == 100 {
				t.Fatal("dropped packet arrived before NACK")
			}
			if packet.SequenceNumber == 260 {
				mediaSSRC = packet.SSRC
			}
		case <-deadline:
			t.Fatal("receiver did not advance more than 64 media sequence numbers")
		}
	}
	if !observer.dropped.Load() {
		t.Fatal("loss interceptor did not drop the selected packet")
	}
	if _, err := gate.writer.Write([]rtcp.Packet{&rtcp.TransportLayerNack{MediaSSRC: mediaSSRC, Nacks: []rtcp.NackPair{{PacketID: 100}}}}, nil); err != nil {
		t.Fatal(err)
	}
	var firstRepairSequence uint16
	select {
	case repair := <-observer.repair:
		firstRepairSequence = repair.SequenceNumber
		if repair.SSRC == mediaSSRC || repair.PayloadType != 99 || len(repair.Payload) < 2 || binary.BigEndian.Uint16(repair.Payload) != 100 || !bytes.Equal(repair.Payload[2:], payload) {
			t.Fatalf("wrong RTX packet on send path: %+v", repair)
		}
	case <-deadline:
		t.Fatal("NACK did not produce negotiated RTX")
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	sequence := uint16(261)
	for missing := uint16(101); missing <= 180; missing++ {
		if _, err := gate.writer.Write([]rtcp.Packet{&rtcp.TransportLayerNack{MediaSSRC: mediaSSRC, Nacks: []rtcp.NackPair{{PacketID: missing}}}}, nil); err != nil {
			t.Fatal(err)
		}
		for advanced := false; !advanced; {
			select {
			case packet := <-received:
				if packet.SequenceNumber == 100 {
					t.Fatal("dropped first RTX arrived before retry")
				}
				advanced = packet.SequenceNumber == missing
			case <-ticker.C:
				if err := track.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: sequence, Timestamp: uint32(sequence) * 3000}, Payload: payload}); err != nil {
					t.Fatal(err)
				}
				sequence++
			case <-deadline:
				t.Fatalf("RTX %d did not advance replay window", missing)
			}
		}
	}
	var lastRepair rtp.Packet
	for len(observer.repair) > 0 {
		lastRepair = <-observer.repair
	}
	transport := lastRepair.GetExtension(observer.twccID)
	if len(transport) != 2 {
		t.Fatal("received repair lacks TWCC extension")
	}
	recorder := twcc.NewRecorder(7)
	recorder.Record(lastRepair.SSRC, binary.BigEndian.Uint16(transport), 1000)
	feedback := recorder.BuildFeedbackPacket()
	if len(feedback) != 1 {
		t.Fatal("repair did not create transport feedback")
	}
	if _, err := gate.writer.Write(feedback, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case received := <-observer.feedback:
		if received.MediaSSRC != mediaSSRC || received.BaseSequenceNumber != binary.BigEndian.Uint16(transport) {
			t.Fatal("repair feedback changed transport sequence or missed the media RTCP reader")
		}
	case <-deadline:
		t.Fatal("RTX-SSRC transport feedback did not reach sender's RTCP reader")
	}
	gate.allow.Store(true)
	if _, err := gate.writer.Write([]rtcp.Packet{&rtcp.TransportLayerNack{MediaSSRC: mediaSSRC, Nacks: []rtcp.NackPair{{PacketID: 100}}}}, nil); err != nil {
		t.Fatal(err)
	}
	var retrySequence uint16
	for retried := false; !retried; {
		select {
		case repair := <-observer.repair:
			if binary.BigEndian.Uint16(repair.Payload) == 100 {
				retrySequence, retried = repair.SequenceNumber, true
			}
		case <-deadline:
			t.Fatal("lost RTX was not retried")
		}
	}
	var repairedAt time.Time
	var settledRepairs int32
	for {
		select {
		case repaired := <-received:
			if repaired.SequenceNumber != 100 {
				continue
			}
			if repaired.SSRC != mediaSSRC || repaired.PayloadType != 98 || !bytes.Equal(repaired.Payload, payload) {
				t.Fatalf("RTX did not restore the original packet: %+v", repaired)
			}
			if uint16(retrySequence-firstRepairSequence) < 81 {
				t.Fatal("RTX retry reused a cached sequence number")
			}
			if repairedAt.IsZero() {
				repairedAt = time.Now()
			}
		case <-ticker.C:
			if !repairedAt.IsZero() && time.Since(repairedAt) >= 100*time.Millisecond && settledRepairs == 0 {
				settledRepairs = observer.repairCount.Load()
			}
			if !repairedAt.IsZero() && time.Since(repairedAt) >= 300*time.Millisecond {
				if observer.repairCount.Load() != settledRepairs {
					t.Fatalf("automatic NACK continued after repair: %d RTX packets", observer.repairCount.Load())
				}
				return
			}
			if err := track.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: sequence, Timestamp: uint32(sequence) * 3000}, Payload: payload}); err != nil {
				t.Fatal(err)
			}
			sequence++
		case <-deadline:
			t.Fatal("RTX did not survive default SRTP replay protection")
		}
	}
}
