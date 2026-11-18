package ivf

import (
	"context"
	"math"
	"math/rand/v2"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
	vp9hdr "github.com/pion/rtp/codecs/vp9"
	"github.com/pion/webrtc/v4"
	"github.com/rtcbench/rtcbench/pkg/log"
	"github.com/rtcbench/rtcbench/pkg/tuning"
	"github.com/rtcbench/rtcbench/pkg/vp9"
)

// SVCConfig describes the SVC layer structure for the send loop.
type SVCConfig struct {
	NumSpatialLayers  int
	NumTemporalLayers int
	Widths            []uint16 // resolution per spatial layer
	Heights           []uint16 // resolution per spatial layer
	TargetBitrateBps  int      // encoding bitrate for the full layer set (used for layer selection)
	LayerBitratesBps  []int
	Tuning            *tuning.WebRTC
	Extensions        vp9.HeaderExtensions
	// PaddingBitrateBps pads up to min(it, target) through Pad; see PadUpToBitrate. Pad is
	// called at least once a picture and returns the padding and retransmissions sent since its last call.
	PaddingBitrateBps int
	Pad               func(bytes int) int
	// Ladder replaces the frame source with encodings of the recording at other rates,
	// chosen at key pictures from the target the way Chromium sets its encoder's rate.
	// SendCounts reports the media and retransmission bytes sent so far for that target.
	Ladder     *Ladder
	SendCounts func() (media, repair int64)

	MaxAllocatedBitrate func(bps int)
	PadToTarget         func() bool

	KeyframeRequested *atomic.Bool
}

var defaultTuning = tuning.Default()

func (c SVCConfig) tuning() *tuning.WebRTC {
	if c.Tuning != nil {
		return c.Tuning
	}
	return &defaultTuning
}

const (
	svcMTU                     = 1200
	DefaultSVCTargetBitrateBps = 3_500_000
	rtpHeaderBytes             = 12
	rtpExtensionBytes          = 8
	maxInitialSequenceNumber   = 0x7fff
)

// TemporalLayerID returns the temporal layer ID for a given frame index
// using standard dyadic temporal layering.
//
//	1 TL: all TID=0
//	2 TL: [0, 1] repeating
//	3 TL: [0, 2, 1, 2] repeating
func TemporalLayerID(frameIdx, numTemporalLayers int) uint8 {
	switch numTemporalLayers {
	case 1:
		return 0
	case 2:
		if frameIdx%2 == 0 {
			return 0
		}
		return 1
	default: // 3+
		switch frameIdx % 4 {
		case 0:
			return 0
		case 2:
			return 1
		default:
			return 2
		}
	}
}

// SVCLoopIntoTrack continuously reads frames from src, demuxes SVC
// superframes, and writes RTP packets with proper SVC layer indices
// into track. It runs forever; call from a goroutine.
//
// targetBitrate optionally returns the current bandwidth estimate in bps.
func SVCLoopIntoTrack(
	l *log.Logger,
	track *webrtc.TrackLocalStaticRTP,
	src FrameSource,
	cfg SVCConfig,
	targetBitrate func() int, // may be nil
) {
	SVCLoopIntoTrackUntil(context.Background(), l, track, src, cfg, targetBitrate)
}

func SVCLoopIntoTrackUntil(
	ctx context.Context,
	l *log.Logger,
	track *webrtc.TrackLocalStaticRTP,
	src FrameSource,
	cfg SVCConfig,
	targetBitrate func() int, // may be nil
) {
	defer src.Close()
	s := newSVCSender(l, track, src, cfg, targetBitrate)
	nextTime := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		now := time.Now()
		s.keyframes.poll(now)
		if !now.Before(nextTime) {
			dur, retry, ok := s.picture(now, nextTime)
			switch {
			case !ok:
				return
			case retry:
				if !sleepUntil(ctx, time.Now().Add(2*time.Second)) {
					return
				}
				nextTime = time.Now()
			default:
				nextTime = nextTime.Add(dur)
			}
			continue
		}
		wake, ok := s.send(now)
		if !ok {
			return
		}
		if wake.IsZero() {
			continue
		}
		wake = minTime(wake, nextTime)
		if boundary := s.keyframes.boundary(now); !boundary.IsZero() {
			wake = minTime(wake, boundary)
		}
		if !sleepUntil(ctx, wake) {
			return
		}
	}
}

