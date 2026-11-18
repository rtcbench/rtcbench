package livekit

import (
	"context"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	lkproto "github.com/livekit/protocol/livekit"
	lksdk "github.com/livekit/server-sdk-go/v2"
	"github.com/pion/interceptor"
	"github.com/pion/webrtc/v4"
	"github.com/rtcbench/rtcbench"
	"github.com/rtcbench/rtcbench/pkg/gcc"
	"github.com/rtcbench/rtcbench/pkg/ivf"
	"github.com/rtcbench/rtcbench/pkg/log"
	"github.com/rtcbench/rtcbench/pkg/pionutil"
	"github.com/rtcbench/rtcbench/pkg/tuning"
	"github.com/rtcbench/rtcbench/pkg/viewer"
	"github.com/rtcbench/rtcbench/pkg/vp9"
	"github.com/rtcbench/rtcbench/plugin/livekit/deployment"
	lkinternal "github.com/rtcbench/rtcbench/plugin/livekit/internal"
)

const (
	PluginID = "livekit"

	cfgWSURL            = "wsURL"
	cfgAPIKey           = "apiKey"
	cfgAPISecret        = "apiSecret"
	cfgMaxSubscriptions = "maxSubscriptions"

	viewerPacketsPerSample = 200
)

type Plugin struct {
	wsURL              string
	apiKey             string
	apiSecret          string
	clientIP           string
	cameras            *ivf.Cameras
	svcConfig          rtcbench.SVCCameraConfig
	log                *log.Logger
	logRegistry        *log.Registry
	enableRecording    bool
	recordingDirectory string
	packetCaptureDir   string
	statsBufferSize    int
	pipeline           *rtcbench.StatsPipeline
	impairmentRouter   *pionutil.ImpairmentRouter
	maxSubscriptions   int // 0 = unlimited
	observeReceiverRTT func(string, time.Duration)
	tuning             *tuning.WebRTC

	subscriptionCount int32 // atomic
}

var Deployment = deployment.Definition

func NewPlugin() rtcbench.Plugin {
	return &Plugin{}
}

func (p *Plugin) Setup(ctx context.Context, e rtcbench.PluginEnv) error {
	cfg := e.Config().Spec.PluginConfig[PluginID].(map[string]any)
	p.wsURL = cfg[cfgWSURL].(string)
	p.apiKey = cfg[cfgAPIKey].(string)
	p.apiSecret = cfg[cfgAPISecret].(string)
	p.clientIP = e.Config().Spec.Network.ClientIP
	if ms, ok := cfg[cfgMaxSubscriptions]; ok {
		switch v := ms.(type) {
		case int:
			p.maxSubscriptions = v
		case int64:
			p.maxSubscriptions = int(v)
		case uint64:
			p.maxSubscriptions = int(v)
		case float64:
			p.maxSubscriptions = int(v)
		}
	}

	p.log = e.LogRegistry().NewLogger("livekit", "")
	p.logRegistry = e.LogRegistry()
	p.enableRecording = e.Config().Spec.Conference.Recording.Enabled
	p.recordingDirectory = e.Config().Spec.Conference.Recording.Directory
	p.statsBufferSize = e.Config().Spec.Conference.StatsBufferSize
	p.svcConfig = e.Config().Spec.Conference.Cameras.SVC
	p.tuning = e.Config().Spec.Tuning()

	pcapDir, err := rtcbench.SetupPacketCaptureDir(e.Config().Spec.Conference.PacketCapture)
	if err != nil {
		return fmt.Errorf("livekit: %w", err)
	}
	p.packetCaptureDir = pcapDir

	cams, err := rtcbench.LoadCamerasFromConfig(e.Config().Spec.Conference.Cameras)
	if err != nil {
		return fmt.Errorf("livekit: %w", err)
	}
	p.cameras = cams

	p.pipeline = rtcbench.NewStatsPipeline(e)
	p.impairmentRouter = e.ImpairmentRouter()
	p.observeReceiverRTT = e.ObserveReceiverRTT

	return nil
}

