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

func TestControlLoopCapSchedule(t *testing.T) {
	if testing.Short() {
		t.Skip("60-second network control-loop regression")
	}
	const initial = 3_500_000
	layerRates := []int{200_000, 800_000, 2_500_000}
	source := &controlLoopSource{}
	const cap = 2_000_000
	const downAt, upAt, endAt = 20, 40, 60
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
	defer router.Stop()
	profile := &pionutil.ImpairmentProfile{Name: "control", BandwidthBps: 10_000_000, BaseLatency: 20 * time.Millisecond, Seed: 7}
	factories, _, err := gcc.SenderFactories(nil, initial, gcc.MaxBitrateFor(initial))
	if err != nil {
		t.Fatal(err)
	}
	padding := &gcc.Padding{}
	keyframeRequested := &atomic.Bool{}
	factories = append(factories, gcc.KeyframeRequestInterceptor{Requested: keyframeRequested})
	created := make(chan cc.BandwidthEstimator, 1)
	probeFactory, err := cc.NewInterceptor(func() (cc.BandwidthEstimator, error) {
		e, err := gcc.NewBandwidthEstimator(initial, gcc.MaxBitrateFor(initial))
		if err == nil {
			e.PadThrough(padding)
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
	defer senderPC.Close()
	receiverPC, err := recvAPI.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer receiverPC.Close()
	// The deferred closes change ICE state after the test has returned, when logging panics.
	var finished atomic.Bool
	defer finished.Store(true)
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
	estimator := <-created
	track, err := pionutil.NewVP9RTPTrack("control")
	if err != nil {
		t.Fatal(err)
	}
	sender, err := senderPC.AddTrack(track)
	if err != nil {
		t.Fatal(err)
	}
	go pionutil.ReadSenderRTCP(sender)
	var statsMu sync.Mutex
	stats := vp9_stats.NewFrameStatistics(768)
	var received atomic.Int64
	receiverPC.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		statsMu.Lock()
		stats.SetOnFrameLost(func(int64) {
			_ = receiverPC.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(remote.SSRC())}})
		})
		statsMu.Unlock()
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
			received.Add(int64(len(packet.Payload)))
			statsMu.Lock()
			stats.AcceptPacket(time.Now().UnixMicro(), packet.SequenceNumber, packet.Timestamp, len(packet.Payload), &desc, packet.Marker)
			statsMu.Unlock()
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
	defer cancel()
	cfg := ivf.SVCConfig{Pad: padding.Pad, KeyframeRequested: keyframeRequested, NumSpatialLayers: 3, NumTemporalLayers: 3, TargetBitrateBps: initial, LayerBitratesBps: layerRates, Widths: []uint16{480, 960, 1920}, Heights: []uint16{270, 540, 1080}}
	cfg.PaddingBitrateBps = ivf.PadUpToBitrate(cfg)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ivf.SVCLoopIntoTrackUntil(ctx, log.NewRegistry(nil, nil).NewLogger("control", ""), track, source, cfg, estimator.GetTargetBitrate)
	}()
	defer func() { cancel(); <-done }()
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
	topBefore, topOff, topAfter := false, false, false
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
		if second >= downAt-10 && second < downAt && sample.FrameSID == 2 {
			topBefore = true
		}
		if second >= downAt+1 && second <= downAt+5 && sample.FrameSID < 2 {
			topOff = true
		}
		if second >= upAt+1 && second <= upAt+15 && sample.FrameSID == 2 {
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
		t.Fatalf("top before=%v off within5s=%v recovered within15s=%v estimate violations=%v", topBefore, topOff, topAfter, violations)
	}
}

func (s *controlLoopSource) Close() error { return nil }
