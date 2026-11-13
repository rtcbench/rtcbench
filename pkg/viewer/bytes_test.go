package viewer

import (
	"sync"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/rtcbench/rtcbench/pkg/vp9_stats"
)

type scriptedRead struct {
	packet     rtp.Packet
	attributes interceptor.Attributes
}

type scriptedTrack struct {
	mu    sync.Mutex
	reads []scriptedRead
}

type readTimeout struct{}

func (readTimeout) Error() string   { return "timeout" }
func (readTimeout) Timeout() bool   { return true }
func (readTimeout) Temporary() bool { return true }

func (t *scriptedTrack) SSRC() webrtc.SSRC               { return 1 }
func (t *scriptedTrack) RtxSSRC() webrtc.SSRC            { return 7 }
func (t *scriptedTrack) SetReadDeadline(time.Time) error { return nil }

func (t *scriptedTrack) Read(buf []byte) (int, interceptor.Attributes, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.reads) == 0 {
		time.Sleep(5 * time.Millisecond)
		return 0, nil, readTimeout{}
	}
	next := t.reads[0]
	t.reads = t.reads[1:]
	raw, err := next.packet.Marshal()
	if err != nil {
		return 0, nil, err
	}
	return copy(buf, raw), next.attributes, nil
}

func TestViewerCountsPayloadBytesLikeBytesReceived(t *testing.T) {
	header := func(seq uint16, payloadType uint8) rtp.Header {
		return rtp.Header{Version: 2, SSRC: 1, SequenceNumber: seq, Timestamp: 90000, PayloadType: payloadType, Marker: true}
	}
	repair := interceptor.Attributes{webrtc.AttributeRtxSsrc: uint32(7)}
	track := &scriptedTrack{reads: []scriptedRead{
		{rtp.Packet{Header: header(1, 98), Payload: []byte{0x0c, 0x86, 1, 2}}, nil},
		{rtp.Packet{Header: header(1, 98), Payload: []byte{0x0c, 0x86, 1, 2}}, repair},
		{rtp.Packet{Header: rtp.Header{Version: 2, SSRC: 1, SequenceNumber: 2, Timestamp: 90000, PayloadType: 98, Padding: true}, PaddingSize: 16}, nil},
		{rtp.Packet{Header: header(3, 99), Payload: make([]byte, 10)}, nil},
		{rtp.Packet{Header: header(4, 98), Payload: []byte{0x80}}, nil},
	}}
	samples := make(chan vp9_stats.VideoQualitySample, 64)
	cfg := validConfig()
	cfg.SampleInterval = 20 * time.Millisecond
	v := &Viewer{track: track, input: samples, nickname: "bytes", config: cfg, pub: vp9_stats.NewPublisher(nil)}
	done := make(chan struct{})
	finished := make(chan error, 1)
	go func() { finished <- v.run(done) }()
	var total int64
	deadline := time.After(3 * time.Second)
	for total < 21 {
		select {
		case sample := <-samples:
			total += sample.Sample.TotalBytes
		case <-deadline:
			t.Fatalf("payload bytes: %d, want 21", total)
		}
	}
	close(done)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case sample := <-samples:
			total += sample.Sample.TotalBytes
			continue
		default:
		}
		break
	}
	if total != 21 {
		t.Fatalf("payload bytes: %d, want 21", total)
	}
}
