package ivf

import "github.com/rtcbench/rtcbench/pkg/vp9"

// SVCResult holds the resolved SVC mode and config for a sender.
type SVCResult struct {
	Enabled bool
	Config  SVCConfig
}

// ResolveSVC determines whether to use SVC mode and builds the SVCConfig.
//
//   - mode "auto": probe the first IVF file. SVC content -> enabled, else disabled.
//   - mode "on": force SVC. overrideSL/overrideTL override auto-detection (0 = auto).
//   - mode "off": force simple (non-SVC) path.
func ResolveSVC(cameraPaths []string, mode string, overrideSL, overrideTL, targetBitrateBps int) SVCResult {
	var probe *SVCProbe
	if len(cameraPaths) > 0 {
		probe, _ = ProbeSVC(cameraPaths[0])
	}
	probedLayers := 1
	if probe != nil {
		probedLayers = probe.NumSpatialLayers
	}

	switch mode {
	case "off":
		return SVCResult{}
	case "on":
		sl := overrideSL
		tl := overrideTL
		if sl <= 0 || tl <= 0 {
			// Auto-detect what we can from the IVF file.
			if probedLayers > 1 {
				if sl <= 0 {
					sl = probedLayers
				}
				if tl <= 0 {
					tl = 3
				}
			}
			if sl <= 0 {
				sl = 3
			}
			if tl <= 0 {
				tl = 3
			}
		}
		return SVCResult{Enabled: true, Config: buildSVCConfig(sl, tl, targetBitrateBps, probe)}
	default: // "auto"
		if probedLayers <= 1 {
			return SVCResult{}
		}
		return SVCResult{Enabled: true, Config: buildSVCConfig(probedLayers, 3, targetBitrateBps, probe)}
	}
}

func buildSVCConfig(numSL, numTL, targetBitrateBps int, probe *SVCProbe) SVCConfig {
	cfg := SVCConfig{
		NumSpatialLayers:  numSL,
		NumTemporalLayers: numTL,
		Widths:            make([]uint16, numSL),
		Heights:           make([]uint16, numSL),
		TargetBitrateBps:  targetBitrateBps,
		Extensions:        vp9.HeaderExtensions{TransportSequenceNumber: 2},
	}
	resolutions := [][2]uint16{{640, 360}, {1280, 720}, {1920, 1080}}
	for i := range numSL {
		ri := min(max(i+(3-numSL), 0), len(resolutions)-1)
		cfg.Widths[i] = resolutions[ri][0]
		cfg.Heights[i] = resolutions[ri][1]
		if probe != nil && i < len(probe.Widths) && i < len(probe.Heights) && probe.Widths[i] > 0 && probe.Heights[i] > 0 {
			cfg.Widths[i] = probe.Widths[i]
			cfg.Heights[i] = probe.Heights[i]
		}
	}
	if probe != nil && probe.NumSpatialLayers == numSL && probe.TotalBitrateBps > 0 {
		cfg.LayerBitratesBps = append([]int(nil), probe.LayerBitratesBps...)
		cfg.TargetBitrateBps = probe.TotalBitrateBps
	}
	if cfg.TargetBitrateBps <= 0 {
		cfg.TargetBitrateBps = DefaultSVCTargetBitrateBps
	}
	return cfg
}

// ProbeAndBuildSVCConfig is a convenience wrapper for ResolveSVC with mode="auto".
// Deprecated: use ResolveSVC for full control.
func ProbeAndBuildSVCConfig(paths []string, targetBitrateBps int) SVCConfig {
	r := ResolveSVC(paths, "auto", 0, 0, targetBitrateBps)
	if !r.Enabled {
		return buildSVCConfig(1, 1, targetBitrateBps, nil)
	}
	return r.Config
}
