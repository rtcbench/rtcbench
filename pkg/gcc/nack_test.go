package gcc

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/cc"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
)

func TestNACKRetransmissionGetsFreshTWCCAndEstimatorHistory(t *testing.T) {
	factories, _, err := SenderFactories(nil, 1_000_000, 2_000_000)
	if err != nil {
		t.Fatal(err)
	}
	var estimator *BandwidthEstimator
	for _, factory := range factories {
		if factory, ok := factory.(*cc.InterceptorFactory); ok {
			factory.OnNewPeerConnection(func(_ string, e cc.BandwidthEstimator) { estimator = e.(*BandwidthEstimator) })
		}
	}
	chain, err := BuildRegistry(factories).Build("nack-regression")
	if err != nil {
		t.Fatal(err)
	}
	defer chain.Close()
	if estimator == nil {
		t.Fatal("sender chain did not create its bandwidth estimator")
	}
	written := make(chan rtp.Packet, 2)
	info := &interceptor.StreamInfo{
		SSRC: 55, PayloadType: 98, MimeType: "video/VP9", ClockRate: 90000,
		RTCPFeedback:        []interceptor.RTCPFeedback{{Type: "nack"}},
		RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{ID: 3, URI: sdp.TransportCCURI}},
	}
	writer := chain.BindLocalStream(info, interceptor.RTPWriterFunc(func(header *rtp.Header, payload []byte, _ interceptor.Attributes) (int, error) {
		written <- rtp.Packet{Header: header.Clone(), Payload: append([]byte(nil), payload...)}
		return header.MarshalSize() + len(payload), nil
	}))
	defer chain.UnbindLocalStream(info)
	payload := []byte{1, 2, 3, 4}
	if _, err := writer.Write(&rtp.Header{Version: 2, SSRC: info.SSRC, PayloadType: info.PayloadType, SequenceNumber: 100}, payload, nil); err != nil {
		t.Fatal(err)
	}
	original := <-written
	raw, err := rtcp.Marshal([]rtcp.Packet{&rtcp.TransportLayerNack{SenderSSRC: 66, MediaSSRC: info.SSRC, Nacks: []rtcp.NackPair{{PacketID: 100}}}})
	if err != nil {
		t.Fatal(err)
	}
	reader := chain.BindRTCPReader(interceptor.RTCPReaderFunc(func(buf []byte, attrs interceptor.Attributes) (int, interceptor.Attributes, error) {
		return copy(buf, raw), attrs, nil
	}))
	if _, _, err := reader.Read(make([]byte, 1500), nil); err != nil {
		t.Fatal(err)
	}
	var retransmitted rtp.Packet
	select {
	case retransmitted = <-written:
	case <-time.After(time.Second):
		t.Fatal("NACK did not retransmit the cached packet")
	}
	if retransmitted.SequenceNumber != original.SequenceNumber || retransmitted.SSRC != original.SSRC || !bytes.Equal(retransmitted.Payload, original.Payload) {
		t.Fatal("NACK retransmission changed the media packet")
	}
	first, second := original.GetExtension(3), retransmitted.GetExtension(3)
	if len(first) != 2 || len(second) != 2 {
		t.Fatal("media or retransmission lacks the negotiated TWCC extension")
	}
	firstSequence, secondSequence := binary.BigEndian.Uint16(first), binary.BigEndian.Uint16(second)
	if secondSequence != firstSequence+1 {
		t.Fatalf("retransmission reused transport sequence: original=%d retransmit=%d", firstSequence, secondSequence)
	}
	estimator.mu.Lock()
	firstSent, secondSent := estimator.history.get(int64(firstSequence)), estimator.history.get(int64(secondSequence))
	count := len(estimator.sent.points[estimator.sent.head:])
	estimator.mu.Unlock()
	if firstSent == nil || secondSent == nil || firstSent.size != secondSent.size || count != 2 {
		t.Fatalf("retransmission bypassed send accounting: first=%+v second=%+v count=%d", firstSent, secondSent, count)
	}
}
