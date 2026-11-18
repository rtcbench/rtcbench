package ivf

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rtcbench/rtcbench/pkg/tuning"
	"github.com/rtcbench/rtcbench/pkg/vp9"
)

// Ladder holds one recording encoded at several rates with key pictures at the same
// positions. It stands in for an encoder that follows its target: each encoding is an
// operating point with the spatial layers it was encoded with, and the send loop moves
// between them at key pictures.
type Ladder struct {
	encodings []ladderEncoding // ascending rate; the last is the camera recording
	keys      []bool
	starts    []int // lowest operating-point rate for each spatial layer count, recording's family
	// families are the base layer heights of the resolutions the ladder was encoded at, largest
	// first: Chromium's quality scaler moves its capture between them.
	families     []int
	familyStarts map[int][]int
}

type ladderEncoding struct {
	frames          []Frame
	rates           []int    // measured rate of each spatial layer
	widths, heights []uint16 // spatial layer sizes from a key picture
	base            int      // base layer height, the resolution family
	shares          [3][]temporalShares
}

var (
	ladderMu    sync.Mutex
	ladderCache = map[[2]string]*Ladder{}
)

func UseLadder(cfg *SVCConfig, paths []string, dir string) error {
	if dir == "" {
		return nil
	}
	if len(paths) != 1 {
		return fmt.Errorf("an SVC ladder needs one camera recording, found %d", len(paths))
	}
	ladder, err := LoadLadder(paths[0], dir)
	if err != nil {
		return err
	}
	cfg.Ladder = ladder
	return nil
}

// LoadLadder reads every IVF file in dir as an encoding of recording at another rate.
// The encodings must have the recording's pictures and key pictures; the recording
// itself stays the top operating point.
func LoadLadder(recording, dir string) (*Ladder, error) {
	ladderMu.Lock()
	defer ladderMu.Unlock()
	key := [2]string{recording, dir}
	if l, ok := ladderCache[key]; ok {
		return l, nil
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("ivf: reading ladder directory %q: %w", dir, err)
	}
	paths := []string{}
	for _, ent := range ents {
		if ent.Type().IsRegular() && strings.EqualFold(filepath.Ext(ent.Name()), ".ivf") {
			paths = append(paths, filepath.Join(dir, ent.Name()))
		}
	}
	l := &Ladder{}
	if len(paths) == 0 {
		return nil, fmt.Errorf("ivf: no encodings in ladder directory %q", dir)
	}
	for _, path := range append(paths, recording) {
		if err := l.add(path); err != nil {
			return nil, err
		}
	}
	top := l.encodings[len(l.encodings)-1]
	if len(top.rates) < 2 {
		return nil, fmt.Errorf("ivf: ladder recording %q has %d spatial layers", recording, len(top.rates))
	}
	others := l.encodings[:len(l.encodings)-1]
	sort.SliceStable(others, func(i, j int) bool { return sumRates(others[i].rates) < sumRates(others[j].rates) })
	for _, e := range others {
		if len(e.rates) > len(top.rates) {
			return nil, fmt.Errorf("ivf: ladder encoding has %d spatial layers, the recording %d", len(e.rates), len(top.rates))
		}
	}
	// The recording also offers its lower layers, so a ladder without an encoding for some
	// layer count behaves as the recording alone does. Each resolution family has its own
	// start rates, as Chromium's allocator works from the encoder's current layer sizes.
	l.familyStarts = map[int][]int{}
	for _, e := range l.encodings {
		if _, ok := l.familyStarts[e.base]; ok {
			continue
		}
		l.families = append(l.families, e.base)
		starts := make([]int, len(top.rates))
		for n := range starts {
			starts[n] = sumRates(top.rates[:n+1])
		}
		l.familyStarts[e.base] = starts
	}
	sort.Sort(sort.Reverse(sort.IntSlice(l.families)))
	for _, e := range others {
		starts := l.familyStarts[e.base]
		starts[len(e.rates)-1] = min(starts[len(e.rates)-1], sumRates(e.rates))
	}
	l.starts = l.familyStarts[top.base]
	ladderCache[key] = l
	return l, nil
}

