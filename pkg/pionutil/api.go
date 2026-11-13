package pionutil

import (
	"fmt"
	"net"
	"sync"
	"sync/atomic"

	"github.com/pion/dtls/v3"
	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/nack"
	"github.com/pion/logging"
	"github.com/pion/transport/v4/vnet"
	"github.com/pion/webrtc/v4"
	"github.com/rtcbench/rtcbench/pkg/gcc"
	"github.com/rtcbench/rtcbench/pkg/log"
	"github.com/rtcbench/rtcbench/pkg/tuning"
)

type apiConfig struct {
	forceActiveDTLS bool
	extraOpts       []func(*webrtc.API)
	impairment      *ImpairmentBinding

	interceptors      []interceptor.Factory
	keyframeRequested *atomic.Bool
	tuning            *tuning.WebRTC
}

type ImpairmentBinding struct {
	Router  *ImpairmentRouter
	Profile *ImpairmentProfile
}

type ImpairmentRouter struct {
	router   *vnet.Router
	proxy    *impairmentProxy
	serverIP string

	virtualIPMu   sync.Mutex
	nextVirtualIP uint32
}

func NewImpairmentRouter(serverIP string, serverPort int) (*ImpairmentRouter, error) {
	if serverPort < 0 || serverPort > 65535 {
		return nil, fmt.Errorf("impairment: serverPort %d out of range [1,65535]", serverPort)
	}
	parsedIP := net.ParseIP(serverIP)
	if parsedIP == nil {
		return nil, fmt.Errorf("impairment: invalid serverIP %q", serverIP)
	}

	router, err := vnet.NewRouter(&vnet.RouterConfig{
		Name:          "rtcbench-wan",
		CIDR:          "0.0.0.0/0",
		LoggerFactory: logging.NewDefaultLoggerFactory(),
	})
	if err != nil {
		return nil, fmt.Errorf("vnet.NewRouter: %w", err)
	}

	proxy, err := newImpairmentProxy(router, parsedIP, serverPort)
	if err != nil {
		return nil, err
	}

	return &ImpairmentRouter{
		router:   router,
		proxy:    proxy,
		serverIP: serverIP,
	}, nil
}

func (r *ImpairmentRouter) Start() error {
	return r.router.Start()
}

func (r *ImpairmentRouter) UpdateProfile(name string, profile *ImpairmentProfile) error {
	if profile == nil || profile.BandwidthBps < 0 || profile.BurstBytes < 0 || profile.QueueLatency < 0 || profile.BaseLatency < 0 || profile.JitterStddev < 0 || profile.LossPercent < 0 || profile.LossPercent > 100 {
		return fmt.Errorf("impairment: invalid profile")
	}
	r.proxy.profilesMu.Lock()
	defer r.proxy.profilesMu.Unlock()
	matched := make(map[string]bool)
	for ip, current := range r.proxy.profiles {
		if current.Name == name {
			updated := *profile
			updated.Name = name
			r.proxy.profiles[ip] = &updated
			matched[ip] = true
		}
	}
	if len(matched) == 0 {
		return fmt.Errorf("impairment: unknown profile %q", name)
	}
	r.proxy.listeners.Range(func(_, value any) bool {
		value.(*proxyPortForwarder).endpoints.Range(func(_, value any) bool {
			endpoint := value.(*proxyEndpoint)
			if addr, ok := endpoint.vnetClientAddr.(*net.UDPAddr); ok && matched[addr.IP.String()] {
				endpoint.uplink.UpdateProfile(profile)
				endpoint.downlink.UpdateProfile(profile)
			}
			return true
		})
		return true
	})
	return nil
}

func (r *ImpairmentRouter) Stop() error {
	if r.proxy != nil {
		_ = r.proxy.Close()
	}
	return r.router.Stop()
}

type Option func(*apiConfig)

func WithForceActiveDTLS() Option {
	return func(c *apiConfig) { c.forceActiveDTLS = true }
}

func WithAPIOption(opt func(*webrtc.API)) Option {
	return func(c *apiConfig) { c.extraOpts = append(c.extraOpts, opt) }
}

func WithInterceptors(factories []interceptor.Factory) Option {
	return func(c *apiConfig) { c.interceptors = append([]interceptor.Factory{}, factories...) }
}

func WithKeyframeRequested(requested *atomic.Bool) Option {
	return func(c *apiConfig) { c.keyframeRequested = requested }
}

func WithTuning(t *tuning.WebRTC) Option {
	return func(c *apiConfig) { c.tuning = t }
}

func WithImpairment(b *ImpairmentBinding) Option {
	return func(c *apiConfig) { c.impairment = b }
}

func NewSettingEngineMutator(b *ImpairmentBinding) (func(*webrtc.SettingEngine), error) {
	clientNet, err := buildImpairmentNet(b)
	if err != nil {
		return nil, err
	}
	return func(se *webrtc.SettingEngine) {
		se.SetNet(clientNet)
	}, nil
}

