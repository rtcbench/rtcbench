package ivf

import (
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/pion/webrtc/v4/pkg/media/ivfreader"
	"github.com/rtcbench/rtcbench/pkg/vp9"
)

// ProbeSVCLayers reads the first frame of an IVF file and returns the number
// of spatial layers (sub-frames in the VP9 superframe). Returns 1 if the file
// does not contain superframes.
func ProbeSVCLayers(path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, fmt.Errorf("open: %w", err)
	}
	defer f.Close()

	reader, _, err := ivfreader.NewWith(f)
	if err != nil {
		return 0, fmt.Errorf("read header: %w", err)
	}

	frame, _, err := reader.ParseNextFrame()
	if err != nil || frame == nil {
		return 0, fmt.Errorf("read first frame: %w", err)
	}

	subs, err := vp9.ParseSuperframe(frame)
	if err != nil {
		return 1, nil
	}
	return len(subs), nil
}

type SVCProbe struct {
	NumSpatialLayers int
	LayerBitratesBps []int
	TotalBitrateBps  int
	Frames           int
	Duration         time.Duration
	Widths           []uint16
	Heights          []uint16
}

var (
	probeMu    sync.Mutex
	probeCache = map[string]*SVCProbe{}
)

func ProbeSVC(path string) (*SVCProbe, error) {
	probeMu.Lock()
	defer probeMu.Unlock()
	if p, ok := probeCache[path]; ok {
		return p, nil
	}

	p, err := probeSVCFile(path)
	if err != nil {
		return nil, err
	}

	probeCache[path] = p
	return p, nil
}

func probeSVCFile(path string) (*SVCProbe, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}
	defer f.Close()

	reader, header, err := ivfreader.NewWith(f)
	if err != nil {
		return nil, fmt.Errorf("read header: %w", err)
	}

	const defaultDur = 33 * time.Millisecond
	var (
		layerBytes      []int64
		frames          int
		firstTS         uint64
		lastTS          uint64
		widths          []uint16
		heights         []uint16
		dimensionsFound bool
	)
	for {
		frame, fh, err := reader.ParseNextFrame()
		if err != nil || (frame == nil && fh == nil) {
			break
		}
		subs, err := vp9.ParseSuperframe(frame)
		if err != nil {
			subs = []vp9.SubFrame{{Data: frame, Index: 0}}
		}
		if frames == 0 {
			firstTS = fh.Timestamp
		}
		if len(subs) > len(layerBytes) {
			layerBytes = append(layerBytes, make([]int64, len(subs)-len(layerBytes))...)
		}
		if !dimensionsFound && len(subs) > 0 && isRawKeyframe(subs[0].Data) {
			if _, _, known := vp9.FrameDimensions(subs[0].Data); known {
				widths = make([]uint16, len(subs))
				heights = make([]uint16, len(subs))
				for i, sf := range subs {
					widths[i], heights[i], _ = vp9.FrameDimensions(sf.Data)
				}
				dimensionsFound = true
			}
		}
		for _, s := range subs {
			if s.Index < len(layerBytes) {
				layerBytes[s.Index] += int64(len(s.Data))
			}
		}
		lastTS = fh.Timestamp
		frames++
	}
	if frames == 0 {
		return nil, fmt.Errorf("no frames in %s", path)
	}

	frameDur := defaultDur
	num, den := int64(header.TimebaseNumerator), int64(header.TimebaseDenominator)
	if frames > 1 && lastTS > firstTS && den != 0 {
		delta := int64(lastTS - firstTS)
		span := time.Duration(float64(time.Second) * float64(delta) * (float64(num) / float64(den)) * (float64(num) / float64(den)))
		if span > 0 {
			frameDur = span / time.Duration(frames-1)
		}
	}
	duration := frameDur * time.Duration(frames)

	probe := &SVCProbe{
		NumSpatialLayers: len(layerBytes),
		LayerBitratesBps: make([]int, len(layerBytes)),
		Frames:           frames,
		Duration:         duration,
		Widths:           make([]uint16, len(layerBytes)),
		Heights:          make([]uint16, len(layerBytes)),
	}
	copy(probe.Widths, widths)
	copy(probe.Heights, heights)
	for i, b := range layerBytes {
		probe.LayerBitratesBps[i] = int(float64(b*8) / duration.Seconds())
		probe.TotalBitrateBps += probe.LayerBitratesBps[i]
	}
	return probe, nil
}
