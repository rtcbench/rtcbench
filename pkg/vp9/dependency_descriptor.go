package vp9

import (
	"errors"
	"math/bits"
	"slices"
)

const DependencyDescriptorURI = "https://aomediacodec.github.io/av1-rtp-spec/#dependency-descriptor-rtp-header-extension"

// DecodeTargetIndication is how a frame matters to a decode target
// (api/transport/rtp/dependency_descriptor.h).
type DecodeTargetIndication uint8

const (
	DTINotPresent  DecodeTargetIndication = 0
	DTIDiscardable DecodeTargetIndication = 1
	DTISwitch      DecodeTargetIndication = 2
	DTIRequired    DecodeTargetIndication = 3
)

type FrameDependencyTemplate struct {
	SpatialID, TemporalID int
	DTIs                  []DecodeTargetIndication
	FrameDiffs            []int
	ChainDiffs            []int
}

type FrameDependencyStructure struct {
	StructureID                  int
	NumDecodeTargets             int
	NumChains                    int
	DecodeTargetProtectedByChain []int
	Resolutions                  [][2]int // width, height per spatial layer
	Templates                    []FrameDependencyTemplate
}

type DependencyDescriptor struct {
	FirstPacketInFrame, LastPacketInFrame bool
	FrameNumber                           uint16
	Frame                                 FrameDependencyTemplate
	ActiveDecodeTargets                   *uint32
	AttachedStructure                     *FrameDependencyStructure
}

func dtis(s string) []DecodeTargetIndication {
	out := make([]DecodeTargetIndication, len(s))
	for i, c := range s {
		out[i] = map[rune]DecodeTargetIndication{'-': DTINotPresent, 'D': DTIDiscardable, 'S': DTISwitch, 'R': DTIRequired}[c]
	}
	return out
}

// L3T3Structure is Chromium's ScalabilityStructureL3T3::DependencyStructure
// (scalability_structure_full_svc.cc) with the spatial layers' resolutions.
func L3T3Structure(widths, heights []uint16) *FrameDependencyStructure {
	var resolutions [][2]int
	if len(widths) == 3 && len(heights) == 3 {
		for i := range 3 {
			resolutions = append(resolutions, [2]int{int(widths[i]), int(heights[i])})
		}
	}
	return l3t3Structure(resolutions)
}

func l3t3Structure(resolutions [][2]int) *FrameDependencyStructure {
	t := func(sid, tid int, d string, chains []int, fdiffs ...int) FrameDependencyTemplate {
		return FrameDependencyTemplate{SpatialID: sid, TemporalID: tid, DTIs: dtis(d), FrameDiffs: fdiffs, ChainDiffs: chains}
	}
	s := &FrameDependencyStructure{
		NumDecodeTargets:             9,
		NumChains:                    3,
		DecodeTargetProtectedByChain: []int{0, 0, 0, 1, 1, 1, 2, 2, 2},
		Templates: []FrameDependencyTemplate{
			0x0: t(0, 0, "SSSRRRRRR", []int{12, 11, 10}, 12),
			0x1: t(0, 0, "SSSSSSSSS", []int{0, 0, 0}),
			0x2: t(0, 1, "-DS-RR-RR", []int{6, 5, 4}, 6),
			0x3: t(0, 2, "--D--R--R", []int{3, 2, 1}, 3),
			0x4: t(0, 2, "--D--R--R", []int{9, 8, 7}, 3),
			0x5: t(1, 0, "---SSSRRR", []int{1, 1, 1}, 12, 1),
			0x6: t(1, 0, "---SSSSSS", []int{1, 1, 1}, 1),
			0x7: t(1, 1, "----DS-RR", []int{7, 6, 5}, 6, 1),
			0x8: t(1, 2, "-----D--R", []int{4, 3, 2}, 3, 1),
			0x9: t(1, 2, "-----D--R", []int{10, 9, 8}, 3, 1),
			0xA: t(2, 0, "------SSS", []int{2, 1, 1}, 12, 1),
			0xB: t(2, 0, "------SSS", []int{2, 1, 1}, 1),
			0xC: t(2, 1, "-------DS", []int{8, 7, 6}, 6, 1),
			0xD: t(2, 2, "--------D", []int{5, 4, 3}, 3, 1),
			0xE: t(2, 2, "--------D", []int{11, 10, 9}, 3, 1),
		},
	}
	s.Resolutions = slices.Clone(resolutions)
	return s
}

