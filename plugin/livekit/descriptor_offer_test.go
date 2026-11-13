package livekit

import (
	"testing"

	"github.com/livekit/server-sdk-go/v2/signalling"
	"github.com/rtcbench/rtcbench/pkg/ivf"
	"github.com/rtcbench/rtcbench/pkg/tuning"
	"github.com/rtcbench/rtcbench/pkg/vp9"
)

func TestDependencyDescriptorOfferFollowsTheTuning(t *testing.T) {
	link := &vp9.DescriptorLink{}
	for _, tc := range []struct {
		enabled           bool
		spatial, temporal int
		offer             bool
	}{
		{true, 3, 3, true},
		{false, 3, 3, false},
		{true, 2, 3, false},
		{true, 3, 2, false},
	} {
		webrtcTuning := tuning.Default()
		webrtcTuning.Layers.DependencyDescriptor = tc.enabled
		p := &Plugin{tuning: &webrtcTuning}
		cfg := ivf.SVCConfig{NumSpatialLayers: tc.spatial, NumTemporalLayers: tc.temporal, Widths: []uint16{480, 960, 1920}, Heights: []uint16{270, 540, 1080}}
		factory, option := p.dependencyDescriptor(cfg, link)
		if (factory != nil) != tc.offer || (option != nil) != tc.offer {
			t.Fatalf("%+v: factory %v option %v", tc, factory, option != nil)
		}
		if !tc.offer {
			continue
		}
		var params signalling.ConnectParams
		option(&params)
		if f, ok := factory.(vp9.DependencyDescriptorFactory); !ok || f.Link != link || !params.DependencyDescriptor {
			t.Fatalf("%+v: factory %+v, offered %v", tc, factory, params.DependencyDescriptor)
		}
	}
}
