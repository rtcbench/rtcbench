package gcc

import (
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
)

func TestNACKRepairFiltersOnlyRecoveredPacketsAndPreservesOtherRTCP(t *testing.T) {
	instance, _ := (NACKRepairFactory{}).NewInterceptor("test")
	r := instance.(*nackRepairInterceptor)
	defer r.Close()
	reader := r.BindRemoteStream(&interceptor.StreamInfo{}, interceptor.RTPReaderFunc(func(_ []byte, attrs interceptor.Attributes) (int, interceptor.Attributes, error) {
		return 0, attrs, nil
	}))
	_, attrs, _ := reader.Read(nil, interceptor.Attributes{webrtc.AttributeRtxSsrc: uint32(99)})
	ObserveNACKRepair(attrs, 55, 100, 99)
	_, mediaAttrs, _ := reader.Read(nil, nil)
	ObserveNACKRepair(mediaAttrs, 55, 101, 99)
	var written []rtcp.Packet
	writer := r.BindRTCPWriter(interceptor.RTCPWriterFunc(func(packets []rtcp.Packet, _ interceptor.Attributes) (int, error) {
		written = packets
		return len(packets), nil
	}))
	nack := &rtcp.TransportLayerNack{SenderSSRC: 1, MediaSSRC: 55, Nacks: rtcp.NackPairsFromSequenceNumbers([]uint16{100, 101, 120})}
	other := &rtcp.TransportLayerNack{MediaSSRC: 56, Nacks: rtcp.NackPairsFromSequenceNumbers([]uint16{100})}
	pli := &rtcp.PictureLossIndication{MediaSSRC: 55}
	if _, err := writer.Write([]rtcp.Packet{nack, other, pli}, nil); err != nil {
		t.Fatal(err)
	}
	if len(written) != 3 || written[1] != other || written[2] != pli {
		t.Fatal("filter changed unrelated RTCP or another media stream")
	}
	filtered := written[0].(*rtcp.TransportLayerNack)
	var missing []uint16
	for _, pair := range filtered.Nacks {
		pair.Range(func(sequence uint16) bool { missing = append(missing, sequence); return true })
	}
	if len(missing) != 2 || missing[0] != 101 || missing[1] != 120 || filtered.SenderSSRC != 1 {
		t.Fatalf("incorrect partial NACK: %+v", filtered)
	}
	if nack.Nacks[0].PacketID != 100 {
		t.Fatal("filter mutated the producer's NACK")
	}
	written = nil
	if _, err := writer.Write([]rtcp.Packet{&rtcp.TransportLayerNack{MediaSSRC: 55, Nacks: []rtcp.NackPair{{PacketID: 100}}}}, nil); err != nil || written != nil {
		t.Fatal("fully repaired NACK reached the transport")
	}
}

func TestNACKRepairExpiresBoundsAndKeepsConnectionsSeparate(t *testing.T) {
	instance, _ := (NACKRepairFactory{}).NewInterceptor("first")
	r := instance.(*nackRepairInterceptor)
	defer r.Close()
	attrs := interceptor.Attributes{nackRepairAttribute: r, webrtc.AttributeRtxSsrc: uint32(99)}
	for sequence := uint16(65000); sequence != 1000; sequence++ {
		ObserveNACKRepair(attrs, 55, sequence, 99)
	}
	if len(r.streams[55].packets) > 1024 {
		t.Fatalf("unbounded repair history: %d", len(r.streams[55].packets))
	}
	if _, stale := r.streams[55].packets[65000]; stale {
		t.Fatal("repair history did not expire across sequence wrap")
	}
	r.streams[55].packets[999] = time.Now().Add(-3 * time.Second)
	writes := 0
	sink := interceptor.RTCPWriterFunc(func(_ []rtcp.Packet, _ interceptor.Attributes) (int, error) { writes++; return 1, nil })
	packet := []rtcp.Packet{&rtcp.TransportLayerNack{MediaSSRC: 55, Nacks: []rtcp.NackPair{{PacketID: 999}}}}
	if _, err := r.BindRTCPWriter(sink).Write(packet, nil); err != nil || writes != 1 {
		t.Fatal("expired repair suppressed a new NACK")
	}
	second, _ := (NACKRepairFactory{}).NewInterceptor("second")
	defer second.Close()
	ObserveNACKRepair(attrs, 55, 999, 99)
	if _, err := second.BindRTCPWriter(sink).Write(packet, nil); err != nil || writes != 2 {
		t.Fatal("one connection's repair suppressed another connection")
	}
	r.UnbindRemoteStream(&interceptor.StreamInfo{SSRC: 55})
	if len(r.streams) != 0 {
		t.Fatal("unbound stream retained repair history")
	}
	r.Close()
	ObserveNACKRepair(attrs, 55, 999, 99)
	if len(r.streams) != 0 {
		t.Fatal("closed filter accepted a repair")
	}
}

