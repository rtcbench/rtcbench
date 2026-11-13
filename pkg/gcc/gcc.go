package gcc

import (
	"sync/atomic"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/cc"
	"github.com/pion/interceptor/pkg/nack"
	"github.com/pion/interceptor/pkg/report"
	"github.com/pion/interceptor/pkg/twcc"
	"github.com/pion/rtcp"
	"github.com/rtcbench/rtcbench/pkg/tuning"
)

func MaxBitrateFor(contentBps int) int {
	_, _, maximum := tuning.Default().BandwidthEstimation.Bounds(contentBps)
	return maximum
}

// SenderFactories builds interceptor factories for a sender PeerConnection
// with GCC bandwidth estimation. Returns the factories and a function that
// returns the current GCC estimate in bps.
//
// The chain includes NACK, RTCP reports, TWCC, GCC, and transport-cc
// header extension injection. Suitable for raw pion PeerConnections.
func SenderFactories(t *tuning.WebRTC, initialBitrateBps, maxBitrateBps int, padding ...*Padding) ([]interceptor.Factory, func() int, error) {
	t = tuning.OrDefault(t)
	var targetBitrate atomic.Int64
	targetBitrate.Store(int64(initialBitrateBps))

	nackGen, err := nack.NewGeneratorInterceptor(nack.GeneratorMaxNacksPerPacket(uint16(t.Retransmission.MaxNacksPerPacket)))
	if err != nil {
		return nil, nil, err
	}
	nackResp, err := nack.NewResponderInterceptor()
	if err != nil {
		return nil, nil, err
	}

	rtcpReceiver, err := report.NewReceiverInterceptor()
	if err != nil {
		return nil, nil, err
	}
	rtcpSender, err := report.NewSenderInterceptor()
	if err != nil {
		return nil, nil, err
	}

	twccSender, err := twcc.NewSenderInterceptor()
	if err != nil {
		return nil, nil, err
	}

	gccFactory, err := cc.NewInterceptor(func() (cc.BandwidthEstimator, error) {
		estimator, err := NewTunedBandwidthEstimator(t, initialBitrateBps, maxBitrateBps)
		if err == nil && len(padding) > 0 {
			estimator.PadThrough(padding[0])
		}
		return estimator, err
	})
	if err != nil {
		return nil, nil, err
	}
	gccFactory.OnNewPeerConnection(func(_ string, estimator cc.BandwidthEstimator) {
		estimator.OnTargetBitrateChange(func(bitrate int) {
			targetBitrate.Store(int64(bitrate))
		})
	})

	factories := []interceptor.Factory{
		nackGen,
		rtcpReceiver,
		rtcpSender,
		gccFactory,
		twccSender,
		nackResp,
	}

	getBitrate := func() int {
		return int(targetBitrate.Load())
	}
	return factories, getBitrate, nil
}

type KeyframeRequestInterceptor struct {
	interceptor.NoOp
	Requested *atomic.Bool
}

func (k KeyframeRequestInterceptor) NewInterceptor(_ string) (interceptor.Interceptor, error) {
	return &KeyframeRequestInterceptor{Requested: k.Requested}, nil
}

func (k *KeyframeRequestInterceptor) BindRTCPReader(reader interceptor.RTCPReader) interceptor.RTCPReader {
	return interceptor.RTCPReaderFunc(func(buf []byte, attributes interceptor.Attributes) (int, interceptor.Attributes, error) {
		n, attributes, err := reader.Read(buf, attributes)
		if err != nil || k.Requested == nil {
			return n, attributes, err
		}
		packets, parseErr := rtcp.Unmarshal(buf[:n])
		if parseErr == nil {
			for _, packet := range packets {
				switch packet.(type) {
				case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
					k.Requested.Store(true)
				}
			}
		}
		return n, attributes, err
	})
}

// BuildRegistry wraps factories into an interceptor.Registry for pion API.
func BuildRegistry(factories []interceptor.Factory) *interceptor.Registry {
	r := &interceptor.Registry{}
	for _, f := range factories {
		r.Add(f)
	}
	return r
}