type svcSender struct {
	l             *log.Logger
	track         *webrtc.TrackLocalStaticRTP
	src           FrameSource
	cfg           SVCConfig
	t             *tuning.WebRTC
	targetBitrate func() int
	payloader     *vp9.SVCPayloader
	keyframes     keyframeThrottle
	pc            *pacer
	pad           *padder
	queue         mediaQueue
	seqNo         uint16
	rtpTS         uint32
	frameIdx      int
	numActive     int
	ladder        *ladderSource
	over          overshoot
	inflated      inflation
	sends         sendWindow
	packetization rateWindow
	scaler        *qualityScaler
	dropper       frameDropper
	family        int
	collected     bool
}

func newSVCSender(l *log.Logger, track *webrtc.TrackLocalStaticRTP, src FrameSource, cfg SVCConfig, targetBitrate func() int) *svcSender {
	t := cfg.tuning()
	s := &svcSender{
		l:             l,
		track:         track,
		src:           src,
		cfg:           cfg,
		t:             t,
		targetBitrate: targetBitrate,
		payloader: &vp9.SVCPayloader{
			Config: vp9.SVCLayerConfig{
				NumSpatialLayers:        cfg.NumSpatialLayers,
				NumTemporalLayers:       cfg.NumTemporalLayers,
				Widths:                  cfg.Widths,
				Heights:                 cfg.Heights,
				ConfiguredSpatialLayers: cfg.NumSpatialLayers,
				Extensions:              cfg.Extensions,
			},
		},
		keyframes: keyframeThrottle{requested: cfg.KeyframeRequested, minInterval: t.Keyframes.MinInterval},
		pc:        newPacer(t.Pacing),
		pad:       &padder{upTo: cfg.PaddingBitrateBps, maxDebt: t.Pacing.MaxDebt},
		queue:     mediaQueue{transportOverhead: max(0, t.Encoder.PacketOverheadBytes-rtpHeaderBytes-rtpExtensionBytes)},
		seqNo:     uint16(1 + rand.IntN(maxInitialSequenceNumber)),
		rtpTS:     rand.Uint32(),
		over:      newOvershoot(t.Encoder),
		dropper:   frameDropper{p: t.Encoder.FrameDropper},
	}
	if cfg.Ladder != nil {
		s.ladder = cfg.Ladder.newSource()
		s.src = s.ladder
		s.family = cfg.Ladder.encodings[len(cfg.Ladder.encodings)-1].base
		// Chromium's quality scaler lowers the capture resolution when the encoder's quantizer
		// runs high; a ladder encoded at more than one resolution lets the sender follow it.
		if len(cfg.Ladder.families) > 1 && resolutionScalingEnabled(t.Encoder.DegradationPreference) {
			s.scaler = newQualityScaler(time.Now(), t.Encoder.QualityScaler)
		}
	}
	s.reportMaxAllocated()
	return s
}

func (s *svcSender) reportMaxAllocated() {
	if s.cfg.MaxAllocatedBitrate == nil {
		return
	}
	widths, heights := s.cfg.Widths, s.cfg.Heights
	if s.ladder != nil {
		widths, heights = s.cfg.Ladder.familySizes(s.family, s.cfg.NumSpatialLayers)
	}
	if bps := svcMaxBitrate(widths, heights); bps > 0 {
		s.cfg.MaxAllocatedBitrate(bps)
	}
}

func svcMaxBitrate(widths, heights []uint16) int {
	total := 0
	for i := range min(len(widths), len(heights)) {
		total += int((1.6*float64(widths[i])*float64(heights[i])+50_000)/1000) * 1000
	}
	return total
}

func (s *svcSender) target() int {
	if s.targetBitrate != nil {
		return s.targetBitrate()
	}
	return s.cfg.TargetBitrateBps
}

