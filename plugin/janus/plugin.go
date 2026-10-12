package janus

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
	"github.com/rtcbench/rtcbench"
	"github.com/rtcbench/rtcbench/pkg/gcc"
	"github.com/rtcbench/rtcbench/pkg/ivf"
	"github.com/rtcbench/rtcbench/pkg/log"
	"github.com/rtcbench/rtcbench/pkg/pionutil"
	"github.com/rtcbench/rtcbench/pkg/viewer"
	"github.com/rtcbench/rtcbench/plugin/janus/deployment"
	janus "github.com/rtcbench/rtcbench/plugin/janus/internal"
)

const (
	PluginID = "janus"

	cfgServerRoot    = "serverRoot"
	cfgAllowInsecure = "allowInsecureHttps"

	videoroomPlugin = "janus.plugin.videoroom"
)

type Plugin struct {
	client             *janus.Client
	log                *log.Logger
	logRegistry        *log.Registry
	clientIP           string
	publishers         int
	cameras            *ivf.Cameras
	svcConfig          rtcbench.SVCCameraConfig
	enableRecording    bool
	recordingDirectory string
	packetCaptureDir   string
	statsBufferSize    int
	pipeline           *rtcbench.StatsPipeline
	impairmentRouter   *pionutil.ImpairmentRouter
	observeReceiverRTT func(string, time.Duration)
}

var Deployment = deployment.Definition

func NewPlugin() rtcbench.Plugin {
	return &Plugin{}
}

