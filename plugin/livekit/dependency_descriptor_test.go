package livekit

import (
	"strings"
	"testing"

	lksdk "github.com/livekit/server-sdk-go/v2"
	"github.com/pion/webrtc/v4"
	"github.com/rtcbench/rtcbench/pkg/vp9"
)

// The LiveKit web client offers the dependency descriptor for SVC video, and LiveKit then tracks and selects
// SVC layers from it; third_party/livekit-sdk-svc/dependency-descriptor.patch lets the SDK's
// publisher offer it when asked. Without the option nothing changes: LiveKit drops packets
// without a descriptor once a publisher negotiates it.
func TestPublisherOffersDependencyDescriptor(t *testing.T) {
	for _, tc := range []struct {
		params lksdk.PCTransportParams
		offer  bool
	}{
		{lksdk.PCTransportParams{IsSender: true, DependencyDescriptor: true}, true},
		{lksdk.PCTransportParams{IsSender: true}, false},
		{lksdk.PCTransportParams{DependencyDescriptor: true}, false},
	} {
		transport, err := lksdk.NewPCTransport(tc.params)
		if err != nil {
			t.Fatal(err)
		}
		pc := transport.PeerConnection()
		if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly}); err != nil {
			t.Fatal(err)
		}
		offer, err := pc.CreateOffer(nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(offer.SDP, vp9.DependencyDescriptorURI); got != tc.offer {
			t.Fatalf("%+v offers the dependency descriptor: %v; is the SDK built from third_party/livekit-sdk-svc?", tc.params, got)
		}
		transport.Close()
	}
}