func (s *svcSender) padRate(target int) float64 {
	if s.targetBitrate == nil || s.cfg.Pad == nil {
		return 0
	}
	if s.cfg.PadToTarget != nil && s.cfg.PadToTarget() {
		return float64(max(0, target))
	}
	if !s.t.Padding.Enabled {
		return 0
	}
	return s.pad.rate(target)
}

func (s *svcSender) picture(now, at time.Time) (time.Duration, bool, bool) {
	if s.keyframes.take() {
		if skipper, ok := s.src.(interface{ SkipToKeyframe() bool }); ok {
			skipper.SkipToKeyframe()
		}
	}
	if !s.collected {
		s.requestPadding(0)
	}
	s.collected = false
	data, dur, err := s.src.NextFrame()
	if err != nil {
		s.l.Errorf("[ivf-svc] NextFrame: %v", err)
		return 0, true, true
	}
	subFrames, err := vp9.ParseSuperframe(data)
	if err != nil {
		s.l.Errorf("[ivf-svc] ParseSuperframe: %v", err)
		return 0, true, true
	}

	isKeyPicture := len(subFrames) > 0 && isRawKeyframe(subFrames[0].Data)
	if isKeyPicture {
		s.frameIdx = 0
	}
	tid := TemporalLayerID(s.frameIdx, s.cfg.NumTemporalLayers)

	target := s.target()
	if s.cfg.SendCounts != nil {
		media, repair := s.cfg.SendCounts()
		s.sends.add(now, media, repair)
	}
	encoder := encoderTarget(target, s.sends.retransmissionShare(), s.packetization.rate(now), s.t.Encoder)
	wanted := s.cfg.NumSpatialLayers
	if s.targetBitrate != nil {
		wanted = selectSpatialLayers(encoder, s.cfg, s.numActive)
		if s.ladder != nil {
			wanted = selectFromStarts(encoder, s.cfg.Ladder.startsFor(s.family), s.cfg, s.numActive)
		}
	}
	if s.numActive == 0 || wanted < s.numActive || isKeyPicture {
		s.numActive = wanted
	}
	var adjusted []float64
	if s.ladder != nil {
		adjusted = s.adjust(now, encoder)
		if isKeyPicture {
			// Chromium's encoder holds its output to the target less overhead and retransmissions,
			// divided by how far it overshot. The encoding that fits that budget stands in for it.
			budget := sumFloats(adjusted) / s.inflated.factor()
			if subFrames, err = vp9.ParseSuperframe(s.ladder.use(s.cfg.Ladder.encodingFor(s.numActive, int(budget), s.family))); err != nil {
				s.l.Errorf("[ivf-svc] ParseSuperframe: %v", err)
				return 0, false, false
			}
			if enc := s.cfg.Ladder.encodings[s.ladder.encoding]; len(enc.heights) > 0 {
				s.payloader.Config.Widths, s.payloader.Config.Heights = enc.widths, enc.heights
			}
			adjusted = s.adjust(now, encoder)
			s.l.Debugf("[ivf-svc] target %d encoder %d inflation %.2f budget %.0f: %d layers of %dp at %d bps",
				target, encoder, s.inflated.factor(), budget, s.numActive, s.family*4, s.cfg.Ladder.rate(s.ladder.encoding, s.numActive))
		}
	}
	s.payloader.Config.NumSpatialLayers = s.numActive
	maxSID := uint8(s.numActive - 1)

	var layers [][]byte
	encodedBytes := 0
	for _, sf := range subFrames {
		sid := uint8(sf.Index)
		if sid > maxSID {
			continue
		}

		isLastSL := sid >= maxSID || sf.Index == len(subFrames)-1
		encodedBytes += len(sf.Data)
		layers = append(layers, sf.Data)

		payloads := s.payloader.PayloadSVC(svcMTU, sf.Data, vp9.SVCFrameInfo{
			SID:        sid,
			TID:        tid,
			IsKeyframe: isKeyPicture,
		})

		packetized := 0
		for i, payload := range payloads {
			s.queue.push(&rtp.Packet{
				Header: rtp.Header{
					Version:        2,
					SequenceNumber: s.seqNo,
					Timestamp:      s.rtpTS,
					Marker:         i == len(payloads)-1 && isLastSL,
				},
				Payload: payload,
			}, at)
			packetized += len(payload)
			s.seqNo++
		}
		if packetized >= len(sf.Data) {
			s.packetization.add(now, packetized-len(sf.Data))
		}
	}

	if s.ladder != nil {
		for sid, data := range layers {
			s.over.add(now, sid, tid, len(data), dur)
		}
		if s.t.Encoder.KeyPictureInflation {
			s.inflated.add(now, encodedBytes, float64(s.cfg.Ladder.rate(s.ladder.encoding, s.numActive))*dur.Seconds()/8)
		}
	}
	if s.scaler != nil {
		// The encoder's view of this picture: what libvpx would have dropped at Chromium's
		// encoder target, else each layer frame's quantizer, all at one time.
		s.observe(now, adjusted, tid, layers, isKeyPicture, dur)
	}
	s.payloader.AdvancePicture(tid)

	s.rtpTS += durToRTPTicks(dur)
	s.frameIdx++
	return dur, false, true
}

