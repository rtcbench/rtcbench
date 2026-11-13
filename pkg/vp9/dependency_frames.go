package vp9

import (
	"slices"
)

// L3T3Frames follows a VP9 L3T3 stream with inter-layer prediction the way Chromium
// describes it: ScalabilityStructureFullSvc's frame configurations
// (scalability_structure_full_svc.cc), the frame ids, dependencies and chains
// RtpPayloadParams derives from them (rtp_payload_params.cc,
// frame_dependencies_calculator.cc, chain_diff_calculator.cc), and the
// active decode targets RtpSenderVideo signals (active_decode_targets_helper.cc).
type L3T3Frames struct {
	frameID        int64
	pattern        framePattern
	canT0, canT1   [3]bool
	buffers        [9]bufferUsage
	spatialBuffer  int
	chainLast      [3]int64
	activeLayers   int
	lastActive     uint32
	activeChains   uint32
	unsentOnChains uint32
	lastFrameID    int64
}

type framePattern int

const (
	patternNone framePattern = iota
	patternKey
	patternDeltaT0
	patternDeltaT1
	patternDeltaT2A
	patternDeltaT2B
)

type bufferUsage struct {
	frameID int64 // -1 when never updated
	deps    []int64
}

type LayerFrame struct {
	Frame               FrameDependencyTemplate
	FrameNumber         uint16
	Keyframe            bool
	ActiveDecodeTargets *uint32
	ActiveChains        uint32
}

func NewL3T3Frames() *L3T3Frames {
	f := &L3T3Frames{frameID: 1, activeLayers: 3, lastActive: 1<<9 - 1, activeChains: 0b111}
	for i := range f.buffers {
		f.buffers[i].frameID = -1
	}
	f.chainLast = [3]int64{-1, -1, -1}
	return f
}

func (f *L3T3Frames) SetActiveLayers(n int) {
	f.activeLayers = min(max(n, 1), 3)
}

// Next describes the next layer frame. A picture's frames come lowest spatial layer
// first; key is true for the key picture's base layer.
func (f *L3T3Frames) Next(sid, tid int, key bool) LayerFrame {
	if sid == 0 || f.pattern == patternNone {
		f.startPicture(tid, key)
	}
	var referenced, updated []int
	buffer := func(s, t int) int { return s*3 + t }
	switch f.pattern {
	case patternKey, patternDeltaT0:
		if f.spatialBuffer >= 0 {
			referenced = append(referenced, f.spatialBuffer)
		}
		if f.canT0[sid] {
			referenced = append(referenced, buffer(sid, 0))
		}
		updated = append(updated, buffer(sid, 0))
		f.spatialBuffer = buffer(sid, 0)
	case patternDeltaT1:
		referenced = append(referenced, buffer(sid, 0))
		if f.spatialBuffer >= 0 {
			referenced = append(referenced, f.spatialBuffer)
		}
		updated = append(updated, buffer(sid, 1))
		f.spatialBuffer = buffer(sid, 1)
	default:
		if f.pattern == patternDeltaT2B && f.canT1[sid] {
			referenced = append(referenced, buffer(sid, 1))
		} else {
			referenced = append(referenced, buffer(sid, 0))
		}
		if f.spatialBuffer >= 0 {
			referenced = append(referenced, f.spatialBuffer)
		}
		if sid < 2 {
			updated = append(updated, buffer(sid, 2))
		}
		f.spatialBuffer = buffer(sid, 2)
	}
	if tid == 0 {
		f.canT0[sid] = true
	}
	if tid == 1 {
		f.canT1[sid] = true
	}

	id := f.frameID
	f.frameID++
	keyframe := key && sid == 0
	frame := FrameDependencyTemplate{SpatialID: sid, TemporalID: tid}
	for _, dep := range f.dependencies(id, referenced, updated) {
		frame.FrameDiffs = append(frame.FrameDiffs, int(id-dep))
	}
	for s := range 3 {
		for t := range 3 {
			frame.DTIs = append(frame.DTIs, f.dti(s, t, sid, tid, keyframe))
		}
	}
	partOfChain := [3]bool{}
	if tid == 0 {
		for c := range 3 {
			partOfChain[c] = sid <= c
		}
	}
	if keyframe {
		for c := range 3 {
			if partOfChain[c] {
				f.chainLast[c] = -1
			}
		}
	}
	for c := range 3 {
		diff := 0
		if f.chainLast[c] >= 0 {
			diff = int(id - f.chainLast[c])
		}
		frame.ChainDiffs = append(frame.ChainDiffs, diff)
		if partOfChain[c] {
			f.chainLast[c] = id
		}
	}
	out := LayerFrame{Frame: frame, FrameNumber: uint16(id), Keyframe: keyframe}
	f.trackActiveDecodeTargets(keyframe, id, frame.ChainDiffs)
	if f.unsentOnChains != 0 {
		active := f.lastActive
		out.ActiveDecodeTargets = &active
	}
	out.ActiveChains = f.activeChains
	return out
}

