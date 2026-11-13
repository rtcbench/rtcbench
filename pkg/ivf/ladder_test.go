package ivf

import (
	"bytes"
	"context"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/rtcbench/rtcbench/pkg/log"
	"github.com/rtcbench/rtcbench/pkg/vp9"

	"github.com/rtcbench/rtcbench/pkg/tuning"
)

// writeLadderIVF writes pictures at 30 fps with a key picture every keyEvery pictures.
// Each spatial layer has the given size; its bytes after the VP9 frame header are fill.
func writeLadderIVF(t *testing.T, path string, pictures, keyEvery int, fill byte, layerBytes ...int) {
	t.Helper()
	writeFamilyIVF(t, path, pictures, keyEvery, fill, 1, 1, layerBytes...)
}

func writeFamilyIVF(t *testing.T, path string, pictures, keyEvery int, fill byte, width, height int, layerBytes ...int) {
	t.Helper()
	w, h := width-1, height-1
	keyHead := []byte{0x82, 0x49, 0x83, 0x42, byte(w >> 12), byte(w >> 4), byte(w<<4 | h>>12), byte(h >> 4), byte(h << 4)}
	frames := make([][]byte, pictures)
	for i := range frames {
		subs := make([][]byte, len(layerBytes))
		for s, n := range layerBytes {
			head := []byte{0x87, 0, 0, 0, 0}
			if s == 0 && i%keyEvery == 0 {
				head = keyHead
			} else if s == 0 {
				head = []byte{0x86}
			}
			subs[s] = append(head, bytes.Repeat([]byte{fill}, n-len(head))...)
		}
		frames[i] = BuildSuperframe(subs)
	}
	writeTestIVF(t, path, frames)
}

// testLadder has a 3-layer recording (192k/720k/1920k) with encodings of 504k and 840k in
// two layers and 1656k in three.
func testLadder(t *testing.T, pictures, keyEvery int) (*Ladder, string) {
	t.Helper()
	dir := t.TempDir()
	recording := filepath.Join(dir, "recording.ivf")
	writeLadderIVF(t, recording, pictures, keyEvery, 'r', 800, 3000, 8000)
	ladder := filepath.Join(dir, "ladder")
	if err := os.Mkdir(ladder, 0o755); err != nil {
		t.Fatal(err)
	}
	writeLadderIVF(t, filepath.Join(ladder, "a.ivf"), pictures, keyEvery, 'a', 600, 1500)
	writeLadderIVF(t, filepath.Join(ladder, "b.ivf"), pictures, keyEvery, 'b', 1000, 2500)
	writeLadderIVF(t, filepath.Join(ladder, "c.ivf"), pictures, keyEvery, 'c', 900, 2000, 4000)
	l, err := LoadLadder(recording, ladder)
	if err != nil {
		t.Fatal(err)
	}
	return l, recording
}

func TestLadderOperatingPoints(t *testing.T) {
	l, _ := testLadder(t, 16, 8)
	if want := []int{192_000, 504_000, 1_656_000}; !slices.Equal(l.starts, want) {
		t.Fatalf("starts=%v want %v", l.starts, want)
	}
	const a, b, c, recording = 0, 1, 2, 3
	for _, tc := range []struct{ layers, budget, want int }{
		{1, 5_000_000, recording},
		{2, 400_000, a}, // nothing fits: the lowest
		{2, 600_000, a},
		{2, 900_000, b}, // the recording's two layers are 912k
		{2, 1_000_000, recording},
		{3, 1_000_000, c},
		{3, 2_000_000, c},
		{3, 3_000_000, recording},
	} {
		if got := l.encodingFor(tc.layers, tc.budget, l.families[0]); got != tc.want {
			t.Errorf("encodingFor(%d, %d)=%d want %d", tc.layers, tc.budget, got, tc.want)
		}
	}
	if got, want := PadUpToBitrate(SVCConfig{NumSpatialLayers: 3, Ladder: l}), 1_987_200; got != want {
		t.Fatalf("pad-up-to=%d want 1.2 x the lowest three-layer rate %d", got, want)
	}
}

