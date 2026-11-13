package internal

import (
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/pion/webrtc/v4"
	"github.com/rtcbench/rtcbench/pkg/gcc"
	"github.com/rtcbench/rtcbench/pkg/log"
	"github.com/rtcbench/rtcbench/pkg/pionutil"
	"github.com/rtcbench/rtcbench/pkg/tuning"
)

func newAPI(t *tuning.WebRTC, clientIP string, impairment *pionutil.ImpairmentBinding, extra ...pionutil.Option) (*webrtc.API, error) {
	opts := append([]pionutil.Option{pionutil.WithTuning(t)}, extra...)
	if impairment != nil {
		opts = append(opts, pionutil.WithImpairment(impairment))
	}
	return pionutil.NewAPI(clientIP, 98, opts...)
}

// StartSimplePublisher creates a sendonly PeerConnection without SVC or GCC.
func StartSimplePublisher(l *log.Logger, t *tuning.WebRTC, clientIP string, impairment *pionutil.ImpairmentBinding, keyframeRequested *atomic.Bool) (
	*webrtc.PeerConnection, *webrtc.TrackLocalStaticSample, string, error,
) {
	api, err := newAPI(t, clientIP, impairment, pionutil.WithKeyframeRequested(keyframeRequested))
	if err != nil {
		return nil, nil, "", err
	}
	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, nil, "", fmt.Errorf("NewPeerConnection: %w", err)
	}
	pionutil.RegisterLoggingCallbacks(l, pc)

	track, err := pionutil.NewVP9SampleTrack("ivf")
	if err != nil {
		return nil, nil, "", fmt.Errorf("NewTrackLocalStaticSample: %w", err)
	}
	sender, err := pc.AddTrack(track)
	if err != nil {
		return nil, nil, "", fmt.Errorf("AddTrack: %w", err)
	}

	go pionutil.ReadSenderRTCP(sender)

	offer, err := pc.CreateOffer(nil)
	if err != nil {
		return nil, nil, "", fmt.Errorf("CreateOffer: %w", err)
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		return nil, nil, "", fmt.Errorf("SetLocalDescription: %w", err)
	}

	l.Infof("[pion] publisher offer SDP ready")
	return pc, track, pc.LocalDescription().SDP, nil
}

// StartPionPublisher creates a PeerConnection in sendonly mode with GCC
// bandwidth estimation. Returns the PC, the RTP track, a function to get
// the current bandwidth estimate, and the offer SDP.
func StartPionPublisher(
	l *log.Logger,
	t *tuning.WebRTC,
	clientIP string,
	contentBitrateBps int,
	impairment *pionutil.ImpairmentBinding,
	keyframeRequested *atomic.Bool,
	padding *gcc.Padding,
) (*webrtc.PeerConnection, *webrtc.TrackLocalStaticRTP, func() int, string, error) {
	start, _, maximum := tuning.OrDefault(t).BandwidthEstimation.Bounds(contentBitrateBps)
	factories, getBitrate, err := gcc.SenderFactories(t, start, maximum, padding)
	if err != nil {
		return nil, nil, nil, "", fmt.Errorf("build interceptors: %w", err)
	}

	api, err := newAPI(t, clientIP, impairment,
		pionutil.WithInterceptors(factories),
		pionutil.WithKeyframeRequested(keyframeRequested),
	)
	if err != nil {
		return nil, nil, nil, "", err
	}

	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, nil, nil, "", fmt.Errorf("NewPeerConnection: %w", err)
	}
	pionutil.RegisterLoggingCallbacks(l, pc)

	track, err := pionutil.NewVP9RTPTrack("ivf")
	if err != nil {
		return nil, nil, nil, "", fmt.Errorf("NewTrackLocalStaticRTP: %w", err)
	}
	sender, err := pc.AddTrack(track)
	if err != nil {
		return nil, nil, nil, "", fmt.Errorf("AddTrack: %w", err)
	}

	go pionutil.ReadSenderRTCP(sender)

	offer, err := pc.CreateOffer(nil)
	if err != nil {
		return nil, nil, nil, "", fmt.Errorf("CreateOffer: %w", err)
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		return nil, nil, nil, "", fmt.Errorf("SetLocalDescription: %w", err)
	}

	l.Infof("[pion] publisher offer SDP ready (GCC enabled)")
	return pc, track, getBitrate, pc.LocalDescription().SDP, nil
}

func NewSubscriber(l *log.Logger, t *tuning.WebRTC, clientIP string, impairment *pionutil.ImpairmentBinding) (*webrtc.PeerConnection, error) {
	api, err := newAPI(t, clientIP, impairment)
	if err != nil {
		return nil, err
	}

	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, fmt.Errorf("NewPeerConnection: %w", err)
	}
	pionutil.RegisterLoggingCallbacks(l, pc)

	if _, err := pc.AddTransceiverFromKind(
		webrtc.RTPCodecTypeVideo,
		webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly},
	); err != nil {
		return nil, fmt.Errorf("AddTransceiver: %w", err)
	}

	return pc, nil
}

func AnswerSubscriber(pc *webrtc.PeerConnection, offer string) (string, error) {
	remote := webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offer}
	if err := pc.SetRemoteDescription(remote); err != nil {
		return "", fmt.Errorf("SetRemoteDescription: %w", err)
	}

	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		return "", fmt.Errorf("CreateAnswer: %w", err)
	}
	// Ensure we're the DTLS client (active), not actpass.
	answer.SDP = strings.Replace(answer.SDP, "a=setup:actpass", "a=setup:active", 1)

	if err := pc.SetLocalDescription(answer); err != nil {
		return "", fmt.Errorf("SetLocalDescription: %w", err)
	}

	return pc.LocalDescription().SDP, nil
}