func (l *Ladder) add(path string) error {
	frames, err := loadOneFile(path)
	if err != nil {
		return fmt.Errorf("ivf: ladder %q: %w", path, err)
	}
	probe, err := ProbeSVC(path)
	if err != nil {
		return fmt.Errorf("ivf: ladder %q: %w", path, err)
	}
	keys := make([]bool, len(frames))
	e := ladderEncoding{frames: frames, rates: probe.LayerBitratesBps, widths: probe.Widths, heights: probe.Heights}
	for n := range e.shares {
		e.shares[n] = make([]temporalShares, probe.NumSpatialLayers)
	}
	picture := 0
	for i, f := range frames {
		subs, err := vp9.ParseSuperframe(f.Data)
		keys[i] = err == nil && len(subs) > 0 && isRawKeyframe(subs[0].Data)
		if keys[i] {
			picture = 0
		}
		for n := range e.shares {
			tid := TemporalLayerID(picture, n+1)
			for _, sub := range subs {
				if sub.Index < len(e.shares[n]) {
					e.shares[n][sub.Index].rate[tid] += float64(len(sub.Data))
					e.shares[n][sub.Index].frames[tid]++
				}
			}
		}
		picture++
	}
	for _, layers := range e.shares {
		for sid := range layers {
			s := &layers[sid]
			for _, values := range []*[3]float64{&s.rate, &s.frames} {
				total := values[0] + values[1] + values[2]
				if total > 0 {
					for tid := range values {
						values[tid] /= total
					}
				}
			}
		}
	}
	if l.keys == nil {
		l.keys = keys
	} else if len(keys) != len(l.keys) {
		return fmt.Errorf("ivf: ladder %q has %d pictures, want %d", path, len(keys), len(l.keys))
	} else {
		for i := range keys {
			if keys[i] != l.keys[i] {
				return fmt.Errorf("ivf: ladder %q key pictures differ from the others at picture %d", path, i)
			}
		}
	}
	if len(e.heights) > 0 {
		e.base = int(e.heights[0])
	}
	l.encodings = append(l.encodings, e)
	return nil
}

func sumRates(rates []int) int {
	total := 0
	for _, r := range rates {
		total += r
	}
	return total
}

func (l *Ladder) rate(encoding, layers int) int {
	return sumRates(l.encodings[encoding].rates[:min(layers, len(l.encodings[encoding].rates))])
}

// encodingFor returns the highest-rate encoding of the given layer count in the resolution
// family whose rate fits the budget, else the lowest. Layer counts without an encoding of
// their own use the recording's lower layers; a family without one uses the recording's.
func (l *Ladder) encodingFor(layers, budget, family int) int {
	top := len(l.encodings) - 1
	best, lowest := -1, -1
	for i, e := range l.encodings {
		if e.base != family || len(e.rates) != layers && (i != top || layers > len(e.rates)) {
			continue
		}
		r := l.rate(i, layers)
		if lowest < 0 || r < l.rate(lowest, layers) {
			lowest = i
		}
		if r <= budget && (best < 0 || r >= l.rate(best, layers)) {
			best = i
		}
	}
	if best >= 0 {
		return best
	}
	if lowest >= 0 {
		return lowest
	}
	if family != l.encodings[top].base {
		return l.encodingFor(layers, budget, l.encodings[top].base)
	}
	return top
}

func (l *Ladder) startsFor(family int) []int { return l.familyStarts[family] }

func (l *Ladder) familySizes(family, layers int) (widths, heights []uint16) {
	for _, e := range l.encodings {
		if e.base == family && len(e.widths) > len(widths) && len(e.widths) == len(e.heights) {
			widths, heights = e.widths, e.heights
		}
	}
	widths, heights = append([]uint16(nil), widths...), append([]uint16(nil), heights...)
	for len(widths) > 0 && len(widths) < layers {
		widths, heights = append(widths, widths[len(widths)-1]*2), append(heights, heights[len(heights)-1]*2)
	}
	return widths, heights
}

// family returns the resolution family next to the given one: the lower for dir -1, the
// higher for +1, or the same when there is none.
func (l *Ladder) family(base, dir int) int {
	for i, f := range l.families {
		if f == base && i-dir >= 0 && i-dir < len(l.families) {
			return l.families[i-dir]
		}
	}
	return base
}

type ladderSource struct {
	l             *Ladder
	next, current int
	encoding      int
}

func (l *Ladder) newSource() *ladderSource {
	return &ladderSource{l: l, encoding: len(l.encodings) - 1}
}

func (s *ladderSource) Close() error { return nil }

func (s *ladderSource) NextFrame() ([]byte, time.Duration, error) {
	s.current = s.next
	s.next = (s.next + 1) % len(s.l.keys)
	f := s.l.encodings[s.encoding].frames[s.current]
	return f.Data, f.Duration, nil
}

func (s *ladderSource) SkipToKeyframe() bool {
	for i := range len(s.l.keys) {
		if j := (s.next + i) % len(s.l.keys); s.l.keys[j] {
			s.next = j
			return true
		}
	}
	return false
}

// use switches to encoding at the current picture, which must be a key picture.
func (s *ladderSource) use(encoding int) []byte {
	s.encoding = encoding
	return s.l.encodings[encoding].frames[s.current].Data
}

