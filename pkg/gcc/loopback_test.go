package gcc_test

import (
	"context"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/interceptor/pkg/cc"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
	"github.com/rtcbench/rtcbench/pkg/gcc"
	"github.com/rtcbench/rtcbench/pkg/ivf"
	"github.com/rtcbench/rtcbench/pkg/log"
	"github.com/rtcbench/rtcbench/pkg/pionutil"
	"github.com/rtcbench/rtcbench/pkg/tuning"
	"github.com/rtcbench/rtcbench/pkg/vp9"
	"github.com/rtcbench/rtcbench/pkg/vp9_stats"
)

type controlLoopSource struct{ frame int }

func (s *controlLoopSource) NextFrame() ([]byte, time.Duration, error) {
	layers := make([][]byte, 3)
	for i, bitrate := range []int{200_000, 800_000, 2_500_000} {
		layers[i] = make([]byte, bitrate/8/30)
		layers[i][0] = 0x86
		if s.frame%32 == 0 {
			copy(layers[i], []byte{0x82, 0x49, 0x83, 0x42, 0, 0, 0, 0, 0})
		}
	}
	s.frame++
	return ivf.BuildSuperframe(layers), time.Second / 30, nil
}

func (s *controlLoopSource) SkipToKeyframe() bool { s.frame = (s.frame + 31) / 32 * 32; return true }

type controlLoop struct {
	estimator cc.BandwidthEstimator
	router    *pionutil.ImpairmentRouter
	statsMu   sync.Mutex
	stats     *vp9_stats.FrameStatistics
	received  atomic.Int64
	started   time.Time
}

