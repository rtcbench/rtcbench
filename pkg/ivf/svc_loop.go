package ivf

import (
	"context"
	"math"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
	vp9hdr "github.com/pion/rtp/codecs/vp9"
	"github.com/pion/webrtc/v4"
	"github.com/rtcbench/rtcbench/pkg/log"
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
	HysteresisFactor  float64
	PacingFactor      float64
	BurstInterval     time.Duration
	// PaddingBitrateBps pads up to min(it, target) through Pad; see PadUpToBitrate. Pad is
	// called every picture and returns the padding and retransmissions sent since its last call.
	PaddingBitrateBps int
	Pad               func(bytes int) int
	// Ladder replaces the frame source with encodings of the recording at other rates,
	// chosen at key pictures from the target the way Chromium sets its encoder's rate.
	// SendCounts reports the media and retransmission bytes sent so far for that target.
	Ladder     *Ladder
	SendCounts func() (media, repair int64)

	KeyframeRequested *atomic.Bool
}

const (
	svcMTU                     = 1200
	DefaultSVCTargetBitrateBps = 3_500_000
	DefaultLayerHysteresis     = 1.2
	DefaultPacingFactor        = 1.1
	DefaultBurstInterval       = 40 * time.Millisecond
	maxBurstBytes              = 63_000
	maxDebtDuration            = 500 * time.Millisecond
	spatialRateScalingFactor   = 0.55
	rtpHeaderBytes             = 12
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
	payloader := &vp9.SVCPayloader{
		Config: vp9.SVCLayerConfig{
			NumSpatialLayers:  cfg.NumSpatialLayers,
			NumTemporalLayers: cfg.NumTemporalLayers,
			Widths:            cfg.Widths,
			Heights:           cfg.Heights,
		},
	}

	var seqNo uint16
	var rtpTS uint32
	frameIdx := 0
	nextTime := time.Now()
	var lastKeyframeRequest time.Time

	numActive := 0
	pc := newPacer(cfg.PacingFactor, cfg.BurstInterval)
	pad := &padder{upTo: cfg.PaddingBitrateBps}
	var ladder *ladderSource
	var over overshoot
	var inflated inflation
	var sends sendWindow
	if cfg.Ladder != nil {
		ladder = cfg.Ladder.newSource()
		src = ladder
	}
	// Chromium's quality scaler lowers the capture resolution when the encoder's quantizer
	// runs high; a ladder encoded at more than one resolution lets the sender follow it.
	var scaler *qualityScaler
	var dropper frameDropper
	family := 0
	if ladder != nil {
		family = cfg.Ladder.encodings[len(cfg.Ladder.encodings)-1].base
		if len(cfg.Ladder.families) > 1 {
			scaler = newQualityScaler(time.Now())
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		if cfg.KeyframeRequested != nil && cfg.KeyframeRequested.Swap(false) {
			now := time.Now()
			if skipper, ok := src.(interface{ SkipToKeyframe() bool }); ok && now.Sub(lastKeyframeRequest) >= minKeyframeSendInterval {
				lastKeyframeRequest = now
				skipper.SkipToKeyframe()
			}
		}
		data, dur, err := src.NextFrame()
		if err != nil {
			l.Errorf("[ivf-svc] NextFrame: %v", err)
			timer := time.NewTimer(2 * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			nextTime = time.Now()
			continue
		}

		subFrames, err := vp9.ParseSuperframe(data)
		if err != nil {
			l.Errorf("[ivf-svc] ParseSuperframe: %v", err)
			time.Sleep(2 * time.Second)
			nextTime = time.Now()
			continue
		}

		isKeyPicture := len(subFrames) > 0 && isRawKeyframe(subFrames[0].Data)
		if isKeyPicture {
			frameIdx = 0
		}
		tid := TemporalLayerID(frameIdx, cfg.NumTemporalLayers)

		target := cfg.TargetBitrateBps
		if targetBitrate != nil {
			target = targetBitrate()
		}
		wanted := cfg.NumSpatialLayers
		if targetBitrate != nil {
			wanted = selectSpatialLayers(target, cfg, numActive)
			if ladder != nil {
				wanted = selectFromStarts(target, cfg.Ladder.startsFor(family), cfg, numActive)
			}
		}
		if numActive == 0 || wanted < numActive || isKeyPicture {
			numActive = wanted
		}
		if ladder != nil {
			enc := cfg.Ladder.encodings[ladder.encoding]
			over.configure(enc.shares[max(1, min(3, cfg.NumTemporalLayers))-1][min(numActive, len(enc.rates))-1])
		}
		if ladder != nil && isKeyPicture {
			// Chromium's encoder holds its output to the target less overhead and retransmissions,
			// divided by how far it overshot. The encoding that, at its inflated rate, fits that
			// budget stands in for it.
			budget := float64(encoderTarget(target, sends.retransmissionShare())) / over.factor(numActive) / inflated.factor()
			if subFrames, err = vp9.ParseSuperframe(ladder.use(cfg.Ladder.encodingFor(numActive, int(budget), family))); err != nil {
				l.Errorf("[ivf-svc] ParseSuperframe: %v", err)
				return
			}
			if enc := cfg.Ladder.encodings[ladder.encoding]; len(enc.heights) > 0 {
				payloader.Config.Widths, payloader.Config.Heights = enc.widths, enc.heights
				over.configure(enc.shares[max(1, min(3, cfg.NumTemporalLayers))-1][min(numActive, len(enc.rates))-1])
			}
			l.Debugf("[ivf-svc] target %d encoder %d overshoot %.2f inflation %.2f budget %.0f: %d layers of %dp at %d bps",
				target, encoderTarget(target, sends.retransmissionShare()), over.factor(numActive), inflated.factor(), budget, numActive, family*4, cfg.Ladder.rate(ladder.encoding, numActive))
		}
		baseLayers := numActive
		payloader.Config.NumSpatialLayers = numActive
		maxSID := uint8(numActive - 1)

		var allPkts []*rtp.Packet
		var sent [][]byte
		frameBytes := 0
		encodedBytes := 0
		for _, sf := range subFrames {
			sid := uint8(sf.Index)
			if sid > maxSID {
				continue
			}

			isLastSL := sid >= maxSID || sf.Index == len(subFrames)-1
			encodedBytes += len(sf.Data)
			sent = append(sent, sf.Data)

			payloads := payloader.PayloadSVC(svcMTU, sf.Data, vp9.SVCFrameInfo{
				SID:        sid,
				TID:        tid,
				IsKeyframe: isKeyPicture,
			})

			for i, payload := range payloads {
				pkt := &rtp.Packet{
					Header: rtp.Header{
						Version:        2,
						SequenceNumber: seqNo,
						Timestamp:      rtpTS,
						Marker:         i == len(payloads)-1 && isLastSL,
					},
					Payload: payload,
				}
				allPkts = append(allPkts, pkt)
				frameBytes += len(payload) + rtpHeaderBytes
				seqNo++
			}
		}

		for _, pkt := range allPkts {
			if targetBitrate != nil {
				target = targetBitrate()
			}
			rate := pacingRate(pc.factor, target, frameBytes, time.Since(nextTime))
			if wait := time.Until(pc.nextSendTime(time.Now(), rate)); wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
			if err := track.WriteRTP(pkt); err != nil {
				l.Errorf("[ivf-svc] WriteRTP: %v", err)
				return
			}
			pc.onSent(time.Now(), len(pkt.Payload)+rtpHeaderBytes, rate)
			pad.charge(time.Now(), len(pkt.Payload)+rtpHeaderBytes, pad.rate(target))
			frameBytes -= len(pkt.Payload) + rtpHeaderBytes
		}

		if targetBitrate != nil && cfg.Pad != nil {
			target = targetBitrate()
			padRate := pad.rate(target)
			pad.charge(time.Now(), 0, padRate)
			// Chromium pads to enable its top layer; once that layer is on, its encoder output
			// exceeds the pad-up-to rate and padding stops, which a recording cannot reproduce.
			// The padding due before the next picture leaves with this one, so each frame
			// interval goes out as one burst as from an encoder that fills its target.
			left := 0
			if pad.upTo > 0 && baseLayers < cfg.NumSpatialLayers {
				left = max(0, int(padRate*time.Until(nextTime.Add(dur)).Seconds()/8-pad.debt))
			}
			// Pad also reports the retransmissions since the last call, which Chromium's pacer
			// charges as they leave; asking every picture keeps them from arriving as one charge.
			if sent := cfg.Pad(left); sent > 0 {
				pc.onSent(time.Now(), sent, pacingRate(pc.factor, target, 0, 0))
				pad.charge(time.Now(), sent, padRate)
			}
		}

		if scaler != nil {
			// The encoder's view of this picture: what libvpx would have dropped at Chromium's
			// encoder target, else each layer frame's quantizer, all at one time.
			now := time.Now()
			if dropper.picture(float64(encoderTarget(target, sends.retransmissionShare()))/over.factor(numActive), encodedBytes*8, dur) {
				scaler.dropped()
			} else {
				for _, data := range sent {
					if h, ok := vp9.ParseFrameHeader(data); ok {
						scaler.report(now, h.BaseQIdx)
					}
				}
			}
			if next := cfg.Ladder.family(family, scaler.check(now)); next != family {
				// Chromium's encoder restarts at the new size with a key picture.
				family = next
				dropper.reset()
				ladder.SkipToKeyframe()
			}
		}

		if ladder != nil {
			adjusted := float64(encoderTarget(target, sends.retransmissionShare())) / over.factor(numActive)
			over.add(time.Now(), numActive, tid, encodedBytes, adjusted, dur)
			inflated.add(time.Now(), encodedBytes, float64(cfg.Ladder.rate(ladder.encoding, numActive))*dur.Seconds()/8)
			if cfg.SendCounts != nil {
				media, repair := cfg.SendCounts()
				sends.add(time.Now(), media, repair)
			}
		}
		payloader.AdvancePicture(tid)

		rtpTS += durToRTPTicks(dur)
		frameIdx++
		nextTime = nextTime.Add(dur)
		if !sleepUntil(ctx, nextTime) {
			return
		}
	}
}

// padder holds Chromium's padding budget (pacing_controller.cc): padding up to
// min(pad-up-to, target) whenever media alone is below it, with the debt capped at
// 500 ms.
type padder struct {
	upTo int
	debt float64
	last time.Time
}

func (p *padder) rate(target int) float64 {
	return float64(max(0, min(p.upTo, target)))
}

func (p *padder) charge(now time.Time, size int, rate float64) {
	if !p.last.IsZero() {
		p.debt = max(0, p.debt-now.Sub(p.last).Seconds()*rate/8)
	}
	p.last = now
	p.debt = min(p.debt+float64(size), maxDebtDuration.Seconds()*rate/8)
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
	return SplitBitrate(n, cfg.TargetBitrateBps, spatialRateScalingFactor)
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
// CalculateMaxPadBitrateBps): the layer hysteresis times the lowest total rate
// that enables every spatial layer.
func PadUpToBitrate(cfg SVCConfig) int {
	starts := LayerStartBitrates(cfg)
	if len(starts) < 2 {
		return 0
	}
	hysteresis := cfg.HysteresisFactor
	if hysteresis == 0 {
		hysteresis = DefaultLayerHysteresis
	}
	return int(max(hysteresis, 1)*float64(starts[len(starts)-1]) + .5)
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

	hysteresis := cfg.HysteresisFactor
	if hysteresis == 0 {
		hysteresis = DefaultLayerHysteresis
	}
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
	factor      float64
	burst       time.Duration
	debtBytes   float64
	lastProcess time.Time
}

func newPacer(factor float64, burst time.Duration) *pacer {
	if factor <= 0 {
		factor = DefaultPacingFactor
	}
	if burst == 0 {
		burst = DefaultBurstInterval
	}
	if burst < 0 {
		burst = 0
	}
	return &pacer{factor: factor, burst: burst}
}

func pacingRate(factor float64, targetBps int, frameBytes int, queuedFor time.Duration) int {
	if factor <= 0 {
		factor = DefaultPacingFactor
	}
	rate := int(factor * float64(targetBps))
	remaining := max(time.Millisecond, 2*time.Second-max(0, queuedFor))
	rate = max(rate, int(float64(frameBytes*8)/remaining.Seconds()))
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
	if maxBurst := time.Duration(float64(maxBurstBytes) * 8 / float64(rateBps) * float64(time.Second)); maxBurst < burst {
		burst = maxBurst
	}
	if drainTime <= burst {
		return now
	}
	return now.Add(drainTime)
}

func (p *pacer) onSent(now time.Time, sizeBytes int, rateBps int) {
	p.drain(now, rateBps)
	p.debtBytes += float64(sizeBytes)
	if maxDebt := maxDebtDuration.Seconds() * float64(rateBps) / 8; p.debtBytes > maxDebt {
		p.debtBytes = maxDebt
	}
}