func (p *Plugin) Setup(ctx context.Context, e rtcbench.PluginEnv) error {
	settings := e.Config().Spec.PluginConfig[PluginID].(map[string]any)
	baseURL := settings[cfgServerRoot].(string)
	p.publishers = e.Config().Spec.Conference.UsersPerRoom
	if value, present := settings["maxPublishers"]; present {
		limit, ok := value.(int)
		switch number := value.(type) {
		case uint64:
			limit = int(number)
			ok = limit > 0 && uint64(limit) == number
		case int64:
			limit = int(number)
			ok = int64(limit) == number
		case float64:
			limit = int(number)
			ok = float64(limit) == number
		}
		if !ok || limit < max(1, p.publishers) {
			return fmt.Errorf("janus: maxPublishers must be an integer at least usersPerRoom")
		}
		p.publishers = limit
	}
	allowInsecure := false
	if value, present := settings[cfgAllowInsecure]; present {
		var valid bool
		allowInsecure, valid = value.(bool)
		if !valid {
			return fmt.Errorf("janus: %s must be a boolean", cfgAllowInsecure)
		}
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = max(2, e.Config().Spec.Conference.UsersPerRoom*e.Config().Spec.Conference.TotalRooms*2)
	transport.MaxIdleConns = transport.MaxIdleConnsPerHost
	if allowInsecure {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	httpClient := &http.Client{Transport: transport}

	p.client = janus.NewClient(httpClient, baseURL)
	p.log = e.LogRegistry().NewLogger("janus", "")
	p.logRegistry = e.LogRegistry()

	info, err := p.client.GetInfo()
	if err != nil {
		return err
	}
	p.log.Infof("found Janus server: %q; version: %q", info["name"], info["version_string"])

	p.clientIP = e.Config().Spec.Network.ClientIP
	p.enableRecording = e.Config().Spec.Conference.Recording.Enabled
	p.recordingDirectory = e.Config().Spec.Conference.Recording.Directory
	p.statsBufferSize = e.Config().Spec.Conference.StatsBufferSize
	p.svcConfig = e.Config().Spec.Conference.Cameras.SVC

	pcapDir, err := rtcbench.SetupPacketCaptureDir(e.Config().Spec.Conference.PacketCapture)
	if err != nil {
		return fmt.Errorf("janus: %w", err)
	}
	p.packetCaptureDir = pcapDir

	// Validate that the conference name contains a parseable integer for the Janus room ID.
	if _, err := roomIDFromName(e.Config().Spec.Conference.Name); err != nil {
		return err
	}

	cams, err := rtcbench.LoadCamerasFromConfig(e.Config().Spec.Conference.Cameras)
	if err != nil {
		return fmt.Errorf("janus: %w", err)
	}
	p.cameras = cams

	p.pipeline = rtcbench.NewStatsPipeline(e)
	p.impairmentRouter = e.ImpairmentRouter()
	p.observeReceiverRTT = e.ObserveReceiverRTT

	return nil
}

// roomIDFromName parses the trailing digits of name as the Janus room ID.
// "room-1234" → 1234, "42" → 42, "42abc" → error, "nodigits" → error.
func roomIDFromName(name string) (int64, error) {
	end := len(name)
	if end == 0 || name[end-1] < '0' || name[end-1] > '9' {
		return 0, fmt.Errorf("janus: conference name %q must end with digits for room ID", name)
	}
	start := end - 1
	for start > 0 && name[start-1] >= '0' && name[start-1] <= '9' {
		start--
	}
	id, err := strconv.ParseInt(name[start:end], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("janus: could not parse room ID from %q: %w", name, err)
	}
	return id, nil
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
		log:        p.logRegistry.NewLogger("janus", fmt.Sprintf("[%s][%s]", cfg.Role, cfg.UserID)),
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
	session          *janus.Session
	pc               *webrtc.PeerConnection
	recvPC           *webrtc.PeerConnection
	startPublishLoop func() context.CancelFunc
	publishCancel    context.CancelFunc
	rttCancel        context.CancelFunc
}

func (p *participant) JoinRoom(ctx context.Context, req *rtcbench.JoinRequest) error {
	if req == nil || req.RoomID == "" {
		return rtcbench.ErrMissingRoomID
	}

	roomID, err := roomIDFromName(req.RoomID)
	if err != nil {
		return err
	}

	p.mu.Lock()
	if p.session != nil {
		p.mu.Unlock()
		return rtcbench.ErrConnectionExists
	}
	p.mu.Unlock()

	if p.role != rtcbench.Sender && p.role != rtcbench.Viewer && p.role != rtcbench.Both {
		return rtcbench.ErrUnsupportedRole
	}
	session, handleID, joined, err := p.plugin.joinPublisher(ctx, p.log, roomID, p.userID)
	if err != nil {
		return err
	}
	var pc, recvPC *webrtc.PeerConnection
	var startPublishLoop func() context.CancelFunc
	if p.role != rtcbench.Viewer {
		pc, startPublishLoop, err = p.plugin.startSender(p.log, session, handleID, p.impairment)
	}
	if err == nil && p.role != rtcbench.Sender {
		recvPC, err = p.plugin.subscribe(p.log, session, handleID, joined, roomID, p.userID, p.impairment)
	}
	if err != nil {
		session.Close()
		if pc != nil {
			_ = pc.Close()
		}
		return err
	}
	var rttCancel context.CancelFunc
	if recvPC != nil && p.plugin.observeReceiverRTT != nil {
		rttCtx, cancel := context.WithCancel(ctx)
		rttCancel = cancel
		go pionutil.PollPeerConnectionRTT(rttCtx, 2*time.Second,
			func() *webrtc.PeerConnection { return recvPC },
			func(rtt time.Duration) { p.plugin.observeReceiverRTT(p.userID, rtt) },
		)
	}

	p.mu.Lock()
	p.session = session
	p.pc = pc
	p.recvPC = recvPC
	p.startPublishLoop = startPublishLoop
	p.rttCancel = rttCancel
	p.mu.Unlock()
	return nil
}

func (p *participant) LeaveRoom(ctx context.Context, req *rtcbench.LeaveRequest) error {
	return p.Close()
}

func (p *participant) Close() error {
	p.mu.Lock()
	session := p.session
	pc := p.pc
	recvPC := p.recvPC
	publishCancel := p.publishCancel
	rttCancel := p.rttCancel
	p.session = nil
	p.pc = nil
	p.recvPC = nil
	p.startPublishLoop = nil
	p.publishCancel = nil
	p.rttCancel = nil
	p.mu.Unlock()

	if publishCancel != nil {
		publishCancel()
	}
	if rttCancel != nil {
		rttCancel()
	}
	if session != nil {
		session.Close()
	}
	if recvPC != nil {
		_ = recvPC.Close()
	}
	if pc != nil {
		return pc.Close()
	}
	return nil
}

func (p *participant) PublishVideo(ctx context.Context, req *rtcbench.PublishVideoRequest) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.role != rtcbench.Sender && p.role != rtcbench.Both {
		return rtcbench.ErrUnsupportedCapability
	}
	if p.session == nil || p.pc == nil {
		return fmt.Errorf("%w: participant not joined", rtcbench.ErrCannotJoinRoom)
	}
	if p.publishCancel != nil {
		return nil
	}
	if p.startPublishLoop == nil {
		return rtcbench.ErrUnsupportedCapability
	}
	p.publishCancel = p.startPublishLoop()
	return nil
}

func (p *participant) UnpublishVideo(ctx context.Context, req *rtcbench.UnpublishVideoRequest) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.role != rtcbench.Sender && p.role != rtcbench.Both {
		return rtcbench.ErrUnsupportedCapability
	}
	if p.publishCancel == nil {
		return nil
	}
	p.publishCancel()
	p.publishCancel = nil
	return nil
}