func (f *L3T3Frames) startPicture(tid int, key bool) {
	switch {
	case key:
		f.pattern = patternKey
		f.canT0 = [3]bool{}
	case tid == 0:
		f.pattern = patternDeltaT0
	case tid == 1:
		f.pattern = patternDeltaT1
	case f.pattern == patternDeltaT1:
		f.pattern = patternDeltaT2B
	default:
		f.pattern = patternDeltaT2A
	}
	if f.pattern == patternKey || f.pattern == patternDeltaT0 {
		f.canT1 = [3]bool{}
		for s := f.activeLayers; s < 3; s++ {
			f.canT0[s] = false
		}
	}
	f.spatialBuffer = -1
}

func (f *L3T3Frames) dti(dtSID, dtTID, sid, tid int, keyframe bool) DecodeTargetIndication {
	return fullSVCIndication(dtSID, dtTID, sid, tid, keyframe || f.pattern == patternKey)
}

func fullSVCIndication(dtSID, dtTID, sid, tid int, keyPicture bool) DecodeTargetIndication {
	switch {
	case dtSID < sid || dtTID < tid:
		return DTINotPresent
	case dtSID == sid && dtTID == 0:
		return DTISwitch
	case dtSID == sid && dtTID == tid:
		return DTIDiscardable
	case dtSID == sid:
		return DTISwitch
	case keyPicture:
		return DTISwitch
	}
	return DTIRequired
}

func temporalUpSwitch(sid, tid, temporalLayers int) bool {
	for t := tid + 1; t < temporalLayers; t++ {
		if fullSVCIndication(sid, t, sid, tid, false) != DTISwitch {
			return false
		}
	}
	return true
}

// dependencies is FrameDependenciesCalculator::FromBuffersUsage: the frames in the
// referenced buffers less those they themselves depend on, oldest first.
func (f *L3T3Frames) dependencies(id int64, referenced, updated []int) []int64 {
	var direct, indirect []int64
	for _, b := range referenced {
		if f.buffers[b].frameID < 0 {
			continue
		}
		direct = append(direct, f.buffers[b].frameID)
		indirect = append(indirect, f.buffers[b].deps...)
	}
	slices.Sort(direct)
	direct = slices.Compact(direct)
	var deps []int64
	for _, d := range direct {
		if !slices.Contains(indirect, d) {
			deps = append(deps, d)
		}
	}
	for _, b := range updated {
		f.buffers[b] = bufferUsage{frameID: id, deps: slices.Clone(direct)}
	}
	return deps
}

// trackActiveDecodeTargets is ActiveDecodeTargetsHelper::OnFrame: a change is signalled on
// frames until every active chain has carried it; a key frame resets to all active.
func (f *L3T3Frames) trackActiveDecodeTargets(keyframe bool, id int64, chainDiffs []int) {
	const all = uint32(1)<<9 - 1
	active := uint32(0)
	for s := range f.activeLayers {
		active |= 0b111 << uint(3*s)
	}
	if keyframe {
		f.lastActive, f.activeChains, f.unsentOnChains = all, 0b111, 0
	} else {
		for c, diff := range chainDiffs {
			if int64(diff) == id-f.lastFrameID {
				f.unsentOnChains &^= 1 << uint(c)
			}
		}
	}
	f.lastFrameID = id
	if active == f.lastActive {
		return
	}
	f.lastActive = active
	f.activeChains = 0
	for dt := range 9 {
		if active>>uint(dt)&1 == 1 {
			f.activeChains |= 1 << uint(dt/3)
		}
	}
	f.unsentOnChains = f.activeChains
}
