package ivf

import (
	"bytes"
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/rtcbench/rtcbench/pkg/log"

	"github.com/rtcbench/rtcbench/pkg/tuning"
)

func TestSkipToKeyframe(t *testing.T) {
	key := []byte{0x82, 0x49, 0x83, 0x42, 0, 0, 0, 0, 0}
	picture := BuildSuperframe([][]byte{key, {0x86}})
	for _, inMemory := range []bool{false, true} {
		dir := t.TempDir()
		paths := []string{filepath.Join(dir, "a.ivf"), filepath.Join(dir, "b.ivf")}
		writeTestIVF(t, paths[0], [][]byte{{0x88}, picture, {0x86}})
		writeTestIVF(t, paths[1], [][]byte{{0x86}, {0x86}})
		var src FrameSource = NewDiskSource(paths)
		if inMemory {
			cams, err := LoadCameras(dir)
			if err != nil {
				t.Fatal(err)
			}
			src = NewMemSource(cams)
		}
		skipper := src.(interface{ SkipToKeyframe() bool })
		for i := 0; i < 3; i++ {
			if !skipper.SkipToKeyframe() {
				t.Fatalf("inMemory=%v cycle=%d: no keyframe", inMemory, i)
			}
			data, _, err := src.NextFrame()
			if err != nil || !bytes.Equal(data, picture) {
				t.Fatalf("inMemory=%v cycle=%d: got %x err=%v", inMemory, i, data, err)
			}
		}
		if disk, ok := src.(*diskSource); ok && disk.file != nil {
			disk.file.Close()
		}
	}
}

func TestSkipToKeyframeNoKeyframe(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.ivf")
	writeTestIVF(t, path, [][]byte{{0x86}, {0x88}})
	cams, err := LoadCameras(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range []FrameSource{NewDiskSource([]string{path}), NewMemSource(cams)} {
		if src.(interface{ SkipToKeyframe() bool }).SkipToKeyframe() {
			t.Fatalf("%T: found keyframe in inter-only file", src)
		}
		if disk, ok := src.(*diskSource); ok && disk.file != nil {
			disk.file.Close()
		}
	}
}

type keyframeLoopSource struct {
	seeks []time.Time
}

func (s *keyframeLoopSource) NextFrame() ([]byte, time.Duration, error) {
	return []byte{0x86}, time.Millisecond, nil
}

func (s *keyframeLoopSource) SkipToKeyframe() bool {
	s.seeks = append(s.seeks, time.Now())
	return true
}

func TestSendLoopsThrottleKeyframeRequests(t *testing.T) {
	for _, svc := range []bool{false, true} {
		name := "sample"
		if svc {
			name = "svc"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				src := &keyframeLoopSource{}
				var requested atomic.Bool
				requested.Store(true)
				l := log.NewRegistry(nil, nil).NewLogger("ivf", "")
				codec := webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP9, ClockRate: 90000}
				start := time.Now()
				if svc {
					track, err := webrtc.NewTrackLocalStaticRTP(codec, "video", "test")
					if err != nil {
						t.Fatal(err)
					}
					cfg := SVCConfig{NumSpatialLayers: 1, NumTemporalLayers: 1, TargetBitrateBps: 1_000_000, KeyframeRequested: &requested}
					go SVCLoopIntoTrackUntil(ctx, l, track, src, cfg, nil)
				} else {
					track, err := webrtc.NewTrackLocalStaticSample(codec, "video", "test")
					if err != nil {
						t.Fatal(err)
					}
					go LoopIntoTrackUntil(ctx, l, track, src, &requested, tuning.Default().Keyframes.MinInterval)
				}
				synctest.Wait()
				if len(src.seeks) != 1 || !src.seeks[0].Equal(start) {
					t.Fatalf("first request was not served immediately: %v", src.seeks)
				}

				time.Sleep(500 * time.Microsecond)
				for _, delay := range []time.Duration{50, 50, 50, 50, 50, 49} {
					requested.Store(true)
					time.Sleep(delay * time.Millisecond)
					synctest.Wait()
					if len(src.seeks) != 1 || requested.Load() {
						t.Fatalf("at %v: burst request was not consumed and ignored; seeks=%v pending=%v", time.Since(start), src.seeks, requested.Load())
					}
				}

				requested.Store(true)
				time.Sleep(time.Millisecond)
				synctest.Wait()
				if len(src.seeks) != 1 || requested.Load() {
					t.Fatalf("request 299.5 ms after the served one was not dropped: %v", src.seeks)
				}

				requested.Store(true)
				time.Sleep(time.Millisecond)
				synctest.Wait()
				if len(src.seeks) != 2 || src.seeks[1].Sub(src.seeks[0]) != 301*time.Millisecond {
					t.Fatalf("request at 300.5 ms was not served at the next picture: %v", src.seeks)
				}

				requested.Store(true)
				time.Sleep(301 * time.Millisecond)
				synctest.Wait()
				if len(src.seeks) != 2 || requested.Load() {
					t.Fatalf("throttled request was deferred: seeks=%v pending=%v", src.seeks, requested.Load())
				}
			})
		})
	}
}

func (s *keyframeLoopSource) Close() error { return nil }