func TestNACKRepairEvictsOldestSequenceWhenTimestampsMatch(t *testing.T) {
	instance, _ := (NACKRepairFactory{}).NewInterceptor("equal-timestamps")
	r := instance.(*nackRepairInterceptor)
	defer r.Close()
	now := time.Now()
	const first uint16 = 65000
	stream := &repairedStream{packets: make(map[uint16]time.Time), swept: now, seen: true}
	for offset := uint16(0); offset < 1024; offset++ {
		stream.latest = first + offset
		stream.packets[stream.latest] = now
	}
	r.streams[55] = stream
	attrs := interceptor.Attributes{nackRepairAttribute: r, webrtc.AttributeRtxSsrc: uint32(99)}
	ObserveNACKRepair(attrs, 55, stream.latest+1, 99)
	if _, exists := stream.packets[first]; exists {
		t.Fatal("oldest sequence retained when repair timestamps are equal")
	}
	if len(stream.packets) != 1024 {
		t.Fatalf("repair history size = %d, want 1024", len(stream.packets))
	}
}

func TestTWCCRepairFeedbackUsesAssociatedMediaSSRC(t *testing.T) {
	instance, _ := (NACKRepairFactory{}).NewInterceptor("feedback")
	r := instance.(*nackRepairInterceptor)
	defer r.Close()
	ObserveNACKRepair(interceptor.Attributes{nackRepairAttribute: r}, 55, 100, 99)
	ObserveNACKRepair(interceptor.Attributes{nackRepairAttribute: r}, 56, 200, 100)
	var written []rtcp.Packet
	writer := r.BindRTCPWriter(interceptor.RTCPWriterFunc(func(packets []rtcp.Packet, _ interceptor.Attributes) (int, error) {
		written = packets
		return len(packets), nil
	}))
	feedback := &rtcp.TransportLayerCC{MediaSSRC: 99, SenderSSRC: 7, BaseSequenceNumber: 123, PacketStatusCount: 1, ReferenceTime: 5, FbPktCount: 9, PacketChunks: []rtcp.PacketStatusChunk{&rtcp.RunLengthChunk{PacketStatusSymbol: 1, RunLength: 1}}, RecvDeltas: []*rtcp.RecvDelta{{Delta: 250}}}
	other := &rtcp.TransportLayerCC{MediaSSRC: 101}
	primary := &rtcp.TransportLayerCC{MediaSSRC: 56}
	zero := &rtcp.TransportLayerCC{}
	_, err := writer.Write([]rtcp.Packet{feedback, other, primary, zero}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := written[0].(*rtcp.TransportLayerCC)
	if got.MediaSSRC != 55 || feedback.MediaSSRC != 99 || got.SenderSSRC != 7 || got.BaseSequenceNumber != 123 || got.PacketStatusCount != 1 || got.ReferenceTime != 5 || got.FbPktCount != 9 || got.PacketChunks[0] != feedback.PacketChunks[0] || got.RecvDeltas[0] != feedback.RecvDeltas[0] || written[1] != other || written[2] != primary || written[3] != zero {
		t.Fatal("feedback routing changed measurements, input, or unrelated streams")
	}
	r.UnbindRemoteStream(&interceptor.StreamInfo{SSRC: 99})
	_, _ = writer.Write([]rtcp.Packet{feedback}, nil)
	if written[0] != feedback {
		t.Fatal("unbound repair SSRC retained feedback association")
	}
}