func (p *Plugin) joinPublisher(ctx context.Context, l *log.Logger, roomID int64, userID string) (*janus.Session, int64, *janus.JanusMsg, error) {
	sessionID, err := p.client.CreateSession()
	if err != nil {
		return nil, 0, nil, fmt.Errorf("%w: create session: %v", rtcbench.ErrCannotJoinRoom, err)
	}
	l.Infof("session created: %d", sessionID)

	session := janus.NewSession(ctx, p.client, sessionID, l)

	handleID, err := p.client.AttachPlugin(sessionID, videoroomPlugin)
	if err != nil {
		session.Close()
		return nil, 0, nil, fmt.Errorf("%w: attach plugin: %v", rtcbench.ErrCannotJoinRoom, err)
	}
	l.Infof("handle attached: %d", handleID)

	body := map[string]any{
		"request": "join",
		"ptype":   "publisher",
		"room":    roomID,
		"display": userID,
	}
	joined, err := session.Send(handleID, body, nil)
	if err == nil && joined.PluginData != nil && joined.PluginData.Data["error_code"] == float64(426) {
		_, err = session.Send(handleID, map[string]any{
			"request": "create", "room": roomID,
			"publishers": p.publishers, "videocodec": "vp9",
		}, nil)
		if err == nil {
			joined, err = session.Send(handleID, body, nil)
		}
	}
	if err != nil {
		session.Close()
		return nil, 0, nil, fmt.Errorf("%w: join: %v", rtcbench.ErrCannotJoinRoom, err)
	}
	if joined.PluginData == nil || joined.PluginData.Data["videoroom"] != "joined" {
		session.Close()
		return nil, 0, nil, fmt.Errorf("%w: unexpected join response: %v", rtcbench.ErrCannotJoinRoom, joined)
	}
	l.Infof("joined room %d as publisher", roomID)

	return session, handleID, joined, nil
}