func (s *FrameDependencyStructure) equal(o *FrameDependencyStructure) bool {
	if s.NumDecodeTargets != o.NumDecodeTargets || s.NumChains != o.NumChains || !slices.Equal(s.DecodeTargetProtectedByChain, o.DecodeTargetProtectedByChain) || !slices.Equal(s.Resolutions, o.Resolutions) || len(s.Templates) != len(o.Templates) {
		return false
	}
	for i, t := range s.Templates {
		u := o.Templates[i]
		if t.SpatialID != u.SpatialID || t.TemporalID != u.TemporalID || !slices.Equal(t.DTIs, u.DTIs) || !slices.Equal(t.FrameDiffs, u.FrameDiffs) || !slices.Equal(t.ChainDiffs, u.ChainDiffs) {
			return false
		}
	}
	return true
}

var errDescriptor = errors.New("vp9: invalid dependency descriptor")

type templateMatch struct {
	index                                      int
	customDTIs, customFrameDiffs, customChains bool
	extraBits                                  int
}

type bitWriter struct {
	buf []byte
	pos int // bits written
}

func (w *bitWriter) write(v uint64, n int) {
	for i := n - 1; i >= 0; i-- {
		if w.pos/8 >= len(w.buf) {
			w.buf = append(w.buf, 0)
		}
		if v>>uint(i)&1 == 1 {
			w.buf[w.pos/8] |= 0x80 >> uint(w.pos%8)
		}
		w.pos++
	}
}

func nonSymmetricBits(v, n uint32) int {
	if n == 1 {
		return 0
	}
	w := bits.Len32(n)
	if v < uint32(1)<<w-n {
		return w - 1
	}
	return w
}

func (w *bitWriter) writeNonSymmetric(v, n uint32) {
	if n == 1 {
		return
	}
	width := bits.Len32(n)
	if m := uint32(1)<<width - n; v < m {
		w.write(uint64(v), width-1)
	} else {
		w.write(uint64(v+m), width)
	}
}