// inflation is how far a recording's pictures exceeded its encodings' rates over the last
// 3 s: keyframe requests make it send extra key pictures, which libvpx's rate control
// would pay for with smaller pictures. Budgets are divided by it, at least 1 and at most 2.
type inflation struct {
	samples          []inflationSample
	actual, expected float64
}

type inflationSample struct {
	at               time.Time
	actual, expected float64
}

func (f *inflation) add(now time.Time, actualBytes int, expectedBytes float64) {
	f.samples = append(f.samples, inflationSample{now, float64(actualBytes), expectedBytes})
	f.actual += float64(actualBytes)
	f.expected += expectedBytes
	for len(f.samples) > 0 && now.Sub(f.samples[0].at) > 3*time.Second {
		f.actual -= f.samples[0].actual
		f.expected -= f.samples[0].expected
		f.samples = f.samples[1:]
	}
}

func (f *inflation) factor() float64 {
	if f.expected <= 0 {
		return 1
	}
	return min(max(f.actual/f.expected, 1), 2)
}

// overshoot is Chromium's EncoderBitrateAdjuster (encoder_bitrate_adjuster.cc) with an
// EncoderOvershootDetector (encoder_overshoot_detector.cc) per spatial and temporal layer: bits leak at
// the layer's share of the adjusted target, and a layer frame's excess over its ideal size that
// the backlog already held counts as overshoot. Each spatial layer's target is divided by its
// rate-weighted mean factor over 3 s, clamped to [1, 2] and to the layer's minimum, and by 1.2 for
// the first 30 layer frames after the layer layout changes. Chromium gives the adjuster no headroom
// (video_send_stream_impl.cc passes the encoder target as the link allocation). The
// layer shares are the recording's own, so pictures on target count only their bursts.
type overshoot struct {
	spatial      []spatialOvershoot
	layers       int
	sinceLayout  int
	window       time.Duration
	layoutFrames int
	layoutFactor float64
}

type spatialOvershoot struct {
	temporal [3]overshootDetector
	shares   temporalShares
}

func newOvershoot(t tuning.Encoder) overshoot {
	return overshoot{window: t.OvershootWindow, layoutFrames: t.LayoutChangeFrames, layoutFactor: t.LayoutChangeFactor}
}

func (o *overshoot) reset() {
	*o = overshoot{window: o.window, layoutFrames: o.layoutFrames, layoutFactor: o.layoutFactor}
}

type temporalShares struct {
	rate, frames [3]float64
}

func (s temporalShares) cumulative(tid int) (rate, frames float64) {
	for i := 0; i <= tid && i < len(s.rate); i++ {
		rate += s.rate[i]
		frames += s.frames[i]
	}
	return rate, frames
}

func (o *overshoot) grow(layers int) {
	for len(o.spatial) < layers {
		o.spatial = append(o.spatial, spatialOvershoot{})
	}
}

func (o *overshoot) configure(shares []temporalShares) {
	o.grow(len(shares))
	for sid, s := range shares {
		o.spatial[sid].shares = s
	}
}

func (o *overshoot) layout(layers int) {
	if layers == o.layers {
		return
	}
	o.grow(layers)
	for sid := min(layers, o.layers); sid < len(o.spatial); sid++ {
		o.spatial[sid].temporal = [3]overshootDetector{}
	}
	o.layers, o.sinceLayout = layers, 0
}

type overshootDetector struct {
	backlog, target float64 // bits, bps
	last            time.Time
	factors         []factorSample
	sum             float64
}

type factorSample struct {
	at     time.Time
	factor float64
}

func (d *overshootDetector) leak(now time.Time) {
	if !d.last.IsZero() && d.target > 0 {
		d.backlog = max(0, d.backlog-d.target*now.Sub(d.last).Seconds())
	}
	d.last = now
}

func (d *overshootDetector) cull(now time.Time, window time.Duration) {
	for len(d.factors) > 0 && now.Sub(d.factors[0].at) > window {
		d.sum = max(0, d.sum-d.factors[0].factor)
		d.factors = d.factors[1:]
	}
}

func (d *overshootDetector) setTarget(now time.Time, target float64) {
	if d.target > 0 {
		d.leak(now)
	} else if target > 0 {
		*d = overshootDetector{last: now}
	}
	d.target = target
}