func (p *Plugin) startSender(l *log.Logger, session *janus.Session, handleID int64, impairment *pionutil.ImpairmentBinding) (*webrtc.PeerConnection, func() context.CancelFunc, error) {
	if p.cameras == nil {
		return nil, nil, fmt.Errorf("%w: no IVF files configured for sender", rtcbench.ErrCannotJoinRoom)
	}
	var err error
	svc := ivf.ResolveSVC(p.cameras.Paths(), p.svcConfig.Mode, p.svcConfig.SpatialLayers, p.svcConfig.TemporalLayers, ivf.DefaultSVCTargetBitrateBps)
	keyframeRequested := &atomic.Bool{}
	svc.Config.KeyframeRequested = keyframeRequested
	padding := &gcc.Padding{}
	if svc.Enabled {
		if err := ivf.UseLadder(&svc.Config, p.cameras.Paths(), p.svcConfig.Ladder); err != nil {
			session.Close()
			return nil, nil, fmt.Errorf("%w: %v", rtcbench.ErrCannotJoinRoom, err)
		}
		svc.Config.SendCounts = padding.SendCounts
	}
	svc.Config.PaddingBitrateBps = ivf.PadUpToBitrate(svc.Config)
	svc.Config.Pad = padding.Pad

	var (
		pc        *webrtc.PeerConnection
		offerSDP  string
		startLoop func() context.CancelFunc
	)

	if svc.Enabled {
		var rtpTrack *webrtc.TrackLocalStaticRTP
		var getBitrate func() int
		pc, rtpTrack, getBitrate, offerSDP, err = janus.StartPionPublisher(l, p.clientIP, svc.Config.TargetBitrateBps, impairment, keyframeRequested, padding)
		if err != nil {
			session.Close()
			return nil, nil, fmt.Errorf("%w: pion publisher: %v", rtcbench.ErrCannotJoinRoom, err)
		}
		l.Infof("SVC config: %d spatial x %d temporal layers", svc.Config.NumSpatialLayers, svc.Config.NumTemporalLayers)
		startLoop = func() context.CancelFunc {
			loopCtx, cancel := context.WithCancel(context.Background())
			go ivf.SVCLoopIntoTrackUntil(loopCtx, l, rtpTrack, p.cameras.NewSource(), svc.Config, getBitrate)
			return cancel
		}
	} else {
		var sampleTrack *webrtc.TrackLocalStaticSample
		pc, sampleTrack, offerSDP, err = janus.StartSimplePublisher(l, p.clientIP, impairment, keyframeRequested)
		if err != nil {
			session.Close()
			return nil, nil, fmt.Errorf("%w: pion publisher: %v", rtcbench.ErrCannotJoinRoom, err)
		}
		startLoop = func() context.CancelFunc {
			loopCtx, cancel := context.WithCancel(context.Background())
			go ivf.LoopIntoTrackUntil(loopCtx, l, sampleTrack, p.cameras.NewSource(), keyframeRequested)
			return cancel
		}
	}

	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		l.Infof("[pion] ConnectionState: %s", s)
	})

	configured, err := session.Send(handleID, map[string]any{
		"request":    "publish",
		"videocodec": "vp9",
	}, &janus.JSEP{Type: "offer", SDP: offerSDP})
	if err != nil {
		session.Close()
		_ = pc.Close()
		return nil, nil, fmt.Errorf("%w: publish: %v", rtcbench.ErrCannotJoinRoom, err)
	}
	if configured.PluginData != nil {
		if errMsg, ok := configured.PluginData.Data["error"].(string); ok {
			errCode, _ := configured.PluginData.Data["error_code"].(float64)
			session.Close()
			_ = pc.Close()
			return nil, nil, fmt.Errorf("%w: publish: janus error %d: %s", rtcbench.ErrCannotJoinRoom, int(errCode), errMsg)
		}
	}
	if configured.JSEP == nil {
		session.Close()
		_ = pc.Close()
		return nil, nil, fmt.Errorf("%w: publish response missing JSEP answer", rtcbench.ErrCannotJoinRoom)
	}
	l.Infof("configured, got JSEP answer")

	if err := pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer,
		SDP:  configured.JSEP.SDP,
	}); err != nil {
		session.Close()
		_ = pc.Close()
		return nil, nil, fmt.Errorf("%w: SetRemoteDescription: %v", rtcbench.ErrCannotJoinRoom, err)
	}

	return pc, startLoop, nil
}