func (s *svcSender) shares() []temporalShares {
	return s.cfg.Ladder.encodings[s.ladder.encoding].shares[max(1, min(3, s.cfg.NumTemporalLayers))-1]
}

func (s *svcSender) adjust(now time.Time, encoder int) []float64 {
	enc := s.cfg.Ladder.encodings[s.ladder.encoding]
	n := min(s.numActive, len(enc.rates))
	shares := s.shares()
	s.over.configure(shares[:min(n, len(shares))])
	total := float64(sumRates(enc.rates[:n]))
	allocation := make([]float64, n)
	minimum := make([]float64, n)
	for i := range allocation {
		if total > 0 {
			allocation[i] = float64(encoder) * float64(enc.rates[i]) / total
		}
		if len(enc.widths) > 0 && len(enc.heights) > 0 {
			minimum[i] = float64(spatialLayerMinBitrate(i, int(enc.widths[0])<<i, int(enc.heights[0])<<i))
		}
	}
	return s.over.adjust(now, allocation, minimum)
}

func (s *svcSender) observe(now time.Time, adjusted []float64, tid uint8, layers [][]byte, key bool, dur time.Duration) {
	bits := make([]int, len(layers))
	qindex := make([]int, len(layers))
	parsed := make([]bool, len(layers))
	for i, data := range layers {
		bits[i] = len(data) * 8
		if h, ok := vp9.ParseFrameHeader(data); ok {
			qindex[i], parsed[i] = h.BaseQIdx, true
		}
	}
	base := 0
	if len(qindex) > 0 {
		base = qindex[0]
	}
	if s.dropper.picture(adjusted, s.shares(), tid, bits, key, base, dur) {
		for range droppedLayerFrames(len(layers), s.cfg.NumSpatialLayers) {
			s.scaler.dropped()
		}
	} else {
		for i := range layers {
			if parsed[i] {
				s.scaler.report(now, qindex[i])
			}
		}
	}
	if next := s.cfg.Ladder.family(s.family, s.scaler.check(now)); next != s.family {
		// Chromium's encoder restarts at the new size with a key picture.
		s.family = next
		s.dropper.reset()
		s.over.reset()
		s.ladder.SkipToKeyframe()
		if s.cfg.PaddingBitrateBps > 0 {
			s.pad.upTo = padUpTo(s.t.Padding, s.cfg.Ladder.startsFor(next))
		}
		s.reportMaxAllocated()
	}
}

// Pad also reports the retransmissions since the last call, which Chromium's pacer
// charges as they leave; asking every picture keeps them from arriving as one charge.
func (s *svcSender) requestPadding(request int) {
	s.collected = true
	if s.cfg.Pad == nil {
		return
	}
	target := s.target()
	sent := s.cfg.Pad(request)
	sentAt := time.Now()
	mediaRate, padRate := s.pc.rate(target, s.queue.bytes, s.queue.averageAge(sentAt)), s.padRate(target)
	if sent > 0 {
		s.pc.onSent(sentAt, sent, mediaRate)
		s.pad.charge(sentAt, sent, padRate)
	} else if request > 0 {
		s.pad.charge(sentAt, request, padRate)
	}
}

