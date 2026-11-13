package internal

import (
	"sync/atomic"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/cc"
	"github.com/rtcbench/rtcbench/pkg/gcc"
	"github.com/rtcbench/rtcbench/pkg/tuning"
)

func SenderInterceptors(t *tuning.WebRTC, initialBitrateBps, maxBitrateBps int, padding *gcc.Padding) ([]interceptor.Factory, func() int, error) {
	var targetBitrate atomic.Int64
	targetBitrate.Store(int64(initialBitrateBps))

	gccFactory, err := cc.NewInterceptor(func() (cc.BandwidthEstimator, error) {
		estimator, err := gcc.NewTunedBandwidthEstimator(t, initialBitrateBps, maxBitrateBps)
		if err == nil && padding != nil {
			estimator.PadThrough(padding)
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
		gcc.NACKRepairFactory{},
		gccFactory,
	}

	getBitrate := func() int {
		return int(targetBitrate.Load())
	}
	return factories, getBitrate, nil
}