func TestEmptyLadderIsAnError(t *testing.T) {
	if _, err := LoadLadder("unused.ivf", t.TempDir()); err == nil || !strings.Contains(err.Error(), "no encodings") {
		t.Fatalf("empty ladder: %v", err)
	}
}

func TestLadderKeepsSpatialIndices(t *testing.T) {
	path := filepath.Join(t.TempDir(), "layers.ivf")
	base := []byte{0x82, 0x49, 0x83, 0x42, 0, 0, 0, 0, 0}
	top := []byte{0x82, 0x49, 0x83, 0x42, 0, 0, 0x10, 0, 0x10}
	writeTestIVF(t, path, [][]byte{BuildSuperframe([][]byte{base, {0x86}, top})})
	var l Ladder
	if err := l.add(path); err != nil {
		t.Fatal(err)
	}
	if got := l.encodings[0].widths; !slices.Equal(got, []uint16{1, 0, 2}) {
		t.Fatalf("spatial widths shifted: %v", got)
	}
}

func TestOvershootUsesRecordingSharesForEachTemporalLayout(t *testing.T) {
	l, _ := testLadder(t, 64, 32)
	e := l.encodings[0]
	for n, layers := range e.shares {
		for sid, shares := range layers {
			var frames float64
			for _, f := range shares.frames {
				frames += f
			}
			if math.Abs(frames-1) > 1e-9 {
				t.Fatalf("T%d layer %d frame shares %+v", n+1, sid, shares)
			}
		}
		o := newOvershoot(tuning.Default().Encoder)
		o.configure(layers)
		allocation := []float64{float64(e.rates[0]), float64(e.rates[1])}
		var adjusted []float64
		for i := range 100 {
			now := time.Unix(0, 0).Add(time.Duration(i) * time.Second / 30)
			adjusted = o.adjust(now, allocation, nil)
			tid := TemporalLayerID(i, n+1)
			for sid, bytes := range []int{600, 1500} {
				o.add(now, sid, tid, int(float64(bytes)*adjusted[sid]/allocation[sid]), time.Second/30)
			}
		}
		for sid := range allocation {
			if f := allocation[sid] / adjusted[sid]; math.Abs(f-1) > 1e-3 {
				t.Fatalf("T%d layer %d of a constant-size recording overshoot=%v shares=%+v", n+1, sid, f, layers[sid])
			}
		}
	}
}

