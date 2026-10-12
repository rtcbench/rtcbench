package gcc

import (
	"bytes"
	"sync/atomic"
	"testing"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
)

func TestMaxBitrateFor(t *testing.T) {
	if got := MaxBitrateFor(3_500_000); got != 5_260_000 {
		t.Fatalf("got %d, want 5260000", got)
	}
	if got := MaxBitrateFor(0); got != 50_000_000 {
		t.Fatalf("got %d, want 50000000", got)
	}
}

func TestKeyframeRequestInterceptor(t *testing.T) {
	for _, packet := range []rtcp.Packet{
		&rtcp.PictureLossIndication{MediaSSRC: 1},
		&rtcp.FullIntraRequest{MediaSSRC: 1, FIR: []rtcp.FIREntry{{SSRC: 1, SequenceNumber: 1}}},
		&rtcp.ReceiverReport{},
	} {
		raw, err := rtcp.Marshal([]rtcp.Packet{packet})
		if err != nil {
			t.Fatal(err)
		}
		requested := &atomic.Bool{}
		factory := KeyframeRequestInterceptor{Requested: requested}
		instance, err := factory.NewInterceptor("test")
		if err != nil {
			t.Fatal(err)
		}
		defer instance.Close()
		reader := instance.BindRTCPReader(interceptor.RTCPReaderFunc(func(buf []byte, attributes interceptor.Attributes) (int, interceptor.Attributes, error) {
			return copy(buf, raw), attributes, nil
		}))
		buf := make([]byte, 1500)
		n, _, err := reader.Read(buf, nil)
		if err != nil || !bytes.Equal(buf[:n], raw) {
			t.Fatalf("RTCP changed: n=%d err=%v", n, err)
		}
		_, receiverReport := packet.(*rtcp.ReceiverReport)
		if requested.Load() == receiverReport {
			t.Fatalf("packet %T: requested=%v", packet, requested.Load())
		}
	}
}