func (p *Plugin) Shutdown(ctx context.Context) error {
	p.pipeline.Stop()
	return nil
}

func (p *Plugin) NewParticipant(ctx context.Context, cfg *rtcbench.UserConfig) (rtcbench.Participant, error) {
	var impairment *pionutil.ImpairmentBinding
	if cfg.ImpairmentProfile != nil && p.impairmentRouter != nil {
		impairment = &pionutil.ImpairmentBinding{
			Router:  p.impairmentRouter,
			Profile: pionProfileFromCore(cfg.ImpairmentProfile),
		}
	}
	return &participant{
		plugin:     p,
		userID:     cfg.UserID,
		role:       cfg.Role,
		impairment: impairment,
		log:        p.logRegistry.NewLogger("livekit", fmt.Sprintf("[%s][%s]", cfg.Role, cfg.UserID)),
	}, nil
}

func pionProfileFromCore(c *rtcbench.ImpairmentProfile) *pionutil.ImpairmentProfile {
	if c == nil {
		return nil
	}
	return &pionutil.ImpairmentProfile{
		Name:         c.Name,
		BandwidthBps: c.BandwidthBps,
		BurstBytes:   c.BurstBytes,
		QueueLatency: c.QueueLatency,
		BaseLatency:  c.BaseLatency,
		JitterStddev: c.JitterStddev,
		LossPercent:  c.LossPercent,
		Seed:         c.Seed,
	}
}

type participant struct {
	mu               sync.Mutex
	plugin           *Plugin
	userID           string
	role             rtcbench.UserRole
	impairment       *pionutil.ImpairmentBinding
	log              *log.Logger
	room             *lksdk.Room
	getTargetBitrate func() int
	publishedTrackID string
	publishCancel    context.CancelFunc
	rttCancel        context.CancelFunc

	keyframeRequested atomic.Bool
	padding           gcc.Padding
	descriptor        vp9.DescriptorLink
}

func (p *participant) JoinRoom(ctx context.Context, req *rtcbench.JoinRequest) error {
	if req == nil || req.RoomID == "" {
		return rtcbench.ErrMissingRoomID
	}

	p.mu.Lock()
	if p.room != nil {
		p.mu.Unlock()
		return rtcbench.ErrConnectionExists
	}
	p.mu.Unlock()

	var (
		room             *lksdk.Room
		getTargetBitrate func() int
		rttCancel        context.CancelFunc
		err              error
	)
	switch p.role {
	case rtcbench.Sender:
		room, getTargetBitrate, err = p.plugin.connectSenderRoom(ctx, p.log, req.RoomID, p.userID, p.impairment, &p.keyframeRequested, &p.padding, &p.descriptor)
	case rtcbench.Viewer:
		room, err = p.plugin.joinViewer(ctx, p.log, req.RoomID, p.userID, p.impairment)
	case rtcbench.Both:
		room, getTargetBitrate, err = p.plugin.connectBothRoom(ctx, p.log, req.RoomID, p.userID, p.impairment, &p.keyframeRequested, &p.padding, &p.descriptor)
	default:
		return rtcbench.ErrUnsupportedRole
	}
	if err != nil {
		return err
	}

	// Receiving roles (viewer, both) poll subscriber-side RTT for QoE metrics.
	if (p.role == rtcbench.Viewer || p.role == rtcbench.Both) && p.plugin.observeReceiverRTT != nil {
		rttCtx, cancel := context.WithCancel(context.Background())
		rttCancel = cancel
		go pionutil.PollPeerConnectionRTT(
			rttCtx,
			2*time.Second,
			room.LocalParticipant.GetSubscriberPeerConnection,
			func(rtt time.Duration) { p.plugin.observeReceiverRTT(p.userID, rtt) },
		)
	}

	p.mu.Lock()
	p.room = room
	p.getTargetBitrate = getTargetBitrate
	p.rttCancel = rttCancel
	p.mu.Unlock()
	return nil
}