// MarshalDependencyDescriptor writes d as Chromium's RtpDependencyDescriptorWriter does
// (rtp_dependency_descriptor_writer.cc): the template that needs the fewest custom fields,
// chain differences of inactive chains ignored.
func MarshalDependencyDescriptor(s *FrameDependencyStructure, activeChains uint32, d *DependencyDescriptor) ([]byte, error) {
	if len(d.Frame.ChainDiffs) != s.NumChains || len(d.Frame.DTIs) != s.NumDecodeTargets {
		return nil, errDescriptor
	}
	best := templateMatch{index: -1}
	for i := range s.Templates {
		t := &s.Templates[i]
		if t.SpatialID != d.Frame.SpatialID || t.TemporalID != d.Frame.TemporalID {
			continue
		}
		m := templateMatch{index: i, customFrameDiffs: !slices.Equal(d.Frame.FrameDiffs, t.FrameDiffs), customDTIs: !slices.Equal(d.Frame.DTIs, t.DTIs)}
		for c := range s.NumChains {
			if activeChains>>uint(c)&1 == 1 && d.Frame.ChainDiffs[c] != t.ChainDiffs[c] {
				m.customChains = true
			}
		}
		if m.customFrameDiffs {
			m.extraBits += 2 * (1 + len(d.Frame.FrameDiffs))
			for _, f := range d.Frame.FrameDiffs {
				switch {
				case f <= 1<<4:
					m.extraBits += 4
				case f <= 1<<8:
					m.extraBits += 8
				default:
					m.extraBits += 12
				}
			}
		}
		if m.customDTIs {
			m.extraBits += 2 * len(d.Frame.DTIs)
		}
		if m.customChains {
			m.extraBits += 8 * s.NumChains
		}
		if best.index < 0 || m.extraBits < best.extraBits {
			best = m
		}
	}
	if best.index < 0 {
		return nil, errDescriptor
	}
	writeActive := d.ActiveDecodeTargets != nil && !(d.AttachedStructure != nil && *d.ActiveDecodeTargets == uint32(1)<<s.NumDecodeTargets-1)
	extended := best.extraBits > 0 || d.AttachedStructure != nil || d.ActiveDecodeTargets != nil

	w := &bitWriter{}
	w.write(boolBit(d.FirstPacketInFrame), 1)
	w.write(boolBit(d.LastPacketInFrame), 1)
	w.write(uint64((best.index+s.StructureID)%64), 6)
	w.write(uint64(d.FrameNumber), 16)
	if extended {
		w.write(boolBit(d.AttachedStructure != nil), 1)
		w.write(boolBit(writeActive), 1)
		w.write(boolBit(best.customDTIs), 1)
		w.write(boolBit(best.customFrameDiffs), 1)
		w.write(boolBit(best.customChains), 1)
		if d.AttachedStructure != nil {
			if err := writeStructure(w, d.AttachedStructure); err != nil {
				return nil, err
			}
		}
		if writeActive {
			w.write(uint64(*d.ActiveDecodeTargets), s.NumDecodeTargets)
		}
		if best.customDTIs {
			for _, dti := range d.Frame.DTIs {
				w.write(uint64(dti), 2)
			}
		}
		if best.customFrameDiffs {
			for _, f := range d.Frame.FrameDiffs {
				switch {
				case f <= 0 || f > 1<<12:
					return nil, errDescriptor
				case f <= 1<<4:
					w.write(1<<4|uint64(f-1), 6)
				case f <= 1<<8:
					w.write(2<<8|uint64(f-1), 10)
				default:
					w.write(3<<12|uint64(f-1), 14)
				}
			}
			w.write(0, 2)
		}
		if best.customChains {
			for c := range s.NumChains {
				diff := 0
				if activeChains>>uint(c)&1 == 1 {
					diff = d.Frame.ChainDiffs[c]
				}
				if diff < 0 || diff >= 1<<8 {
					return nil, errDescriptor
				}
				w.write(uint64(diff), 8)
			}
		}
	}
	return w.buf, nil
}

func writeStructure(w *bitWriter, s *FrameDependencyStructure) error {
	if len(s.Templates) == 0 || s.Templates[0].SpatialID != 0 || s.Templates[0].TemporalID != 0 || s.NumDecodeTargets < 1 || s.NumDecodeTargets > 32 {
		return errDescriptor
	}
	w.write(uint64(s.StructureID), 6)
	w.write(uint64(s.NumDecodeTargets-1), 5)
	for i := 1; i < len(s.Templates); i++ {
		prev, next := s.Templates[i-1], s.Templates[i]
		switch {
		case next.SpatialID == prev.SpatialID && next.TemporalID == prev.TemporalID:
			w.write(0, 2)
		case next.SpatialID == prev.SpatialID && next.TemporalID == prev.TemporalID+1:
			w.write(1, 2)
		case next.SpatialID == prev.SpatialID+1 && next.TemporalID == 0:
			w.write(2, 2)
		default:
			return errDescriptor
		}
	}
	w.write(3, 2)
	for _, t := range s.Templates {
		for _, dti := range t.DTIs {
			w.write(uint64(dti), 2)
		}
	}
	for _, t := range s.Templates {
		for _, f := range t.FrameDiffs {
			if f < 1 || f > 1<<4 {
				return errDescriptor
			}
			w.write(1<<4|uint64(f-1), 5)
		}
		w.write(0, 1)
	}
	w.writeNonSymmetric(uint32(s.NumChains), uint32(s.NumDecodeTargets+1))
	if s.NumChains > 0 {
		for _, c := range s.DecodeTargetProtectedByChain {
			w.writeNonSymmetric(uint32(c), uint32(s.NumChains))
		}
		for _, t := range s.Templates {
			for _, c := range t.ChainDiffs {
				if c < 0 || c >= 1<<4 {
					return errDescriptor
				}
				w.write(uint64(c), 4)
			}
		}
	}
	w.write(boolBit(len(s.Resolutions) > 0), 1)
	for _, r := range s.Resolutions {
		w.write(uint64(r[0]-1), 16)
		w.write(uint64(r[1]-1), 16)
	}
	return nil
}

func boolBit(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}
