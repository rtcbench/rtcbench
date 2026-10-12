package ivf

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeSVCTestIVF(t *testing.T, path string, frames int, layerSizes []int) {
	t.Helper()
	var hdr [32]byte
	copy(hdr[0:4], "DKIF")
	binary.LittleEndian.PutUint16(hdr[6:8], 32)
	copy(hdr[8:12], "VP90")
	binary.LittleEndian.PutUint16(hdr[12:14], 1920)
	binary.LittleEndian.PutUint16(hdr[14:16], 1080)
	binary.LittleEndian.PutUint32(hdr[16:20], 30)
	binary.LittleEndian.PutUint32(hdr[20:24], 1)
	binary.LittleEndian.PutUint32(hdr[24:28], uint32(frames))

	out := hdr[:]
	for f := 0; f < frames; f++ {
		subs := make([][]byte, len(layerSizes))
		for i, n := range layerSizes {
			subs[i] = make([]byte, n)
			for j := range subs[i] {
				subs[i][j] = byte(i + 1)
			}
		}
		sf := BuildSuperframe(subs)
		var fh [12]byte
		binary.LittleEndian.PutUint32(fh[0:4], uint32(len(sf)))
		binary.LittleEndian.PutUint64(fh[4:12], uint64(f))
		out = append(out, fh[:]...)
		out = append(out, sf...)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestProbeSVC(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "svc.ivf")
	writeSVCTestIVF(t, path, 30, []int{1000, 3000, 10000})

	probe, err := ProbeSVC(path)
	if err != nil {
		t.Fatalf("ProbeSVC: %v", err)
	}
	if probe.NumSpatialLayers != 3 || probe.Frames != 30 {
		t.Fatalf("layers=%d frames=%d, want 3/30", probe.NumSpatialLayers, probe.Frames)
	}
	want := []int{240_000, 720_000, 2_400_000}
	for i, w := range want {
		got := probe.LayerBitratesBps[i]
		if got < w*99/100 || got > w*101/100 {
			t.Errorf("layer %d bitrate: got %d, want ~%d", i, got, w)
		}
	}
	if probe.TotalBitrateBps != probe.LayerBitratesBps[0]+probe.LayerBitratesBps[1]+probe.LayerBitratesBps[2] {
		t.Errorf("total %d != sum of layers", probe.TotalBitrateBps)
	}

	again, err := ProbeSVC(path)
	if err != nil || again != probe {
		t.Fatalf("expected cached probe, got %p/%v", again, err)
	}

	res := ResolveSVC([]string{path}, "auto", 0, 0, 999)
	if !res.Enabled {
		t.Fatalf("expected SVC to be enabled for a 3-layer file")
	}
	if res.Config.NumSpatialLayers != 3 || len(res.Config.LayerBitratesBps) != 3 {
		t.Fatalf("config: %+v", res.Config)
	}
	if res.Config.TargetBitrateBps != probe.TotalBitrateBps {
		t.Fatalf("TargetBitrateBps=%d, want measured total %d", res.Config.TargetBitrateBps, probe.TotalBitrateBps)
	}

	forced := ResolveSVC([]string{path}, "on", 2, 3, 1_000_000)
	if len(forced.Config.LayerBitratesBps) != 0 || forced.Config.TargetBitrateBps != 1_000_000 {
		t.Fatalf("mismatched layer count should use the fallback: %+v", forced.Config)
	}
}

func TestProbeSVC_SingleLayer(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "plain.ivf")
	writeTestIVF(t, path, [][]byte{{0x01, 0x02}, {0x03, 0x04}, {0x05, 0x06}})

	probe, err := ProbeSVC(path)
	if err != nil {
		t.Fatalf("ProbeSVC: %v", err)
	}
	if probe.NumSpatialLayers != 1 || probe.Frames != 3 {
		t.Fatalf("layers=%d frames=%d, want 1/3", probe.NumSpatialLayers, probe.Frames)
	}
	if res := ResolveSVC([]string{path}, "auto", 0, 0, 0); res.Enabled {
		t.Fatalf("expected SVC disabled for a single-layer file")
	}
}

func TestNewCamerasKeepsPathsInMemory(t *testing.T) {
	dir := t.TempDir()
	writeTestIVF(t, filepath.Join(dir, "a.ivf"), [][]byte{{0x01}})

	cams, err := NewCameras(dir, true)
	if err != nil {
		t.Fatalf("NewCameras: %v", err)
	}
	if len(cams.Paths()) != 1 {
		t.Fatalf("in-memory cameras lost their paths: %v", cams.Paths())
	}
}

func TestProbeSVC_Dimensions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dimensions.ivf")
	first := BuildSuperframe([][]byte{
		{0x82, 0x49, 0x83, 0x42, 0x20, 0x1d, 0xf0, 0x10, 0xd0},
		{0x87, 0x00, 0x00, 0x00, 0x07, 0x7e, 0x04, 0x36},
		{0x87, 0x00, 0x00, 0x00, 0x0e, 0xfe, 0x08, 0x6e},
	})
	later := BuildSuperframe([][]byte{
		{0x82, 0x49, 0x83, 0x42, 0x20, 0x27, 0xf0, 0x16, 0x70},
		{0x87, 0x00, 0x00, 0x00, 0x09, 0xfe, 0x05, 0x9e},
		{0x87, 0x00, 0x00, 0x00, 0x13, 0xfe, 0x0b, 0x3e},
	})
	writeTestIVF(t, path, [][]byte{BuildSuperframe([][]byte{{0x87}, {0x87}, {0x87}}), first, later})
	probe, err := ProbeSVC(path)
	if err != nil {
		t.Fatal(err)
	}
	wantWidths := []uint16{480, 960, 1920}
	wantHeights := []uint16{270, 540, 1080}
	cfg := ResolveSVC([]string{path}, "auto", 0, 0, 0).Config
	for i := range wantWidths {
		if probe.Widths[i] != wantWidths[i] || probe.Heights[i] != wantHeights[i] || cfg.Widths[i] != wantWidths[i] || cfg.Heights[i] != wantHeights[i] {
			t.Fatalf("layer %d: probe %dx%d config %dx%d", i, probe.Widths[i], probe.Heights[i], cfg.Widths[i], cfg.Heights[i])
		}
	}
	probe.Widths[1], probe.Heights[1] = 0, 0
	cfg = buildSVCConfig(3, 3, 0, probe)
	if cfg.Widths[1] != 1280 || cfg.Heights[1] != 720 {
		t.Fatalf("unknown dimension fallback: %dx%d", cfg.Widths[1], cfg.Heights[1])
	}
}

func TestProbeSVC_FractionalTimebase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fractional.ivf")
	writeSVCTestIVF(t, path, 900, []int{1000, 3000, 10000})
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint32(data[16:20], 30000)
	binary.LittleEndian.PutUint32(data[20:24], 1001)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	probe, err := ProbeSVC(path)
	if err != nil {
		t.Fatal(err)
	}
	wantDuration := 30030 * time.Millisecond
	if probe.Duration < wantDuration-time.Millisecond || probe.Duration > wantDuration+time.Millisecond {
		t.Fatalf("duration=%v, want %v", probe.Duration, wantDuration)
	}
	for i, size := range []int{1000, 3000, 10000} {
		want := int(float64(900*size*8) / wantDuration.Seconds())
		if probe.LayerBitratesBps[i] < want*99/100 || probe.LayerBitratesBps[i] > want*101/100 {
			t.Fatalf("layer %d bitrate=%d, want %d", i, probe.LayerBitratesBps[i], want)
		}
	}
}