// Encodings of the video scaled to another size form a resolution family of their own, with
// its own start rates and operating points; the quality scaler moves between neighbours.
func TestLadderResolutionFamilies(t *testing.T) {
	dir := t.TempDir()
	recording := filepath.Join(dir, "recording.ivf")
	writeFamilyIVF(t, recording, 64, 32, 'r', 480, 270, 800, 3000, 8000)
	ladder := filepath.Join(dir, "ladder")
	if err := os.Mkdir(ladder, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFamilyIVF(t, filepath.Join(ladder, "a.ivf"), 64, 32, 'a', 480, 270, 600, 1500)
	writeFamilyIVF(t, filepath.Join(ladder, "s.ivf"), 64, 32, 's', 320, 180, 400, 1000)
	writeFamilyIVF(t, filepath.Join(ladder, "t.ivf"), 64, 32, 't', 320, 180, 500, 1200, 2400)
	l, err := LoadLadder(recording, ladder)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(l.families, []int{270, 180}) {
		t.Fatalf("families=%v", l.families)
	}
	if want := []int{192_000, 336_000, 984_000}; !slices.Equal(l.startsFor(180), want) {
		t.Fatalf("720p family starts=%v want %v", l.startsFor(180), want)
	}
	if want := []int{192_000, 504_000, 2_832_000}; !slices.Equal(l.starts, want) {
		t.Fatalf("recording family starts=%v want %v", l.starts, want)
	}
	// Encodings in rate order: s (336k), a (504k), t (984k), the recording.
	for _, tc := range []struct{ layers, budget, family, want int }{{2, 400_000, 180, 0}, {3, 2_000_000, 180, 2}, {2, 400_000, 270, 1}, {3, 2_000_000, 270, 3}} {
		if got := l.encodingFor(tc.layers, tc.budget, tc.family); got != tc.want {
			t.Errorf("encodingFor(%d, %d, %d)=%d want %d", tc.layers, tc.budget, tc.family, got, tc.want)
		}
	}
	if l.family(270, -1) != 180 || l.family(180, -1) != 180 || l.family(180, 1) != 270 || l.family(270, 1) != 270 {
		t.Fatalf("neighbouring families wrong: %v", l.families)
	}
	if e := l.encodings[0]; e.base != 180 || e.widths[0] != 320 || e.heights[0] != 180 {
		t.Fatalf("layer sizes not read from the key picture: %+v", e)
	}
}

func TestLadderNeedsTheRecordingsPictures(t *testing.T) {
	dir := t.TempDir()
	recording := filepath.Join(dir, "recording.ivf")
	writeLadderIVF(t, recording, 16, 8, 'r', 800, 3000, 8000)
	for name, write := range map[string]func(string){
		"key pictures differ": func(p string) { writeLadderIVF(t, p, 16, 4, 'a', 600, 1500) },
		"pictures, want":      func(p string) { writeLadderIVF(t, p, 12, 8, 'a', 600, 1500) },
	} {
		ladder := filepath.Join(t.TempDir(), "ladder")
		if err := os.Mkdir(ladder, 0o755); err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(ladder, "a.ivf"))
		if _, err := LoadLadder(recording, ladder); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("want %q error, got %v", name, err)
		}
	}
}

type ladderPacket struct {
	picture, sid int
	fill         byte
}

func runLadder(t *testing.T, ladder *Ladder, recording string, initial int, drop time.Duration, target int) []ladderPacket {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	frames, err := loadOneFile(recording)
	if err != nil {
		t.Fatal(err)
	}
	source := NewMemSource(&PreloadedCameras{Files: [][]Frame{frames}})
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP9, ClockRate: 90000}, "video", "ladder")
	if err != nil {
		t.Fatal(err)
	}
	binding := &probeTrackContext{packets: make(chan probeWirePacket, 100000)}
	if _, err := track.Bind(binding); err != nil {
		t.Fatal(err)
	}
	var rate atomic.Int64
	rate.Store(int64(initial))
	cfg := SVCConfig{NumSpatialLayers: 3, NumTemporalLayers: 3, TargetBitrateBps: 2_832_000, LayerBitratesBps: []int{192_000, 720_000, 1_920_000},
		Widths: []uint16{480, 960, 1920}, Heights: []uint16{270, 540, 1080}, Tuning: tuned(func(t *tuning.WebRTC) { t.Pacing.BurstInterval = 0 }), Ladder: ladder}
	go SVCLoopIntoTrackUntil(ctx, log.NewRegistry(nil, nil).NewLogger("ivf", ""), track, source, cfg, func() int { return int(rate.Load()) })
	time.Sleep(drop)
	rate.Store(int64(target))
	time.Sleep(time.Second)
	cancel()
	synctest.Wait()
	var packets []ladderPacket
	var first uint32
	for len(binding.packets) > 0 {
		p := <-binding.packets
		var desc vp9.PayloadDescriptor
		if err := vp9.ParseVP9PayloadDescriptor(p.payload, &desc); err != nil {
			t.Fatal(err)
		}
		if len(packets) == 0 {
			first = p.header.Timestamp
		}
		// Pictures are 1/30 s, 2999 ticks of the 90 kHz clock.
		packets = append(packets, ladderPacket{int((p.header.Timestamp - first) / 2999), int(desc.SID), p.payload[len(p.payload)-1]})
	}
	return packets
}