func (p *participant) LeaveRoom(ctx context.Context, req *rtcbench.LeaveRequest) error {
	return p.Close()
}

func (p *participant) Close() error {
	p.mu.Lock()
	room := p.room
	publishedTrackID := p.publishedTrackID
	publishCancel := p.publishCancel
	rttCancel := p.rttCancel
	p.room = nil
	p.publishedTrackID = ""
	p.publishCancel = nil
	p.rttCancel = nil
	p.mu.Unlock()
	if publishCancel != nil {
		publishCancel()
	}
	if rttCancel != nil {
		rttCancel()
	}
	if room != nil && publishedTrackID != "" {
		_ = room.LocalParticipant.UnpublishTrack(publishedTrackID)
	}
	if room != nil {
		room.Disconnect()
	}
	return nil
}

func (p *participant) PublishVideo(ctx context.Context, req *rtcbench.PublishVideoRequest) error {
	p.mu.Lock()
	if p.role != rtcbench.Sender && p.role != rtcbench.Both {
		p.mu.Unlock()
		return rtcbench.ErrUnsupportedCapability
	}
	if p.room == nil {
		p.mu.Unlock()
		return fmt.Errorf("%w: participant not joined", rtcbench.ErrCannotJoinRoom)
	}
	if p.publishedTrackID != "" {
		p.mu.Unlock()
		return nil
	}
	room := p.room
	getTargetBitrate := p.getTargetBitrate
	p.mu.Unlock()

	trackID, cancel, err := p.plugin.publishVideo(ctx, p.log, room, getTargetBitrate, &p.keyframeRequested, &p.padding, &p.descriptor)
	if err != nil {
		if cancel != nil {
			cancel()
		}
		return err
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.room != room {
		if cancel != nil {
			cancel()
		}
		_ = room.LocalParticipant.UnpublishTrack(trackID)
		return fmt.Errorf("%w: participant closed during publish", rtcbench.ErrCannotJoinRoom)
	}
	p.publishedTrackID = trackID
	p.publishCancel = cancel
	return nil
}

func (p *participant) UnpublishVideo(ctx context.Context, req *rtcbench.UnpublishVideoRequest) error {
	p.mu.Lock()
	if p.role != rtcbench.Sender && p.role != rtcbench.Both {
		p.mu.Unlock()
		return rtcbench.ErrUnsupportedCapability
	}
	room := p.room
	trackID := p.publishedTrackID
	cancel := p.publishCancel
	p.publishedTrackID = ""
	p.publishCancel = nil
	p.mu.Unlock()

	if room == nil || trackID == "" {
		return nil
	}
	if cancel != nil {
		cancel()
	}
	return room.LocalParticipant.UnpublishTrack(trackID)
}

func (p *Plugin) dependencyDescriptor(cfg ivf.SVCConfig, link *vp9.DescriptorLink) (interceptor.Factory, lksdk.ConnectOption) {
	if !p.tuning.Layers.DependencyDescriptor || cfg.NumSpatialLayers != 3 || cfg.NumTemporalLayers != 3 {
		return nil, nil
	}
	return vp9.DependencyDescriptorFactory{Widths: cfg.Widths, Heights: cfg.Heights, Link: link}, lksdk.WithDependencyDescriptor()
}

func (p *Plugin) connectSenderRoom(ctx context.Context, l *log.Logger, roomID, userID string, impairment *pionutil.ImpairmentBinding, keyframeRequested *atomic.Bool, padding *gcc.Padding, descriptor *vp9.DescriptorLink) (*lksdk.Room, func() int, error) {
	// Resolve SVC before connecting so we know whether to add GCC interceptors.
	svc := ivf.ResolveSVC(p.cameras.Paths(), p.svcConfig.Mode, p.svcConfig.SpatialLayers, p.svcConfig.TemporalLayers, ivf.DefaultSVCTargetBitrateBps)

	connectOpts := []lksdk.ConnectOption{lksdk.WithAutoSubscribe(false)}
	if opt, err := p.networkOption(impairment); err != nil {
		return nil, nil, fmt.Errorf("%w: build impairment net: %v", rtcbench.ErrCannotJoinRoom, err)
	} else if opt != nil {
		connectOpts = append(connectOpts, opt)
	}
	var getTargetBitrate func() int

	if svc.Enabled {
		// Build interceptor chain: SDK defaults + GCC bandwidth estimation.
		start, _, maximum := p.tuning.BandwidthEstimation.Bounds(svc.Config.TargetBitrateBps)
		interceptors, getBitrate, err := lkinternal.SenderInterceptors(p.tuning, start, maximum, padding)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: build interceptors: %v", rtcbench.ErrCannotJoinRoom, err)
		}
		getTargetBitrate = getBitrate
		if factory, option := p.dependencyDescriptor(svc.Config, descriptor); factory != nil {
			// Above the estimator, so its padding copies carry the descriptor too. Offered only
			// with it: LiveKit drops packets without one once a publisher negotiates it.
			interceptors = append(interceptors, factory)
			connectOpts = append(connectOpts, option)
		}
		interceptors = append(interceptors, gcc.KeyframeRequestInterceptor{Requested: keyframeRequested})
		connectOpts = append(connectOpts, lksdk.WithInterceptors(interceptors), lksdk.WithIncludeDefaultInterceptors(true))
	} else {
		connectOpts = append(connectOpts,
			lksdk.WithInterceptors([]interceptor.Factory{gcc.NACKRepairFactory{}, gcc.KeyframeRequestInterceptor{Requested: keyframeRequested}}),
			lksdk.WithIncludeDefaultInterceptors(true),
		)
	}

	room, err := lksdk.ConnectToRoom(p.wsURL, lksdk.ConnectInfo{
		APIKey:              p.apiKey,
		APISecret:           p.apiSecret,
		RoomName:            roomID,
		ParticipantIdentity: userID,
	}, &lksdk.RoomCallback{}, connectOpts...)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: connect to room: %v", rtcbench.ErrCannotJoinRoom, err)
	}
	l.Infof("connected to room %s (SVC=%v, autoSubscribe=false)", roomID, svc.Enabled)
	return room, getTargetBitrate, nil
}