func droppedLayerFrames(active, configured int) int {
	return max(1, min(active, configured-1))
}

func (s *svcSender) send(now time.Time) (time.Time, bool) {
	target := s.target()
	padRate := s.padRate(target)
	if pkt, ok := s.queue.peek(); ok {
		rate := s.pc.rate(target, s.queue.bytes, s.queue.averageAge(now))
		if at := s.pc.nextSendTime(now, rate); at.After(now) {
			return at, true
		}
		s.queue.pop()
		if err := s.track.WriteRTP(pkt); err != nil {
			s.l.Errorf("[ivf-svc] WriteRTP: %v", err)
			return time.Time{}, false
		}
		sentAt := time.Now()
		size := len(pkt.Payload) + s.t.Encoder.PacketOverheadBytes
		s.pc.onSent(sentAt, size, rate)
		s.pad.charge(sentAt, size, padRate)
		return time.Time{}, true
	}
	mediaRate := s.pc.rate(target, 0, 0)
	s.pc.drain(now, mediaRate)
	s.pad.charge(now, 0, padRate)
	request := 0
	if padRate > 0 && s.pc.debtBytes == 0 && s.pad.debt == 0 {
		request = int(padRate * s.t.Pacing.PaddingDuration.Seconds() / 8)
	}
	if request > 0 || !s.collected {
		s.requestPadding(request)
		if request > 0 {
			return time.Time{}, true
		}
	}
	if wait := max(s.pc.drainTime(mediaRate), s.pad.drainTime(padRate)); padRate > 0 && wait > 0 {
		return now.Add(wait), true
	}
	return now.Add(time.Hour), true
}

type keyframeThrottle struct {
	requested   *atomic.Bool
	minInterval time.Duration
	last        time.Time
	pending     bool
}

func (k *keyframeThrottle) poll(now time.Time) {
	if k.requested != nil && k.requested.Swap(false) && now.Sub(k.last) >= k.minInterval {
		k.last, k.pending = now, true
	}
}

func (k *keyframeThrottle) boundary(now time.Time) time.Time {
	if k.last.IsZero() {
		return time.Time{}
	}
	if at := k.last.Add(k.minInterval - time.Nanosecond); at.After(now) {
		return at
	}
	return time.Time{}
}

func (k *keyframeThrottle) take() bool {
	pending := k.pending
	k.pending = false
	return pending
}

type mediaQueue struct {
	items             []queuedPacket
	head              int
	bytes             int
	base              time.Time
	enqueued          float64
	transportOverhead int
}

type queuedPacket struct {
	packet *rtp.Packet
	at     time.Time
}

func (q *mediaQueue) push(p *rtp.Packet, at time.Time) {
	if q.head == len(q.items) {
		q.items, q.head, q.bytes, q.base, q.enqueued = q.items[:0], 0, 0, at, 0
	}
	q.items = append(q.items, queuedPacket{p, at})
	q.bytes += len(p.Payload) + q.transportOverhead
	q.enqueued += at.Sub(q.base).Seconds()
}

func (q *mediaQueue) peek() (*rtp.Packet, bool) {
	if q.head == len(q.items) {
		return nil, false
	}
	return q.items[q.head].packet, true
}

func (q *mediaQueue) pop() {
	item := q.items[q.head]
	q.items[q.head] = queuedPacket{}
	q.head++
	q.bytes -= len(item.packet.Payload) + q.transportOverhead
	q.enqueued -= item.at.Sub(q.base).Seconds()
}

