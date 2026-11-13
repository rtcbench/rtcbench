package vp9

import (
	"encoding/binary"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
)

// DependencyDescriptorFactory adds Chromium's dependency descriptor (RtpSenderVideo,
// rtp_sender_video.cc) to outgoing VP9 L3T3 streams whose remote end negotiated it,
// deriving each frame's fields from the VP9 payload descriptor. Retransmissions carry
// the descriptor of the packet they repeat. Widths and Heights are the spatial layers'
// resolutions, which the structure on key frames carries.
type DependencyDescriptorFactory struct {
	Widths, Heights []uint16
	Link            *DescriptorLink
}

type DescriptorLink struct {
	stream atomic.Pointer[dependencyStream]
}

func (f DependencyDescriptorFactory) NewInterceptor(string) (interceptor.Interceptor, error) {
	return &dependencyInterceptor{structure: L3T3Structure(f.Widths, f.Heights), link: f.Link}, nil
}

type dependencyInterceptor struct {
	interceptor.NoOp
	structure *FrameDependencyStructure
	link      *DescriptorLink
}

const (
	sentDescriptors = 1 << 11
	maxTemplates    = 64
	oneByteMaxID    = 14
	oneByteMaxValue = 16
)

type dependencyStream struct {
	mu           sync.Mutex
	ssrc         uint32
	longID       bool
	frames       *L3T3Frames
	preview      L3T3Frames
	frame        LayerFrame
	sent         [sentDescriptors][]byte
	sentSeq      [sentDescriptors]uint16
	structure    *FrameDependencyStructure
	structureSet bool
}

type descriptorSizes struct {
	first, other int
	longID       bool
}

func (i *dependencyInterceptor) BindLocalStream(info *interceptor.StreamInfo, writer interceptor.RTPWriter) interceptor.RTPWriter {
	var id uint8
	for _, e := range info.RTPHeaderExtensions {
		if e.URI == DependencyDescriptorURI {
			id = uint8(e.ID)
		}
	}
	if id == 0 || !strings.EqualFold(info.MimeType, "video/VP9") {
		return writer
	}
	s := &dependencyStream{ssrc: info.SSRC, longID: id > oneByteMaxID, frames: NewL3T3Frames(), structure: i.structure}
	s.preview = *s.frames
	if i.link != nil {
		i.link.stream.Store(s)
	}
	return interceptor.RTPWriterFunc(func(h *rtp.Header, payload []byte, attrs interceptor.Attributes) (int, error) {
		if dd := s.descriptor(h, payload, info); dd != nil {
			profile := uint16(rtp.ExtensionProfileOneByte)
			if len(dd) > oneByteMaxValue || s.longID {
				profile = rtp.ExtensionProfileTwoByte
			}
			if err := h.SetExtensionWithProfile(id, dd, profile); err != nil {
				return 0, err
			}
		}
		return writer.Write(h, payload, attrs)
	})
}

func (i *dependencyInterceptor) UnbindLocalStream(info *interceptor.StreamInfo) {
	if i.link == nil {
		return
	}
	if s := i.link.stream.Load(); s != nil && s.ssrc == info.SSRC {
		i.link.stream.CompareAndSwap(s, nil)
	}
}

func (l *DescriptorLink) sizes(sid, tid int, key bool, active int, widths, heights []uint16) (descriptorSizes, bool) {
	if l == nil {
		return descriptorSizes{}, false
	}
	s := l.stream.Load()
	if s == nil {
		return descriptorSizes{}, false
	}
	return s.reserve(sid, tid, key, active, widths, heights), true
}