func startControlLoop(t *testing.T, profile *pionutil.ImpairmentProfile, layerRates []int, content int, source ivf.FrameSource, before func(*gcc.BandwidthEstimator)) *controlLoop {
	t.Helper()
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	serverIP := ""
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addresses {
			ip, _, err := net.ParseCIDR(addr.String())
			if err == nil && ip.To4() != nil && !ip.IsLoopback() {
				serverIP = ip.String()
				break
			}
		}
		if serverIP != "" {
			break
		}
	}
	if serverIP == "" {
		t.Skip("control-loop test requires a local IPv4 interface")
	}
	router, err := pionutil.NewImpairmentRouter(serverIP, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = router.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { router.Stop() })
	start, _, maximum := tuning.Default().BandwidthEstimation.Bounds(content)
	factories, _, err := gcc.SenderFactories(nil, start, maximum)
	if err != nil {
		t.Fatal(err)
	}
	padding := &gcc.Padding{}
	keyframeRequested := &atomic.Bool{}
	factories = append(factories, gcc.KeyframeRequestInterceptor{Requested: keyframeRequested})
	created := make(chan cc.BandwidthEstimator, 1)
	probeFactory, err := cc.NewInterceptor(func() (cc.BandwidthEstimator, error) {
		e, err := gcc.NewBandwidthEstimator(start, maximum)
		if err == nil {
			e.PadThrough(padding)
			if before != nil {
				before(e)
			}
		}
		return e, err
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, factory := range factories {
		if _, ok := factory.(*cc.InterceptorFactory); ok {
			factories[i] = probeFactory
		}
	}
	for _, factory := range factories {
		if factory, ok := factory.(*cc.InterceptorFactory); ok {
			factory.OnNewPeerConnection(func(_ string, e cc.BandwidthEstimator) { created <- e })
		}
	}
	sendAPI, err := pionutil.NewAPI("", 98, pionutil.WithImpairment(&pionutil.ImpairmentBinding{Router: router, Profile: profile}), pionutil.WithInterceptors(factories))
	if err != nil {
		t.Fatal(err)
	}
	recvAPI, err := pionutil.NewAPI(serverIP, 98)
	if err != nil {
		t.Fatal(err)
	}
	senderPC, err := sendAPI.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { senderPC.Close() })
	receiverPC, err := recvAPI.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { receiverPC.Close() })
	// The deferred closes change ICE state after the test has returned, when logging panics.
	var finished atomic.Bool
	t.Cleanup(func() { finished.Store(true) })
	senderPC.OnICEConnectionStateChange(func(state webrtc.ICEConnectionState) {
		if !finished.Load() {
			t.Logf("sender ICE: %s", state)
		}
	})
	receiverPC.OnICEConnectionStateChange(func(state webrtc.ICEConnectionState) {
		if !finished.Load() {
			t.Logf("receiver ICE: %s", state)
		}
	})
	loop := &controlLoop{estimator: <-created, router: router, stats: vp9_stats.NewFrameStatistics(768)}
	track, err := pionutil.NewVP9RTPTrack("control")
	if err != nil {
		t.Fatal(err)
	}
	sender, err := senderPC.AddTrack(track)
	if err != nil {
		t.Fatal(err)
	}
	go pionutil.ReadSenderRTCP(sender)
	receiverPC.OnTrack(func(remote *webrtc.TrackRemote, receiver *webrtc.RTPReceiver) {
		go func() {
			for {
				if _, _, err := receiver.ReadRTCP(); err != nil {
					return
				}
			}
		}()
		loop.statsMu.Lock()
		loop.stats.SetOnFrameLost(func(int64) {
			_ = receiverPC.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(remote.SSRC())}})
		})
		loop.statsMu.Unlock()
		for {
			packet, attributes, err := remote.ReadRTP()
			if err != nil {
				return
			}
			gcc.ObserveNACKRepair(attributes, packet.SSRC, packet.SequenceNumber, uint32(remote.RtxSSRC()))
			if len(packet.Payload) == 0 {
				continue
			}
			var desc vp9.PayloadDescriptor
			if vp9.ParseVP9PayloadDescriptor(packet.Payload, &desc) != nil {
				continue
			}
			loop.received.Add(int64(len(packet.Payload)))
			loop.statsMu.Lock()
			loop.stats.AcceptPacket(time.Now().UnixMicro(), packet.SequenceNumber, packet.Timestamp, len(packet.Payload), &desc, packet.Marker)
			loop.statsMu.Unlock()
		}
	})
	connected := make(chan struct{})
	receiverConnected := make(chan struct{})
	var once sync.Once
	var receiverOnce sync.Once
	receiverPC.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateConnected {
			receiverOnce.Do(func() { close(receiverConnected) })
		}
	})
	senderPC.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateConnected {
			once.Do(func() { close(connected) })
		}
	})
	signal := func(from, to *webrtc.PeerConnection, description webrtc.SessionDescription) {
		t.Helper()
		gather := webrtc.GatheringCompletePromise(from)
		if err := from.SetLocalDescription(description); err != nil {
			t.Fatal(err)
		}
		select {
		case <-gather:
		case <-time.After(5 * time.Second):
			t.Fatal("ICE gathering timeout")
		}
		if err := to.SetRemoteDescription(*from.LocalDescription()); err != nil {
			t.Fatal(err)
		}
	}
	offer, err := senderPC.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	signal(senderPC, receiverPC, offer)
	answer, err := receiverPC.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	signal(receiverPC, senderPC, answer)
	select {
	case <-connected:
	case <-time.After(10 * time.Second):
		t.Fatalf("loopback connection timeout: server=%s sender=%s receiver=%s\noffer=%s\nanswer=%s", serverIP, senderPC.ConnectionState(), receiverPC.ConnectionState(), senderPC.LocalDescription().SDP, receiverPC.LocalDescription().SDP)
	}
	// Sender readiness precedes the remote DTLS handshake; start the cap schedule only after both are ready.
	select {
	case <-receiverConnected:
	case <-time.After(10 * time.Second):
		t.Fatal("loopback receiver DTLS transport timed out")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cfg := ivf.SVCConfig{Pad: padding.Pad, KeyframeRequested: keyframeRequested, NumSpatialLayers: 3, NumTemporalLayers: 3, TargetBitrateBps: content, LayerBitratesBps: layerRates, Widths: []uint16{480, 960, 1920}, Heights: []uint16{270, 540, 1080}, MaxAllocatedBitrate: padding.SetMaxAllocatedBitrate}
	cfg.PaddingBitrateBps = ivf.PadUpToBitrate(cfg)
	done := make(chan struct{})
	loop.started = time.Now()
	go func() {
		defer close(done)
		ivf.SVCLoopIntoTrackUntil(ctx, log.NewRegistry(nil, nil).NewLogger("control", ""), track, source, cfg, loop.estimator.GetTargetBitrate)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return loop
}

func TestControlLoopCapSchedule(t *testing.T) {
	if testing.Short() {
		t.Skip("75-second network control-loop regression")
	}
	const initial = 3_500_000
	layerRates := []int{200_000, 800_000, 2_500_000}
	const cap = 2_000_000
	const downAt, upAt, endAt = 20, 40, 75
	profile := &pionutil.ImpairmentProfile{Name: "control", BandwidthBps: 10_000_000, BaseLatency: 20 * time.Millisecond, Seed: 7}
	loop := startControlLoop(t, profile, layerRates, initial, &controlLoopSource{}, nil)
	estimator, router := loop.estimator, loop.router
	stats := loop.stats
	statsMu := &loop.statsMu
	received := &loop.received
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	lastBytes := int64(0)
	var estimateMu sync.Mutex
	watchEstimate := false
	minimum, maximum := cap, cap
	estimator.OnTargetBitrateChange(func(rate int) {
		estimateMu.Lock()
		defer estimateMu.Unlock()
		if watchEstimate {
			minimum, maximum = min(minimum, rate), max(maximum, rate)
		}
	})
	topBefore, topOff, topAfter, joinTop := false, false, false, false
	var violations []string
	for tick := 1; tick <= endAt*5; tick++ {
		<-ticker.C
		statsMu.Lock()
		stats.Tick(time.Now().UnixMicro())
		if tick%5 != 0 {
			statsMu.Unlock()
			continue
		}
		second := tick / 5
		var sample vp9_stats.VideoQualitySample
		stats.TakeSample(&sample)
		statsMu.Unlock()
		bytes := received.Load()
		receiverRate := (bytes - lastBytes) * 8
		t.Logf("%ds target=%d bps receiver=%d bps height=%d fps=%.2f stats=%v", second, estimator.GetTargetBitrate(), receiverRate, sample.FrameHeight, sample.IntervalFPS, estimator.GetStats())
		lastBytes = bytes
		if second > endAt-5 && (sample.FrameSID != 2 || sample.IntervalFPS <= 0 || receiverRate < initial*4/5) {
			violations = append(violations, fmt.Sprintf("%ds recovery: SID=%d fps=%.2f receiver=%d", second, sample.FrameSID, sample.IntervalFPS, receiverRate))
		}
		if second < downAt && sample.FrameSID == 2 && !joinTop {
			joinTop = true
			t.Logf("top layer received in second %d after the join", second)
		}
		if second >= downAt-10 && second < downAt && sample.FrameSID == 2 {
			topBefore = true
		}
		if second >= downAt+1 && second <= downAt+5 && sample.FrameSID < 2 {
			topOff = true
		}
		if second >= upAt+1 && second <= upAt+30 && sample.FrameSID == 2 {
			if !topAfter {
				t.Logf("top layer back %ds after the cap was lifted", second-upAt)
			}
			topAfter = true
		}
		if second >= downAt+5 && second < upAt {
			bitrate := estimator.GetTargetBitrate()
			if bitrate < cap*3/4 || bitrate > cap*5/4 {
				violations = append(violations, fmt.Sprintf("%ds estimate=%d", second, bitrate))
			}
		}
		if second == downAt+5 || second == upAt {
			estimateMu.Lock()
			watchEstimate = second == downAt+5
			if watchEstimate {
				minimum = estimator.GetTargetBitrate()
				maximum = minimum
			}
			estimateMu.Unlock()
		}
		if second == downAt || second == upAt {
			next := *profile
			if second == downAt {
				next.BandwidthBps = cap
			}
			if err := router.UpdateProfile("control", &next); err != nil {
				t.Fatal(err)
			}
		}
	}
	estimateMu.Lock()
	if minimum < cap*3/4 || maximum > cap*5/4 {
		violations = append(violations, fmt.Sprintf("between-sample bounds: min=%d max=%d", minimum, maximum))
	}
	t.Logf("settled target range including callbacks: %d..%d bps", minimum, maximum)
	estimateMu.Unlock()
	if !topBefore || !topOff || !topAfter || len(violations) > 0 {
		t.Fatalf("top before=%v off within5s=%v recovered within30s=%v estimate violations=%v", topBefore, topOff, topAfter, violations)
	}
}

func (s *controlLoopSource) Close() error { return nil }