func TestLadderSendsTheLowerRateEncoding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, recording := testLadder(t, 16, 8)
		// 700 kbps: the recording alone has one layer under 912k / 1.2; the ladder's 504k
		// encoding fits the encoder budget (700k less overhead, over 1.2) in two.
		for _, p := range runLadder(t, l, recording, 700_000, 0, 700_000) {
			if p.sid > 1 || p.fill != 'a' {
				t.Fatalf("picture %d: SID=%d from %q", p.picture, p.sid, p.fill)
			}
		}
		withoutLadder := 0
		for _, p := range runLadder(t, nil, recording, 700_000, 0, 700_000) {
			withoutLadder = max(withoutLadder, p.sid+1)
		}
		if withoutLadder != 1 {
			t.Fatalf("the recording alone sent %d layers", withoutLadder)
		}
	})
}

func TestLadderChangesEncodingAtKeyPictures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, recording := testLadder(t, 16, 8)
		// The recording's three layers fit 5 Mbps. The target drops after picture 2: its top
		// layer stops at once, its encoding changes at the next key picture, picture 8.
		for _, p := range runLadder(t, l, recording, 5_000_000, 90*time.Millisecond, 700_000) {
			switch {
			case p.picture < 3 && p.fill != 'r':
				t.Fatalf("picture %d: %q before the drop", p.picture, p.fill)
			case p.picture >= 3 && p.sid > 1:
				t.Fatalf("picture %d: SID %d after the drop", p.picture, p.sid)
			case p.picture >= 3 && p.picture < 8 && p.fill != 'r':
				t.Fatalf("picture %d: changed encoding before the key picture", p.picture)
			case p.picture >= 8 && p.fill != 'a':
				t.Fatalf("picture %d: %q after the key picture", p.picture, p.fill)
			}
		}
	})
}

func TestLadderTurnsLayersOnAtTheirStartRate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, recording := testLadder(t, 16, 8)
		// The encoder target of 1.76 Mbps, less overhead, passes the ladder's 1656k three-layer
		// start but not 1.2x it, the margin a recording alone needs; its budget picks the lowest
		// three-layer encoding. At 1.7 Mbps the encoder target stays below the start.
		top := 0
		for _, p := range runLadder(t, l, recording, 1_700_000, 0, 1_700_000) {
			top = max(top, p.sid)
		}
		if top != 1 {
			t.Fatalf("top SID %d at 1.7 Mbps, want two layers", top)
		}
		top = 0
		for _, p := range runLadder(t, l, recording, 1_760_000, 0, 1_760_000) {
			if p.fill != 'c' {
				t.Fatalf("picture %d from %q", p.picture, p.fill)
			}
			top = max(top, p.sid)
		}
		if top != 2 {
			t.Fatalf("top SID %d, want the third layer", top)
		}
	})
}

func TestEncoderTargetIsChromiums(t *testing.T) {
	// 1 Mbps is 100 packets of 1258 bytes a second, each 58 bytes of overhead.
	if got, want := encoderTarget(1_000_000, 0, 0, tuning.Default().Encoder), 1_000_000-100*58*8; got != want {
		t.Fatalf("encoderTarget=%d want %d", got, want)
	}
	if got, want := encoderTarget(1_000_000, .1, 0, tuning.Default().Encoder), int(float64(1_000_000-100*58*8)*.9); got != want {
		t.Fatalf("with 10%% retransmissions: %d want %d", got, want)
	}
	if got, want := encoderTarget(1_000_000, .8, 0, tuning.Default().Encoder), (1_000_000-100*58*8)/2; got != want {
		t.Fatalf("retransmission share is capped at half: %d want %d", got, want)
	}
	if got, want := encoderTarget(1_000_000, .1, 8_000, tuning.Default().Encoder), int(float64(1_000_000-100*58*8)*.9)-8_000; got != want {
		t.Fatalf("with 8 kbps of packetization overhead: %d want %d", got, want)
	}
	if got, want := encoderTarget(1_000_000, 0, 900_000, tuning.Default().Encoder), (1_000_000-100*58*8)/2; got != want {
		t.Fatalf("packetization overhead is capped at half: %d want %d", got, want)
	}
}

