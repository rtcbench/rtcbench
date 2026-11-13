package internal

import (
	"fmt"
	"sync/atomic"

	"github.com/pion/webrtc/v4"
	"github.com/rtcbench/rtcbench/pkg/gcc"
	"github.com/rtcbench/rtcbench/pkg/log"
	"github.com/rtcbench/rtcbench/pkg/pionutil"
	"github.com/rtcbench/rtcbench/pkg/tuning"
)

func newAPI(t *tuning.WebRTC, clientIP string, vp9PT uint8, impairment *pionutil.ImpairmentBinding, extra ...pionutil.Option) (*webrtc.API, error) {
	opts := append([]pionutil.Option{pionutil.WithTuning(t)}, extra...)
	if impairment != nil {
		opts = append(opts, pionutil.WithImpairment(impairment))
	}
	return pionutil.NewAPI(clientIP, vp9PT, opts...)
}

// StartSendPCSimple creates a PeerConnection with a VP9 sample track (no SVC/GCC).
func StartSendPCSimple(l *log.Logger, t *tuning.WebRTC, clientIP string, vp9PT uint8, impairment *pionutil.ImpairmentBinding, keyframeRequested *atomic.Bool) (
	*webrtc.PeerConnection, *webrtc.TrackLocalStaticSample, string, error,
) {
	api, err := newAPI(t, clientIP, vp9PT, impairment, pionutil.WithKeyframeRequested(keyframeRequested))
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

	l.Infof("[pion] send offer SDP ready")
	return pc, track, pc.LocalDescription().SDP, nil
}

// StartSendPC creates a PeerConnection with a VP9 send track and GCC
// bandwidth estimation. Returns the PC, RTP track, bandwidth getter, and
// the offer SDP.
func StartSendPC(l *log.Logger, t *tuning.WebRTC, clientIP string, vp9PT uint8, contentBitrateBps int, impairment *pionutil.ImpairmentBinding, keyframeRequested *atomic.Bool, padding *gcc.Padding) (
	*webrtc.PeerConnection, *webrtc.TrackLocalStaticRTP, func() int, string, error,
) {
	start, _, maximum := tuning.OrDefault(t).BandwidthEstimation.Bounds(contentBitrateBps)
	factories, getBitrate, err := gcc.SenderFactories(t, start, maximum, padding)
	if err != nil {
		return nil, nil, nil, "", fmt.Errorf("build interceptors: %w", err)
	}

	api, err := newAPI(t, clientIP, vp9PT, impairment,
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

	l.Infof("[pion] send offer SDP ready (GCC enabled)")
	return pc, track, getBitrate, pc.LocalDescription().SDP, nil
}

// StartRecvPC creates a PeerConnection for receiving tracks. It forces the
// DTLS answering role to client (active) to work with mediasoup ICE Lite.
func StartRecvPC(l *log.Logger, t *tuning.WebRTC, clientIP string, vp9PT uint8, impairment *pionutil.ImpairmentBinding) (*webrtc.PeerConnection, error) {
	api, err := newAPI(t, clientIP, vp9PT, impairment, pionutil.WithForceActiveDTLS())
	if err != nil {
		return nil, err
	}

	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, fmt.Errorf("NewPeerConnection: %w", err)
	}
	pionutil.RegisterLoggingCallbacks(l, pc)

	l.Infof("[pion] recv PeerConnection created")
	return pc, nil
}

// NegotiateRecvSDP sets the given offer SDP as remote description, creates an
// answer forcing DTLS client role, and returns the answer SDP.
func NegotiateRecvSDP(pc *webrtc.PeerConnection, offerSDP string) (string, error) {
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  offerSDP,
	}); err != nil {
		return "", fmt.Errorf("SetRemoteDescription: %w", err)
	}

	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		return "", fmt.Errorf("CreateAnswer: %w", err)
	}
	// DTLS client role is forced via SettingEngine.SetAnsweringDTLSRole.
	if err := pc.SetLocalDescription(answer); err != nil {
		return "", fmt.Errorf("SetLocalDescription: %w", err)
	}
	return pc.LocalDescription().SDP, nil
}
