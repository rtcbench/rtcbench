package gcc

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
)

type wirePacket struct {
	header  rtp.Header
	payload []byte
}

func paddedStream(t *testing.T, info *interceptor.StreamInfo) (*BandwidthEstimator, interceptor.RTPWriter, *[]wirePacket) {
	e, err := NewTunedBandwidthEstimator(withoutProbing(), 1_000_000, 10_000_000)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	var wire []wirePacket
	writer := e.AddStream(info, interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
		wire = append(wire, wirePacket{h.Clone(), append([]byte(nil), p...)})
		return h.MarshalSize() + len(p) + int(h.PaddingSize), nil
	}))
	return e, writer, &wire
}

func rtxInfo() *interceptor.StreamInfo {
	return &interceptor.StreamInfo{SSRC: 1, SSRCRetransmission: 2, PayloadTypeRetransmission: 97, RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{URI: sdp.TransportCCURI, ID: 5}}}
}

func writeMedia(t *testing.T, writer interceptor.RTPWriter, seq uint16, size int) []byte {
	payload := bytes.Repeat([]byte{byte(seq)}, size)
	if _, err := writer.Write(&rtp.Header{Version: 2, SSRC: 1, PayloadType: 96, SequenceNumber: seq, Timestamp: 9000}, payload, nil); err != nil {
		t.Fatal(err)
	}
	return payload
}

func TestPadSendsChromiumRTXPadding(t *testing.T) {
	e, writer, wire := paddedStream(t, rtxInfo())
	if e.Pad(1000) != 0 {
		t.Fatal("padded before any media")
	}
	large := writeMedia(t, writer, 100, 1200)
	writeMedia(t, writer, 101, 500) // more than 100 bytes smaller: the 1200-byte packet stays the padding source
	*wire = (*wire)[:0]
	for _, tc := range []struct{ request, copies, plain int }{
		{625, 1, 0},  // 5 ms at 1 Mbps: one copy of the recent large packet
		{187, 0, 1},  // a 1202-byte copy would overshoot 3x: one 255-byte padding packet
		{1875, 2, 0}, // two copies
	} {
		before := len(*wire)
		sent := e.Pad(tc.request)
		copies, plain, size := 0, 0, 0
		for _, p := range (*wire)[before:] {
			if p.header.SSRC != 2 || p.header.PayloadType != 97 || len(p.header.GetExtension(5)) != 2 {
				t.Fatalf("padding header %+v", p.header)
			}
			if p.header.Padding {
				if p.header.PaddingSize != 255 || len(p.payload) != 0 || len(p.header.Extensions) != 1 || p.header.Marker {
					t.Fatalf("plain padding %+v", p.header)
				}
				plain++
			} else {
				if binary.BigEndian.Uint16(p.payload) != 100 || !bytes.Equal(p.payload[2:], large) {
					t.Fatal("payload padding is not the recent large packet")
				}
				copies++
			}
			size += p.header.MarshalSize() + len(p.payload) + int(p.header.PaddingSize)
		}
		if copies != tc.copies || plain != tc.plain || sent != size {
			t.Fatalf("Pad(%d): copies=%d plain=%d sent=%d wire=%d", tc.request, copies, plain, sent, size)
		}
	}
	for i := 1; i < len(*wire); i++ {
		if (*wire)[i].header.SequenceNumber != (*wire)[i-1].header.SequenceNumber+1 {
			t.Fatal("RTX sequence numbers not consecutive")
		}
	}
}

func TestPadNeedsRTXAndTransportSequenceNumbers(t *testing.T) {
	for _, info := range []*interceptor.StreamInfo{
		{SSRC: 1, RTPHeaderExtensions: rtxInfo().RTPHeaderExtensions},
		{SSRC: 1, SSRCRetransmission: 2, PayloadTypeRetransmission: 97},
	} {
		e, writer, _ := paddedStream(t, info)
		writeMedia(t, writer, 1, 1200)
		if e.Pad(1000) != 0 {
			t.Fatalf("padded without RTX or transport-wide sequence numbers: %+v", info)
		}
	}
}

func TestPaddingForwardsToCurrentEstimator(t *testing.T) {
	var padding Padding
	if padding.Pad(1000) != 0 {
		t.Fatal("padded without an estimator")
	}
	receiving, err := NewBandwidthEstimator(1_000_000, 10_000_000)
	if err != nil {
		t.Fatal(err)
	}
	defer receiving.Close()
	receiving.PadThrough(&padding)
	receiving.AddStream(&interceptor.StreamInfo{SSRC: 3}, interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
		return len(p), nil
	}))
	e, err := NewBandwidthEstimator(1_000_000, 10_000_000)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.PadThrough(&padding)
	writer := e.AddStream(rtxInfo(), interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
		return len(p), nil
	}))
	// A connection without a stream that can pad must not take over the requests.
	receiving.AddStream(&interceptor.StreamInfo{SSRC: 4}, interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
		return len(p), nil
	}))
	writeMedia(t, writer, 1, 1200)
	if padding.Pad(625) == 0 {
		t.Fatal("padding request not forwarded to the sending connection")
	}
}

func TestRetransmissionsSpendPaddingBudget(t *testing.T) {
	e, writer, wire := paddedStream(t, rtxInfo())
	writeMedia(t, writer, 100, 1200)
	repair := make([]byte, 2+1200)
	binary.BigEndian.PutUint16(repair, 100)
	if _, err := writer.Write(&rtp.Header{Version: 2, SSRC: 2, PayloadType: 97, SequenceNumber: 7, Timestamp: 9000}, repair, nil); err != nil {
		t.Fatal(err)
	}
	repairSize := (*wire)[len(*wire)-1].header.MarshalSize() + len(repair)
	before := len(*wire)
	got := e.Pad(2000)
	padded := 0
	for _, p := range (*wire)[before:] {
		padded += p.header.MarshalSize() + len(p.payload) + int(p.header.PaddingSize)
	}
	if padded == 0 || got != repairSize+padded || padded >= 2000 {
		t.Fatalf("Pad(2000)=%d after a %d-byte retransmission, padding=%d", got, repairSize, padded)
	}
	before = len(*wire)
	if got := e.Pad(100); len(*wire) != before+1 || got != (*wire)[before].header.MarshalSize()+255 {
		t.Fatalf("retransmission counted twice: Pad(100)=%d", got)
	}
}

func TestSendCountsSeparateMediaFromRetransmissions(t *testing.T) {
	e, writer, wire := paddedStream(t, rtxInfo())
	writeMedia(t, writer, 100, 1200)
	media := (*wire)[0].header.MarshalSize() + 1200
	repair := make([]byte, 2+1200)
	binary.BigEndian.PutUint16(repair, 100)
	if _, err := writer.Write(&rtp.Header{Version: 2, SSRC: 2, PayloadType: 97, SequenceNumber: 7, Timestamp: 9000}, repair, nil); err != nil {
		t.Fatal(err)
	}
	repaired := (*wire)[1].header.MarshalSize() + len(repair)
	if e.Pad(5000) <= repaired {
		t.Fatal("no padding sent")
	}
	var padding Padding
	e.PadThrough(&padding)
	padding.set(e)
	if m, r := padding.SendCounts(); m != int64(media) || r != int64(repaired) {
		t.Fatalf("SendCounts=(%d, %d) want (%d, %d): padding is neither", m, r, media, repaired)
	}
}