func (p *Plugin) publishVideo(ctx context.Context, l *log.Logger, room *lksdk.Room, getTargetBitrate func() int, keyframeRequested *atomic.Bool, padding *gcc.Padding, descriptor *vp9.DescriptorLink) (string, context.CancelFunc, error) {
	if p.cameras == nil {
		return "", nil, fmt.Errorf("%w: no IVF files configured for sender", rtcbench.ErrCannotJoinRoom)
	}

	svc := ivf.ResolveSVC(p.cameras.Paths(), p.svcConfig.Mode, p.svcConfig.SpatialLayers, p.svcConfig.TemporalLayers, ivf.DefaultSVCTargetBitrateBps)
	svc.Config.KeyframeRequested = keyframeRequested
	svc.Config.Tuning = p.tuning
	if svc.Enabled {
		if err := ivf.UseLadder(&svc.Config, p.cameras.Paths(), p.svcConfig.Ladder); err != nil {
			return "", nil, fmt.Errorf("%w: %v", rtcbench.ErrCannotJoinRoom, err)
		}
		svc.Config.SendCounts = padding.SendCounts
		svc.Config.Extensions.DependencyDescriptor = descriptor
	}
	svc.Config.PaddingBitrateBps = ivf.PadUpToBitrate(svc.Config)
	svc.Config.Pad = padding.Pad
	svc.Config.PadToTarget = padding.PadToTarget
	svc.Config.MaxAllocatedBitrate = padding.SetMaxAllocatedBitrate
	loopCtx, cancel := context.WithCancel(context.Background())

	if svc.Enabled {
		rtpTrack, err := webrtc.NewTrackLocalStaticRTP(
			webrtc.RTPCodecCapability{
				MimeType:  webrtc.MimeTypeVP9,
				ClockRate: 90000,
			},
			"video", "ivf",
		)
		if err != nil {
			cancel()
			return "", nil, fmt.Errorf("%w: create track: %v", rtcbench.ErrCannotJoinRoom, err)
		}
		// Declare all SVC spatial layers to the SFU so it forwards them correctly.
		// Without this the SFU treats the track as single-layer and strips S1/S2.
		svcLayers := buildSVCLayers(svc.Config)
		pubOpts := &lksdk.TrackPublicationOptions{
			Name:        "video",
			VideoWidth:  int(svc.Config.Widths[svc.Config.NumSpatialLayers-1]),
			VideoHeight: int(svc.Config.Heights[svc.Config.NumSpatialLayers-1]),
			VideoLayers: svcLayers,
		}
		publication, err := room.LocalParticipant.PublishTrack(rtpTrack, pubOpts)
		if err != nil {
			cancel()
			return "", nil, fmt.Errorf("%w: publish track: %v", rtcbench.ErrCannotJoinRoom, err)
		}
		l.Infof("SVC config: %d spatial x %d temporal layers (GCC target=%d bps)", svc.Config.NumSpatialLayers, svc.Config.NumTemporalLayers, svc.Config.TargetBitrateBps)
		go ivf.SVCLoopIntoTrackUntil(loopCtx, l, rtpTrack, p.cameras.NewSource(), svc.Config, getTargetBitrate)
		return publication.SID(), cancel, nil
	} else {
		sampleTrack, err := webrtc.NewTrackLocalStaticSample(
			webrtc.RTPCodecCapability{
				MimeType:  webrtc.MimeTypeVP9,
				ClockRate: 90000,
			},
			"video", "ivf",
		)
		if err != nil {
			cancel()
			return "", nil, fmt.Errorf("%w: create track: %v", rtcbench.ErrCannotJoinRoom, err)
		}
		publication, err := room.LocalParticipant.PublishTrack(sampleTrack, &lksdk.TrackPublicationOptions{Name: "video"})
		if err != nil {
			cancel()
			return "", nil, fmt.Errorf("%w: publish track: %v", rtcbench.ErrCannotJoinRoom, err)
		}
		go ivf.LoopIntoTrackUntil(loopCtx, l, sampleTrack, p.cameras.NewSource(), keyframeRequested, p.tuning.Keyframes.MinInterval)
		return publication.SID(), cancel, nil
	}
}