func (p *Plugin) subscribe(l *log.Logger, session *janus.Session, pubHandleID int64, joined *janus.JanusMsg, roomID int64, userID string, impairment *pionutil.ImpairmentBinding) (*webrtc.PeerConnection, error) {
	subHandleID, err := p.client.AttachPlugin(session.ID(), videoroomPlugin)
	if err != nil {
		return nil, fmt.Errorf("%w: attach subscriber: %v", rtcbench.ErrCannotJoinRoom, err)
	}
	pc, err := janus.NewSubscriber(l, p.clientIP, impairment)
	if err != nil {
		return nil, err
	}

	pc.OnTrack(func(track *webrtc.TrackRemote, receiver *webrtc.RTPReceiver) {
		l.Infof("[pion] OnTrack: %s %s PT=%d", track.Kind(), track.Codec().MimeType, track.PayloadType())
		ssrc := track.SSRC()
		p.pipeline.ViewerManager.HandleTrack(track, receiver, p.pipeline.Publisher, viewer.TrackHandlerOpts{
			StatsBufferSize:    p.statsBufferSize,
			PacketCaptureDir:   p.packetCaptureDir,
			EnableRecording:    p.enableRecording,
			RecordingDirectory: p.recordingDirectory,
			RoomID:             fmt.Sprintf("%d", roomID),
			UserID:             userID,
			Logger:             l,
			SendPLI: func() {
				if writeErr := pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(ssrc)}}); writeErr != nil {
					l.Errorf("[rtcp] WritePLI: %v", writeErr)
				} else {
					l.Infof("[rtcp] sent PLI ssrc=%d", ssrc)
				}
			},
		})
	})

	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		l.Infof("[pion] ConnectionState: %s", s)
	})

	go func() {
		known := map[float64]bool{}
		attached := false
		update := func(msg *janus.JanusMsg) error {
			if msg.PluginData == nil {
				return nil
			}
			data := msg.PluginData.Data
			for _, key := range []string{"unpublished", "leaving"} {
				if id, ok := data[key].(float64); ok {
					delete(known, id)
				}
			}
			pubs, _ := data["publishers"].([]any)
			streams := publisherStreams(pubs, known)
			if len(streams) == 0 {
				return nil
			}
			body := map[string]any{"request": "subscribe", "streams": streams}
			if !attached {
				body["request"], body["ptype"], body["room"] = "join", "subscriber", roomID
			}
			response, err := session.Send(subHandleID, body, nil)
			if err != nil {
				return err
			}
			if response.JSEP == nil {
				return fmt.Errorf("subscriber response missing offer: %v", response.PluginData)
			}
			answer, err := janus.AnswerSubscriber(pc, response.JSEP.SDP)
			if err != nil {
				return err
			}
			if _, err := session.Send(subHandleID, map[string]any{"request": "start"}, &janus.JSEP{Type: "answer", SDP: answer}); err != nil {
				return err
			}
			attached = true
			for _, stream := range streams {
				known[stream["feed"].(float64)] = true
			}
			return nil
		}
		if err := update(joined); err != nil {
			l.Errorf("subscribe: %v", err)
		}
		for {
			select {
			case <-session.Done():
				return
			case event := <-session.Events():
				if event.Sender == pubHandleID {
					if err := update(event); err != nil {
						l.Errorf("subscribe: %v", err)
					}
				}
			}
		}
	}()
	return pc, nil
}

func publisherStreams(publishers []any, known map[float64]bool) []map[string]any {
	var streams []map[string]any
	for _, publisher := range publishers {
		pub, _ := publisher.(map[string]any)
		id, ok := pub["id"].(float64)
		if ok && !known[id] {
			streams = append(streams, map[string]any{"feed": id})
		}
	}
	return streams
}
