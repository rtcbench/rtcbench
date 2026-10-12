package vp9

import (
	"encoding/binary"
	"slices"
	"strings"
	"sync"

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
}

func (f DependencyDescriptorFactory) NewInterceptor(string) (interceptor.Interceptor, error) {
	return &dependencyInterceptor{structure: L3T3Structure(f.Widths, f.Heights)}, nil
}

type dependencyInterceptor struct {
	interceptor.NoOp
	structure *FrameDependencyStructure
}

const sentDescriptors = 1 << 11

type dependencyStream struct {
	mu        sync.Mutex
	frames    *L3T3Frames
	frame     LayerFrame
	sent      [sentDescriptors][]byte
	sentSeq   [sentDescriptors]uint16
	structure *FrameDependencyStructure
	heights   []uint16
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
	s := &dependencyStream{frames: NewL3T3Frames(), structure: i.structure}
	return interceptor.RTPWriterFunc(func(h *rtp.Header, payload []byte, attrs interceptor.Attributes) (int, error) {
		if dd := s.descriptor(h, payload, info); dd != nil {
			profile := uint16(rtp.ExtensionProfileOneByte)
			if len(dd) > 16 || id > 14 {
				profile = rtp.ExtensionProfileTwoByte
			}
			if err := h.SetExtensionWithProfile(id, dd, profile); err != nil {
				return 0, err
			}
		}
		return writer.Write(h, payload, attrs)
	})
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
		if desc.V == 1 && desc.SID == 0 && desc.SSNumLayers > 0 {
			s.frames.SetActiveLayers(int(desc.SSNumLayers))
			// The structure carries the layer sizes the encoder is producing, which change
			// with Chromium's quality scaler.
			if n := int(desc.SSNumLayers); desc.SSResolutionPresent == 1 && n <= MaxSSLayers && !slices.Equal(desc.SSHeights[:n], s.heights) {
				s.heights = append([]uint16(nil), desc.SSHeights[:n]...)
				s.structure = L3T3Structure(desc.SSWidths[:n], desc.SSHeights[:n])
			}
		}
		s.frame = s.frames.Next(int(desc.SID), int(desc.TID), desc.P == 0 && desc.SID == 0)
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