// buildSVCLayers converts an SVCConfig into the VideoLayer slice needed by the
// LiveKit SFU to recognise this track as multi-spatial-layer VP9 SVC.
// Without these layers the SFU treats the track as single-layer and only
// forwards S0 packets, ignoring the SID field in the VP9 payload descriptor.
func buildSVCLayers(cfg ivf.SVCConfig) []*lkproto.VideoLayer {
	qualities := []lkproto.VideoQuality{
		lkproto.VideoQuality_LOW,
		lkproto.VideoQuality_MEDIUM,
		lkproto.VideoQuality_HIGH,
	}
	bitrates := ivf.LayerBitrates(cfg)
	layers := make([]*lkproto.VideoLayer, cfg.NumSpatialLayers)
	for i := range cfg.NumSpatialLayers {
		qi := i + (3 - cfg.NumSpatialLayers) // right-align to LOW/MED/HIGH
		layers[i] = &lkproto.VideoLayer{
			Quality: qualities[qi],
			Width:   uint32(cfg.Widths[i]),
			Height:  uint32(cfg.Heights[i]),
			Bitrate: uint32(bitrates[i]),
		}
	}
	return layers
}

// buildSubscribeWiring constructs the RoomCallback that ingests every
// subscribed remote track into the stats pipeline, plus any connect options
// needed for subscription management (maxSubscriptions capping). Shared by the
// viewer role and the mixed ("both") role so both receive identically.
func (p *Plugin) buildSubscribeWiring(l *log.Logger, roomID, userID string) (*lksdk.RoomCallback, []lksdk.ConnectOption) {
	onTrackSubscribed := func(track *webrtc.TrackRemote, pub *lksdk.RemoteTrackPublication, rp *lksdk.RemoteParticipant) {
		l.Infof("[pion] OnTrack: %s %s PT=%d", track.Kind(), track.Codec().MimeType, track.PayloadType())
		// Request highest quality so the SFU forwards the top spatial layer.
		if err := pub.SetVideoQuality(lkproto.VideoQuality_HIGH); err != nil {
			l.Errorf("[pion] SetVideoQuality: %v", err)
		}
		ssrc := track.SSRC()
		p.pipeline.ViewerManager.HandleTrack(track, nil, p.pipeline.Publisher, viewer.TrackHandlerOpts{
			StatsBufferSize:    p.statsBufferSize,
			PacketCaptureDir:   p.packetCaptureDir,
			EnableRecording:    p.enableRecording,
			RecordingDirectory: p.recordingDirectory,
			PacketsPerSample:   viewerPacketsPerSample,
			RoomID:             roomID,
			UserID:             userID,
			Logger:             l,
			Receiver:           &p.tuning.Receiver,
			SendPLI: func() {
				rp.WritePLI(ssrc)
				l.Infof("[rtcp] sent PLI ssrc=%d", ssrc)
			},
		})
	}

	cb := &lksdk.RoomCallback{
		ParticipantCallback: lksdk.ParticipantCallback{
			OnTrackSubscribed: onTrackSubscribed,
		},
	}

	var opts []lksdk.ConnectOption
	if p.maxSubscriptions > 0 {
		// Limit subscriptions: subscribe to first maxSubscriptions video tracks only.
		opts = append(opts, lksdk.WithAutoSubscribe(false))
		cb.ParticipantCallback.OnTrackPublished = func(pub *lksdk.RemoteTrackPublication, rp *lksdk.RemoteParticipant) {
			if pub.Kind() != lksdk.TrackKindVideo {
				return
			}
			n := atomic.AddInt32(&p.subscriptionCount, 1)
			if int(n) > p.maxSubscriptions {
				atomic.AddInt32(&p.subscriptionCount, -1)
				return
			}
			if err := pub.SetSubscribed(true); err != nil {
				l.Errorf("[viewer] SetSubscribed failed: %v", err)
				atomic.AddInt32(&p.subscriptionCount, -1)
			}
		}
		l.Infof("subscribe: maxSubscriptions=%d (auto-subscribe disabled)", p.maxSubscriptions)
	}
	return cb, opts
}