func TestPacketizationRateFollowsRateStatistics(t *testing.T) {
	var w rateWindow
	start := time.Unix(0, 0)
	if w.rate(start) != 0 {
		t.Fatal("rate without samples")
	}
	w.add(start, 100)
	if w.rate(start.Add(500*time.Millisecond)) != 0 {
		t.Fatal("one sample in a window that has not filled has no rate")
	}
	w.add(start.Add(499*time.Millisecond), 100)
	if got := w.rate(start.Add(499 * time.Millisecond)); math.Abs(got-200*8/0.5) > 1e-9 {
		t.Fatalf("rate over the first 500 ms: %v", got)
	}
	if got := w.rate(start.Add(1200 * time.Millisecond)); math.Abs(got-100*8) > 1e-9 {
		t.Fatalf("after the first sample leaves the 1 s window: %v", got)
	}
	if got := w.rate(start.Add(1499 * time.Millisecond)); got != 0 {
		t.Fatalf("an empty window: %v", got)
	}
}

func TestSpatialLayerMinBitrateIsSvcConfigs(t *testing.T) {
	for _, tc := range []struct{ sid, w, h, want int }{
		{0, 480, 270, 30_000},
		{1, 960, 540, 337_000},
		{2, 1920, 1080, 769_000},
		{1, 640, 360, 193_000},
		{2, 1280, 720, 481_000},
		{1, 160, 90, 30_000},
	} {
		if got := spatialLayerMinBitrate(tc.sid, tc.w, tc.h); got != tc.want {
			t.Errorf("layer %d at %dx%d: %d want %d", tc.sid, tc.w, tc.h, got, tc.want)
		}
	}
}