func (s *dependencyStream) reserve(sid, tid int, key bool, active int, widths, heights []uint16) descriptorSizes {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sid == 0 {
		s.frames.SetActiveLayers(active)
		s.preview = *s.frames
	}
	frame := s.preview.Next(sid, tid, key)
	structure := s.structure
	d := DependencyDescriptor{FirstPacketInFrame: true, FrameNumber: frame.FrameNumber, Frame: frame.Frame, ActiveDecodeTargets: frame.ActiveDecodeTargets}
	if frame.Keyframe {
		structure = s.structureFor(widths, heights)
		d.AttachedStructure = structure
	}
	first, err := MarshalDependencyDescriptor(structure, frame.ActiveChains, &d)
	if err != nil {
		return descriptorSizes{}
	}
	d.FirstPacketInFrame, d.ActiveDecodeTargets, d.AttachedStructure = false, nil, nil
	other, err := MarshalDependencyDescriptor(structure, frame.ActiveChains, &d)
	if err != nil {
		return descriptorSizes{}
	}
	return descriptorSizes{first: len(first), other: len(other), longID: s.longID}
}

func (s *dependencyStream) structureFor(widths, heights []uint16) *FrameDependencyStructure {
	next := l3t3Structure(structureResolutions(s.structure.Resolutions, widths, heights))
	if next.equal(s.structure) {
		return s.structure
	}
	if s.structureSet {
		next.StructureID = (s.structure.StructureID + len(s.structure.Templates)) % maxTemplates
	}
	return next
}

func structureResolutions(current [][2]int, widths, heights []uint16) [][2]int {
	n := min(len(widths), len(heights), 3)
	if n == 0 {
		return current
	}
	resolutions := make([][2]int, 3)
	keep := len(current) == 3
	for i := range n {
		resolutions[i] = [2]int{int(widths[i]), int(heights[i])}
		keep = keep && current[i] == resolutions[i]
	}
	if keep {
		return current
	}
	for i := n; i < 3; i++ {
		resolutions[i] = [2]int{2 * resolutions[i-1][0], 2 * resolutions[i-1][1]}
	}
	return resolutions
}

func (s *dependencyStream) descriptor(h *rtp.Header, payload []byte, info *interceptor.StreamInfo) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h.SSRC == info.SSRCRetransmission && info.SSRCRetransmission != 0 {
		if len(payload) < 2 {
			return nil
		}
		seq := binary.BigEndian.Uint16(payload)
		if slot := seq % sentDescriptors; s.sentSeq[slot] == seq {
			return s.sent[slot]
		}
		return nil
	}
	if h.SSRC != info.SSRC || len(payload) == 0 {
		return nil
	}
	var desc PayloadDescriptor
	if err := ParseVP9PayloadDescriptor(payload, &desc); err != nil {
		return nil
	}
	if desc.B == 1 {
		key := desc.P == 0 && desc.SID == 0
		if desc.V == 1 && desc.SID == 0 && desc.SSNumLayers > 0 {
			s.frames.SetActiveLayers(int(desc.SSNumLayers))
		}
		if key {
			// The structure carries the layer sizes the encoder is producing, which change
			// with Chromium's quality scaler.
			var widths, heights []uint16
			if n := int(desc.SSNumLayers); desc.V == 1 && desc.SSResolutionPresent == 1 && n <= MaxSSLayers {
				widths, heights = desc.SSWidths[:n], desc.SSHeights[:n]
			}
			s.structure = s.structureFor(widths, heights)
			s.structureSet = true
		}
		s.frame = s.frames.Next(int(desc.SID), int(desc.TID), key)
	}
	d := DependencyDescriptor{
		FirstPacketInFrame: desc.B == 1,
		LastPacketInFrame:  desc.E == 1,
		FrameNumber:        s.frame.FrameNumber,
		Frame:              s.frame.Frame,
	}
	if d.FirstPacketInFrame {
		d.ActiveDecodeTargets = s.frame.ActiveDecodeTargets
		if s.frame.Keyframe {
			d.AttachedStructure = s.structure
		}
	}
	dd, err := MarshalDependencyDescriptor(s.structure, s.frame.ActiveChains, &d)
	if err != nil {
		return nil
	}
	// A picture that ends below the top active layer means that layer was dropped; the SS
	// that says so only comes with the next base temporal layer picture.
	if h.Marker && int(desc.SID)+1 < s.frames.activeLayers {
		s.frames.SetActiveLayers(int(desc.SID) + 1)
	}
	slot := h.SequenceNumber % sentDescriptors
	s.sent[slot], s.sentSeq[slot] = dd, h.SequenceNumber
	return dd
}