func (p *Plugin) joinViewer(ctx context.Context, l *log.Logger, roomID, userID string, impairment *pionutil.ImpairmentBinding) (*lksdk.Room, error) {
	cb, opts := p.buildSubscribeWiring(l, roomID, userID)
	opts = append(opts, lksdk.WithInterceptors([]interceptor.Factory{gcc.NACKRepairFactory{}}), lksdk.WithIncludeDefaultInterceptors(true))
	if opt, err := p.networkOption(impairment); err != nil {
		return nil, fmt.Errorf("%w: build impairment net: %v", rtcbench.ErrCannotJoinRoom, err)
	} else if opt != nil {
		opts = append(opts, opt)
	}

	room, err := lksdk.ConnectToRoom(p.wsURL, lksdk.ConnectInfo{
		APIKey:              p.apiKey,
		APISecret:           p.apiSecret,
		RoomName:            roomID,
		ParticipantIdentity: userID,
	}, cb, opts...)
	if err != nil {
		return nil, fmt.Errorf("%w: connect to room: %v", rtcbench.ErrCannotJoinRoom, err)
	}
	l.Infof("connected to room %s as viewer", roomID)
	return room, nil
}

// connectBothRoom connects a mixed-role ("both") participant that simultaneously
// subscribes to every other participant (receive side, identical to a viewer)
// and is set up to publish its own video (send side, identical to a sender).
// The actual publish happens later via PublishVideo; here we resolve SVC and,
// when enabled, attach the GCC interceptor chain that drives adaptive bitrate.
func (p *Plugin) connectBothRoom(ctx context.Context, l *log.Logger, roomID, userID string, impairment *pionutil.ImpairmentBinding, keyframeRequested *atomic.Bool, padding *gcc.Padding, descriptor *vp9.DescriptorLink) (*lksdk.Room, func() int, error) {
	// Receive side: auto-subscribe stays enabled (unless maxSubscriptions caps it).
	cb, connectOpts := p.buildSubscribeWiring(l, roomID, userID)

	if opt, err := p.networkOption(impairment); err != nil {
		return nil, nil, fmt.Errorf("%w: build impairment net: %v", rtcbench.ErrCannotJoinRoom, err)
	} else if opt != nil {
		connectOpts = append(connectOpts, opt)
	}

	svc := ivf.ResolveSVC(p.cameras.Paths(), p.svcConfig.Mode, p.svcConfig.SpatialLayers, p.svcConfig.TemporalLayers, ivf.DefaultSVCTargetBitrateBps)
	var getTargetBitrate func() int
	if svc.Enabled {
		start, _, maximum := p.tuning.BandwidthEstimation.Bounds(svc.Config.TargetBitrateBps)
		interceptors, getBitrate, err := lkinternal.SenderInterceptors(p.tuning, start, maximum, padding)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: build interceptors: %v", rtcbench.ErrCannotJoinRoom, err)
		}
		getTargetBitrate = getBitrate
		if factory, option := p.dependencyDescriptor(svc.Config, descriptor); factory != nil {
			// Above the estimator, so its padding copies carry the descriptor too. Offered only
			// with it: LiveKit drops packets without one once a publisher negotiates it.
			interceptors = append(interceptors, factory)
			connectOpts = append(connectOpts, option)
		}
		interceptors = append(interceptors, gcc.KeyframeRequestInterceptor{Requested: keyframeRequested})
		connectOpts = append(connectOpts, lksdk.WithInterceptors(interceptors), lksdk.WithIncludeDefaultInterceptors(true))
	} else {
		connectOpts = append(connectOpts,
			lksdk.WithInterceptors([]interceptor.Factory{gcc.NACKRepairFactory{}, gcc.KeyframeRequestInterceptor{Requested: keyframeRequested}}),
			lksdk.WithIncludeDefaultInterceptors(true),
		)
	}

	room, err := lksdk.ConnectToRoom(p.wsURL, lksdk.ConnectInfo{
		APIKey:              p.apiKey,
		APISecret:           p.apiSecret,
		RoomName:            roomID,
		ParticipantIdentity: userID,
	}, cb, connectOpts...)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: connect to room: %v", rtcbench.ErrCannotJoinRoom, err)
	}
	l.Infof("connected to room %s as both (publish+subscribe, SVC=%v)", roomID, svc.Enabled)
	return room, getTargetBitrate, nil
}

func (p *Plugin) networkOption(impairment *pionutil.ImpairmentBinding) (lksdk.ConnectOption, error) {
	if impairment == nil {
		if p.clientIP == "" {
			return nil, nil
		}
		return lksdk.WithSettingEngineMutator(func(se *webrtc.SettingEngine) {
			se.SetIPFilter(func(ip net.IP) bool { return ip.String() == p.clientIP })
		}), nil
	}
	mutator, err := pionutil.NewSettingEngineMutator(impairment)
	if err != nil {
		return nil, err
	}
	return lksdk.WithSettingEngineMutator(mutator), nil
}