func (q *mediaQueue) averageAge(now time.Time) time.Duration {
	n := len(q.items) - q.head
	if n == 0 {
		return 0
	}
	return now.Sub(q.base) - time.Duration(q.enqueued/float64(n)*float64(time.Second))
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func sumFloats(values []float64) float64 {
	total := 0.0
	for _, v := range values {
		total += v
	}
	return total
}

// padder holds Chromium's padding budget (pacing_controller.cc): padding up to
// min(pad-up-to, target) whenever media alone is below it, with the debt capped at
// 500 ms.
type padder struct {
	upTo    int
	debt    float64
	last    time.Time
	maxDebt time.Duration
}

func (p *padder) rate(target int) float64 {
	return float64(max(0, min(p.upTo, target)))
}

func (p *padder) charge(now time.Time, size int, rate float64) {
	if !p.last.IsZero() {
		p.debt = max(0, p.debt-now.Sub(p.last).Seconds()*rate/8)
	}
	p.last = now
	p.debt = min(p.debt+float64(size), p.maxDebt.Seconds()*rate/8)
}

func (p *padder) drainTime(rate float64) time.Duration {
	if rate <= 0 || p.debt <= 0 {
		return 0
	}
	return time.Duration(math.Ceil(p.debt * 8 / rate * float64(time.Second)))
}

// isRawKeyframe parses a VP9 frame header to determine if the frame is a keyframe.
func isRawKeyframe(data []byte) bool {
	var hdr vp9hdr.Header
	if err := hdr.Unmarshal(data); err != nil {
		return false
	}
	return !hdr.ShowExistingFrame && !hdr.NonKeyFrame
}

// durToRTPTicks converts a duration to 90kHz RTP clock ticks.
func durToRTPTicks(d time.Duration) uint32 {
	return uint32(d.Seconds() * 90000)
}

// sleepUntil sleeps until the given time.
func sleepUntil(ctx context.Context, until time.Time) bool {
	if wait := time.Until(until); wait > 0 {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
	return true
}

func SplitBitrate(numLayers int, total int, factor float64) []int {
	if numLayers <= 0 {
		return nil
	}
	denominator := 0.0
	for i := 0; i < numLayers; i++ {
		denominator += math.Pow(factor, float64(i))
	}
	rates := make([]int, numLayers)
	numerator := math.Pow(factor, float64(numLayers-1))
	sum := 0
	for i := 0; i < numLayers; i++ {
		rates[i] = int(numerator * float64(total) / denominator)
		sum += rates[i]
		numerator /= factor
	}
	rates[numLayers-1] += total - sum
	return rates
}

func LayerBitrates(cfg SVCConfig) []int {
	n := cfg.NumSpatialLayers
	if n <= 0 {
		return nil
	}
	if len(cfg.LayerBitratesBps) == n {
		out := make([]int, n)
		copy(out, cfg.LayerBitratesBps)
		return out
	}
	return SplitBitrate(n, cfg.TargetBitrateBps, cfg.tuning().Layers.SpatialRateScaling)
}

// LayerStartBitrates returns the lowest total rate that enables each number of spatial
// layers: the recording's cumulative layer rates, or the ladder's lowest operating points.
func LayerStartBitrates(cfg SVCConfig) []int {
	if cfg.Ladder != nil {
		return append([]int(nil), cfg.Ladder.starts...)
	}
	rates := LayerBitrates(cfg)
	starts := make([]int, len(rates))
	sum := 0
	for i, r := range rates {
		sum += r
		starts[i] = sum
	}
	return starts
}

// PadUpToBitrate is Chromium's SVC pad-up-to rate (video_send_stream_impl.cc
// CalculateMaxPadBitrateBps): the pad-up-to factor times the lowest total rate
// that enables every spatial layer.
func PadUpToBitrate(cfg SVCConfig) int {
	return padUpTo(cfg.tuning().Padding, LayerStartBitrates(cfg))
}

func padUpTo(p tuning.Padding, starts []int) int {
	if !p.Enabled || len(starts) < 2 {
		return 0
	}
	return int(max(p.PadUpToFactor, 1)*float64(starts[len(starts)-1]) + .5)
}

func findNumEnabledLayers(targetBps int, starts []int) int {
	n := 0
	for _, start := range starts {
		if n == 0 || start <= targetBps {
			n++
		} else {
			break
		}
	}
	return n
}

func selectSpatialLayers(targetBps int, cfg SVCConfig, lastActive int) int {
	return selectFromStarts(targetBps, LayerStartBitrates(cfg), cfg, lastActive)
}

// selectFromStarts chooses the spatial layer count for the target from the given start rates.
func selectFromStarts(targetBps int, starts []int, cfg SVCConfig, lastActive int) int {
	if len(starts) == 0 {
		return 1
	}
	if cfg.TargetBitrateBps <= 0 && len(cfg.LayerBitratesBps) == 0 {
		return len(starts)
	}
	if targetBps <= 0 {
		return 1
	}

	hysteresis := cfg.tuning().Layers.Hysteresis
	if hysteresis < 1 || cfg.Ladder != nil {
		// Chromium's SvcRateAllocator turns layers on at their start rate. A recording
		// alone needs a margin there; a ladder's encodings fit their budget as Chromium's
		// encoder would.
		hysteresis = 1
	}

	withHysteresis := findNumEnabledLayers(int(float64(targetBps)/hysteresis), starts)
	if withHysteresis >= lastActive {
		return withHysteresis
	}
	return min(lastActive, findNumEnabledLayers(targetBps, starts))
}

func selectLayers(bitrateBps int, cfg SVCConfig, lastActive int) (maxSID, maxTID uint8) {
	maxTID = uint8(max(cfg.NumTemporalLayers, 1) - 1)
	if cfg.NumSpatialLayers <= 1 {
		return 0, maxTID
	}
	return uint8(selectSpatialLayers(bitrateBps, cfg, lastActive) - 1), maxTID
}

type pacer struct {
	factor        float64
	burst         time.Duration
	maxBurstBytes int
	maxDebt       time.Duration
	maxQueueTime  time.Duration
	debtBytes     float64
	lastProcess   time.Time
}

func newPacer(t tuning.Pacing) *pacer {
	return &pacer{factor: t.Factor, burst: max(t.BurstInterval, 0), maxBurstBytes: t.MaxBurstBytes, maxDebt: t.MaxDebt, maxQueueTime: t.MaxQueueTime}
}

func (p *pacer) rate(targetBps int, queueBytes int, averageWait time.Duration) int {
	rate := int(p.factor * float64(targetBps))
	remaining := max(time.Millisecond, p.maxQueueTime-max(0, averageWait))
	rate = max(rate, int(float64(queueBytes*8)/remaining.Seconds()))
	if rate <= 0 {
		rate = 1
	}
	return rate
}

func (p *pacer) drain(now time.Time, rateBps int) {
	if !p.lastProcess.IsZero() {
		elapsed := now.Sub(p.lastProcess)
		if elapsed > 0 {
			p.debtBytes -= elapsed.Seconds() * float64(rateBps) / 8
			if p.debtBytes < 0 {
				p.debtBytes = 0
			}
		}
	}
	p.lastProcess = now
}

func (p *pacer) nextSendTime(now time.Time, rateBps int) time.Time {
	p.drain(now, rateBps)
	if p.debtBytes <= 0 {
		return now
	}
	drainTime := time.Duration(p.debtBytes * 8 / float64(rateBps) * float64(time.Second))
	burst := p.burst
	if maxBurst := time.Duration(float64(p.maxBurstBytes) * 8 / float64(rateBps) * float64(time.Second)); maxBurst < burst {
		burst = maxBurst
	}
	if drainTime < burst {
		return now
	}
	return now.Add(drainTime)
}

func (p *pacer) drainTime(rateBps int) time.Duration {
	if rateBps <= 0 || p.debtBytes <= 0 {
		return 0
	}
	return time.Duration(math.Ceil(p.debtBytes * 8 / float64(rateBps) * float64(time.Second)))
}

func resolutionScalingEnabled(preference string) bool {
	return preference != tuning.MaintainResolution && preference != tuning.MaintainFramerateAndResolution
}

func spatialLayerMinBitrate(sid, width, height int) int {
	const minimum = 30_000
	if sid == 0 {
		return minimum
	}
	return max(int((600*math.Sqrt(float64(width*height))-95_000)/1000)*1000, minimum)
}

func (p *pacer) onSent(now time.Time, sizeBytes int, rateBps int) {
	p.drain(now, rateBps)
	p.debtBytes += float64(sizeBytes)
	if maxDebt := p.maxDebt.Seconds() * float64(rateBps) / 8; p.debtBytes > maxDebt {
		p.debtBytes = maxDebt
	}
}