func TestOvershootFollowsEncoderBitrateAdjuster(t *testing.T) {
	// The temporal layers take half, a quarter and a quarter of the rate and come in the order
	// 0, 2, 1, 2; at 25 fps each frame's ideal size is its layer's target over its frame rate.
	shares := temporalShares{rate: [3]float64{.5, .25, .25}, frames: [3]float64{.25, .25, .5}}
	start := time.Unix(0, 0)
	at := func(i int) time.Time { return start.Add(time.Duration(i) * 40 * time.Millisecond) }
	allocation := []float64{1_000_000, 2_000_000, 4_000_000}
	feed := func(o *overshoot, i, layers int, scale float64) {
		tid := TemporalLayerID(i, 3)
		for sid := range layers {
			ideal := o.spatial[sid].temporal[tid].target * .04 / shares.frames[tid] / 8
			o.add(at(i), sid, tid, int(ideal*scale), 40*time.Millisecond)
		}
	}
	fixed := func(o *overshoot, from, pictures int, scale func(int) float64) {
		o.configure([]temporalShares{shares})
		o.layout(1)
		for i := from; i < from+pictures; i++ {
			for tl := range 3 {
				o.spatial[0].temporal[tl].setTarget(at(i), allocation[0]*shares.rate[tl])
			}
			feed(o, i, 1, scale(i))
		}
	}
	run := func(o *overshoot, from, pictures, layers int, scale float64) []float64 {
		o.configure([]temporalShares{shares, shares, shares})
		for i := from; i < from+pictures; i++ {
			o.adjust(at(i), allocation[:layers], nil)
			feed(o, i, layers, scale)
		}
		return o.adjust(at(from+pictures), allocation[:layers], nil)
	}
	factors := func(adjusted []float64) []float64 {
		out := make([]float64, len(adjusted))
		for i := range adjusted {
			out[i] = allocation[i] / adjusted[i]
		}
		return out
	}
	same := func(int) float64 { return 1 }

	o := newOvershoot(tuning.Default().Encoder)
	fixed(&o, 0, 29, same)
	if f := o.factor(at(29), 0); f != 1.2 {
		t.Fatalf("factor %v before 30 layer frames of the layout", f)
	}
	fixed(&o, 29, 71, same)
	if f := o.factor(at(100), 0); math.Abs(f-1) > 1e-9 {
		t.Fatalf("frames on target: factor %v", f)
	}
	// A key picture five times its ideal size is charged to the next base-layer frame.
	fixed(&o, 100, 1, func(int) float64 { return 5 })
	fixed(&o, 101, 30, same)
	base := 0
	for _, s := range o.spatial[0].temporal[0].factors {
		if s.factor > 1.001 {
			base++
		}
	}
	if f, want := o.factor(at(131), 0), 1+.5*4/float64(len(o.spatial[0].temporal[0].factors)); base != 1 || math.Abs(f-want) > 1e-3 {
		t.Fatalf("after a key picture: factor %v want %v (%d overshooting)", f, want, base)
	}
	steady := newOvershoot(tuning.Default().Encoder)
	fixed(&steady, 0, 100, func(int) float64 { return 1.5 })
	if f := steady.factor(at(100), 0); math.Abs(f-1.5) > 1e-3 {
		t.Fatalf("output at 1.5x: factor %v", f)
	}
	high := newOvershoot(tuning.Default().Encoder)
	fixed(&high, 0, 100, func(int) float64 { return 3 })
	if f := high.factor(at(100), 0); f != 2 {
		t.Fatalf("output at 3x: factor %v want the 2x limit", f)
	}
	if f := allocation[0] / high.adjust(at(100), allocation[:1], []float64{800_000})[0]; math.Abs(f-1.25) > 1e-9 {
		t.Fatalf("the layer minimum limits the factor: %v", f)
	}
	if got := high.adjust(at(100), []float64{100_000}, []float64{200_000})[0]; got != 50_000 {
		t.Fatalf("a minimum above the allocation limits nothing: %v", got)
	}

	three := newOvershoot(tuning.Default().Encoder)
	if f := factors(run(&three, 0, 9, 3, 1)); math.Abs(f[0]-1.2) > 1e-9 {
		t.Fatalf("27 layer frames: %v", f)
	}
	if f := factors(run(&three, 9, 1, 3, 1)); math.Abs(f[0]-1) > 1e-9 || math.Abs(f[2]-1) > 1e-9 {
		t.Fatalf("after 30 layer frames: %v", f)
	}
	two := newOvershoot(tuning.Default().Encoder)
	run(&two, 0, 100, 2, 1.5)
	samples := len(two.spatial[0].temporal[0].factors)
	if f := factors(run(&two, 100, 1, 3, 1.5)); math.Abs(f[0]-1.2) > 1e-9 {
		t.Fatalf("a new layer restarts the layout count: %v", f)
	}
	if got := len(two.spatial[0].temporal[0].factors); got < samples {
		t.Fatalf("a new layer reset the base layer's detector: %d samples, had %d", got, samples)
	}
	f := factors(run(&two, 101, 30, 3, 1.5))
	if f[0] < 1.3 || f[1] < 1.3 {
		t.Fatalf("the lower layers lost their overshoot history: %v", f)
	}
	two.configure([]temporalShares{shares, shares, shares})
	if g := factors(two.adjust(at(131), allocation, nil)); math.Abs(g[0]-f[0]) > 1e-9 {
		t.Fatalf("new shares from another encoding changed the factor: %v, was %v", g, f)
	}
	two.reset()
	if g := factors(two.adjust(at(131), allocation, nil)); math.Abs(g[0]-1.2) > 1e-9 {
		t.Fatalf("a reconfigured encoder keeps its factor: %v", g)
	}
}

func TestInflationIsTheRecordingsExcess(t *testing.T) {
	var f inflation
	if f.factor() != 1 {
		t.Fatal("no pictures: want 1")
	}
	now := time.Unix(0, 0)
	for i := range 50 {
		f.add(now.Add(time.Duration(i)*40*time.Millisecond), 1300, 1000)
	}
	if got := f.factor(); math.Abs(got-1.3) > 1e-9 {
		t.Fatalf("factor %v want 1.3", got)
	}
	for i := range 100 {
		f.add(now.Add(2*time.Second+time.Duration(i)*40*time.Millisecond), 700, 1000)
	}
	if got := f.factor(); got != 1 {
		t.Fatalf("pictures under their rate: %v, want 1", got)
	}
}
