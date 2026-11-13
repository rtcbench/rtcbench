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
			bytes := 0
			for sid, sub := range subs {
				bytes += len(sub.Data)
				e.shares[n][sid].rate[tid] += float64(bytes)
				e.shares[n][sid].frames[tid]++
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
// EncoderOvershootDetector (encoder_overshoot_detector.cc) per temporal layer: bits leak at
// the layer's share of the adjusted target, and a picture's excess over its ideal size that
// the backlog already held counts as overshoot. The encoder target is divided by the
// rate-weighted mean factor over 3 s, clamped to [1, 2], and by 1.2 for the first 30
// pictures after the layer layout changes. Chromium gives the adjuster no headroom
// (video_send_stream_impl.cc passes the encoder target as the link allocation). The
// layer shares are the recording's own, so pictures on target count only their bursts.
type overshoot struct {
	layers, sinceLayout int
	temporal            [3]overshootDetector
	shares              temporalShares
	window              time.Duration
	layoutFrames        int
	layoutFactor        float64
}

func newOvershoot(t tuning.Encoder) overshoot {
	return overshoot{window: t.OvershootWindow, layoutFrames: t.LayoutChangeFrames, layoutFactor: t.LayoutChangeFactor}
}

type temporalShares struct {
	rate, frames [3]float64
}

func (o *overshoot) configure(shares temporalShares) {
	if o.shares != shares {
		*o = overshoot{shares: shares, window: o.window, layoutFrames: o.layoutFrames, layoutFactor: o.layoutFactor}
	}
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

func (o *overshoot) add(now time.Time, layers int, tid uint8, bytes int, adjusted float64, picture time.Duration) {
	if layers != o.layers {
		o.layers, o.sinceLayout, o.temporal = layers, 0, [3]overshootDetector{}
	}
	o.sinceLayout++
	for i := range o.temporal {
		d := &o.temporal[i]
		if !d.last.IsZero() {
			d.backlog = max(0, d.backlog-d.target*now.Sub(d.last).Seconds())
		}
		d.last, d.target = now, adjusted*o.shares.rate[i]
		for len(d.factors) > 0 && now.Sub(d.factors[0].at) > o.window {
			d.sum -= d.factors[0].factor
			d.factors = d.factors[1:]
		}
	}
	tl := min(int(tid), len(o.temporal)-1)
	d := &o.temporal[tl]
	if o.shares.frames[tl] == 0 {
		return
	}
	ideal := d.target * picture.Seconds() / o.shares.frames[tl]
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

func (o *overshoot) factor(layers int) float64 {
	if layers != o.layers || o.sinceLayout < o.layoutFrames {
		return o.layoutFactor
	}
	u := 0.0
	for i, d := range o.temporal {
		if o.shares.rate[i] == 0 {
			continue
		}
		if len(d.factors) == 0 {
			return o.layoutFactor
		}
		u += o.shares.rate[i] * d.sum / float64(len(d.factors))
	}
	return min(max(u, 1), 2)
}

// encoderTarget is Chromium's encoder target (rtp_video_sender.cc OnBitrateUpdated): the
// network target less per-packet overhead at the target's packet rate, then less the share
// of sent bytes that were retransmissions (FecControllerDefault, at most half).
func encoderTarget(target int, retransmissionShare float64, t tuning.Encoder) int {
	overhead := float64(t.PacketOverheadBytes)
	packets := math.Ceil(float64(target) / 8 / (svcMTU + overhead))
	payload := float64(target) - packets*overhead*8
	return max(0, int(payload*(1-min(retransmissionShare, t.MaxRetransmissionShare))))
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