func NewAPI(clientIP string, vp9PT uint8, opts ...Option) (*webrtc.API, error) {
	var cfg apiConfig
	for _, o := range opts {
		o(&cfg)
	}

	se := webrtc.SettingEngine{}
	se.SetSRTPProtectionProfiles(dtls.SRTP_AEAD_AES_128_GCM)
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	if cfg.forceActiveDTLS {
		se.SetAnsweringDTLSRole(webrtc.DTLSRoleClient)
	}

	if cfg.impairment == nil {
		bindAddr := clientIP
		if bindAddr == "" {
			bindAddr = "0.0.0.0"
		}
		conn, err := net.ListenPacket("udp4", fmt.Sprintf("%s:0", bindAddr))
		if err != nil {
			return nil, fmt.Errorf("bind UDP: %w", err)
		}
		se.SetICEUDPMux(webrtc.NewICEUDPMux(nil, conn))
	} else {
		clientNet, err := buildImpairmentNet(cfg.impairment)
		if err != nil {
			return nil, err
		}
		se.SetNet(clientNet)
	}

	m := &webrtc.MediaEngine{}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:     webrtc.MimeTypeVP9,
			ClockRate:    90000,
			SDPFmtpLine:  "profile-id=0",
			RTCPFeedback: videoRTCPFeedback(),
		},
		PayloadType: webrtc.PayloadType(vp9PT),
	}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, fmt.Errorf("register VP9 codec: %w", err)
	}
	m.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{
		URI: "http://www.ietf.org/id/draft-holmer-rmcat-transport-wide-cc-extensions-01",
	}, webrtc.RTPCodecTypeVideo)

	apiOpts := []func(*webrtc.API){
		webrtc.WithSettingEngine(se),
		webrtc.WithMediaEngine(m),
	}
	registry := &interceptor.Registry{}
	registry.Add(gcc.NACKRepairFactory{})
	if cfg.interceptors == nil {
		if err := webrtc.RegisterDefaultInterceptorsWithOptions(m, registry, webrtc.WithNackGeneratorOptions(nack.GeneratorMaxNacksPerPacket(uint16(tuning.OrDefault(cfg.tuning).Retransmission.MaxNacksPerPacket)))); err != nil {
			return nil, fmt.Errorf("register default interceptors: %w", err)
		}
	}
	for _, factory := range cfg.interceptors {
		registry.Add(factory)
	}
	if cfg.keyframeRequested != nil {
		registry.Add(gcc.KeyframeRequestInterceptor{Requested: cfg.keyframeRequested})
	}
	rtxPT := webrtc.PayloadType(99)
	if rtxPT == webrtc.PayloadType(vp9PT) {
		rtxPT = 100
	}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: "video/rtx", ClockRate: 90000, SDPFmtpLine: fmt.Sprintf("apt=%d", vp9PT)},
		PayloadType:        rtxPT,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, fmt.Errorf("register VP9 RTX codec: %w", err)
	}
	apiOpts = append(apiOpts, webrtc.WithInterceptorRegistry(registry))
	apiOpts = append(apiOpts, cfg.extraOpts...)

	return webrtc.NewAPI(apiOpts...), nil
}

func videoRTCPFeedback() []webrtc.RTCPFeedback {
	return []webrtc.RTCPFeedback{
		{Type: webrtc.TypeRTCPFBGoogREMB},
		{Type: webrtc.TypeRTCPFBTransportCC},
		{Type: webrtc.TypeRTCPFBCCM, Parameter: "fir"},
		{Type: webrtc.TypeRTCPFBNACK},
		{Type: webrtc.TypeRTCPFBNACK, Parameter: "pli"},
	}
}

func ReadSenderRTCP(sender *webrtc.RTPSender) {
	for {
		if _, _, err := sender.ReadRTCP(); err != nil {
			return
		}
	}
}

func RegisterLoggingCallbacks(l *log.Logger, pc *webrtc.PeerConnection) {
	pc.OnICEConnectionStateChange(func(s webrtc.ICEConnectionState) {
		l.Infof("[pion] ICEConnectionState: %s", s)
	})
	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil {
			l.Infof("[pion] local ICE candidate: %s", c.ToJSON().Candidate)
		}
	})
}

func NewVP9SampleTrack(streamID string) (*webrtc.TrackLocalStaticSample, error) {
	return webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeVP9,
			ClockRate:   90000,
			SDPFmtpLine: "profile-id=0",
		},
		"video", streamID,
	)
}

func NewVP9RTPTrack(streamID string) (*webrtc.TrackLocalStaticRTP, error) {
	return webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeVP9,
			ClockRate:   90000,
			SDPFmtpLine: "profile-id=0",
		},
		"video", streamID,
	)
}

func buildImpairmentNet(b *ImpairmentBinding) (*vnet.Net, error) {
	if b == nil || b.Router == nil || b.Profile == nil {
		return nil, fmt.Errorf("impairment binding requires Router and Profile")
	}
	virtualIP := b.Router.allocateVirtualIP()
	b.Router.proxy.registerProfile(virtualIP, b.Profile)

	clientNet, err := buildParticipantNet(b.Router.router, virtualIP)
	if err != nil {
		return nil, fmt.Errorf("buildParticipantNet: %w", err)
	}
	return clientNet, nil
}
