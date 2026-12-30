package gcc

import (
	"reflect"
	"testing"

	"github.com/pion/rtp"
)

// TestRecentPacketMatchesClone checks that the stored recent large packet
// round-trips to the same header and payload as Header.Clone.
func TestRecentPacketMatchesClone(t *testing.T) {
	for _, h := range []rtp.Header{
		{Version: 2, Marker: true, PayloadType: 98, SequenceNumber: 65535, Timestamp: 1 << 31, SSRC: 7, CSRC: []uint32{1, 2}},
		{Version: 2, PayloadType: 98, SequenceNumber: 9, Timestamp: 3, SSRC: 7},
	} {
		for _, ext := range []struct {
			id      uint8
			payload []byte
		}{{3, []byte{0, 42}}, {4, []byte("mid0")}, {10, []byte("r1")}} {
			if err := h.SetExtension(ext.id, ext.payload); err != nil {
				t.Fatal(err)
			}
		}
		var r recentPacket
		payload := []byte{1, 2, 3, 4, 5}
		r.set(&h, payload)
		payload[0] = 9 // the caller may reuse its buffer
		got := r.packet()
		want := h.Clone()
		if !r.valid || r.sequenceNumber != h.SequenceNumber || !reflect.DeepEqual(got.Header, want) || !reflect.DeepEqual(got.Payload, []byte{1, 2, 3, 4, 5}) {
			t.Fatalf("recent packet\n got %+v %v\nwant %+v", got.Header, got.Payload, want)
		}
	}
}