func (o *overshoot) adjust(now time.Time, allocation, minimum []float64) []float64 {
	o.layout(len(allocation))
	adjusted := make([]float64, len(allocation))
	for sid, rate := range allocation {
		factor := o.factor(now, sid)
		floor := 0.0
		if sid < len(minimum) {
			floor = minimum[sid]
		}
		if floor > 0 && rate > 0 && floor < rate {
			factor = min(factor, rate/floor)
		}
		adjusted[sid] = min(rate/factor, rate)
		sp := &o.spatial[sid]
		for tl := range sp.temporal {
			sp.temporal[tl].setTarget(now, adjusted[sid]*sp.shares.rate[tl])
		}
	}
	return adjusted
}

func (o *overshoot) factor(now time.Time, sid int) float64 {
	if o.sinceLayout < o.layoutFrames {
		return min(max(o.layoutFactor, 1), 2)
	}
	sp := &o.spatial[sid]
	u := 0.0
	for tl := range sp.temporal {
		d := &sp.temporal[tl]
		d.cull(now, o.window)
		if sp.shares.rate[tl] == 0 {
			continue
		}
		if len(d.factors) == 0 {
			u = o.layoutFactor
			break
		}
		u += sp.shares.rate[tl] * d.sum / float64(len(d.factors))
	}
	return min(max(u, 1), 2)
}

func (o *overshoot) add(now time.Time, sid int, tid uint8, bytes int, picture time.Duration) {
	o.sinceLayout++
	if sid >= len(o.spatial) {
		return
	}
	sp := &o.spatial[sid]
	tl := min(int(tid), len(sp.temporal)-1)
	d := &sp.temporal[tl]
	d.leak(now)
	d.cull(now, o.window)
	if sp.shares.frames[tl] == 0 {
		return
	}
	ideal := d.target * picture.Seconds() / sp.shares.frames[tl]
	if ideal <= 0 {
		return
	}
	bits := float64(bytes) * 8
	excess := 0.0
	if bits+d.backlog > ideal {
		excess = min(d.backlog, bits+d.backlog-ideal)
	}
	factor := 1 + excess/ideal
	if len(d.factors) == 0 {
		factor = max(1, bits/ideal)
	}
	d.backlog += bits - excess
	d.factors = append(d.factors, factorSample{now, factor})
	d.sum += factor
}

// encoderTarget is Chromium's encoder target (rtp_video_sender.cc OnBitrateUpdated): the
// network target less per-packet overhead at the target's packet rate, then less the share
// of sent bytes that were retransmissions (FecControllerDefault, at most half), then less the
// packetization overhead of the last second (at most half).
func encoderTarget(target int, retransmissionShare, packetizationBps float64, t tuning.Encoder) int {
	overhead := float64(t.PacketOverheadBytes)
	packets := math.Ceil(float64(target) / 8 / (svcMTU + overhead))
	payload := float64(target) - packets*overhead*8
	encoder := max(0, payload*(1-min(retransmissionShare, t.MaxRetransmissionShare)))
	return int(encoder - min(max(packetizationBps, 0), encoder/2))
}

type rateSample struct {
	at    time.Time
	bytes float64
}

type rateWindow struct {
	samples []rateSample
	sum     float64
	first   time.Time
}

func (w *rateWindow) erase(now time.Time) {
	for len(w.samples) > 0 && now.Sub(w.samples[0].at) >= time.Second {
		w.sum -= w.samples[0].bytes
		w.samples = w.samples[1:]
	}
}

func (w *rateWindow) add(now time.Time, bytes int) {
	w.erase(now)
	if w.first.IsZero() {
		w.first = now
	}
	w.samples = append(w.samples, rateSample{now, float64(bytes)})
	w.sum += float64(bytes)
}

func (w *rateWindow) rate(now time.Time) float64 {
	w.erase(now)
	if w.first.IsZero() || len(w.samples) == 0 {
		return 0
	}
	active := min(now.Sub(w.first).Truncate(time.Millisecond)+time.Millisecond, time.Second)
	if active <= time.Millisecond || len(w.samples) <= 1 && active < time.Second {
		return 0
	}
	return w.sum * 8 / active.Seconds()
}

type sendSample struct {
	at            time.Time
	media, repair int64
}

type sendWindow struct{ samples []sendSample }

func (w *sendWindow) add(now time.Time, media, repair int64) {
	w.samples = append(w.samples, sendSample{now, media, repair})
	for len(w.samples) > 1 && now.Sub(w.samples[1].at) >= time.Second {
		w.samples = w.samples[1:]
	}
}

func (w *sendWindow) retransmissionShare() float64 {
	if len(w.samples) < 2 {
		return 0
	}
	first, last := w.samples[0], w.samples[len(w.samples)-1]
	media, repair := last.media-first.media, last.repair-first.repair
	if media+repair <= 0 {
		return 0
	}
	return float64(repair) / float64(media+repair)
}
