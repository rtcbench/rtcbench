package vp9

import (
	"bytes"
	"testing"
)

// Chromium's RtpDependencyDescriptorExtensionTest cases (rtp_dependency_descriptor_extension_unittest.cc).
func TestDependencyDescriptorTemplateMatching(t *testing.T) {
	s := &FrameDependencyStructure{NumDecodeTargets: 2, NumChains: 2, DecodeTargetProtectedByChain: []int{0, 1},
		Templates: []FrameDependencyTemplate{{DTIs: dtis("SR"), FrameDiffs: []int{1}, ChainDiffs: []int{2, 2}}}}
	d := DependencyDescriptor{Frame: s.Templates[0]}
	if b, err := MarshalDependencyDescriptor(s, 0b11, &d); err != nil || len(b) != 3 {
		t.Fatalf("perfect template: %x %v, want 3 bytes", b, err)
	}
	// An inactive chain's difference grows without bound and does not need a custom chain.
	d.Frame.ChainDiffs = []int{2, 1000}
	if b, err := MarshalDependencyDescriptor(s, 0b01, &d); err != nil || len(b) != 3 {
		t.Fatalf("inactive chain: %x %v", b, err)
	}
	d.Frame.ChainDiffs = []int{1, 1000}
	if b, err := MarshalDependencyDescriptor(s, 0b01, &d); err != nil || len(b) <= 3 {
		t.Fatalf("custom chains: %x %v", b, err)
	}
	d.Frame.TemporalID = 1
	if _, err := MarshalDependencyDescriptor(s, 0b11, &d); err == nil {
		t.Fatal("wrote a frame with no template for its layer")
	}
}

func TestDependencyDescriptorMandatoryFields(t *testing.T) {
	s := L3T3Structure(nil, nil)
	f := NewL3T3Frames()
	f.frameID = 0x1234
	frame := f.Next(0, 0, true)
	frame = f.Next(1, 0, true)
	d := DependencyDescriptor{FirstPacketInFrame: true, LastPacketInFrame: false, FrameNumber: frame.FrameNumber, Frame: frame.Frame}
	b, err := MarshalDependencyDescriptor(s, frame.ActiveChains, &d)
	// S1 of a key picture is template 6; frame 0x1235.
	if err != nil || !bytes.Equal(b, []byte{0x80 | 6, 0x12, 0x35}) {
		t.Fatalf("%x %v", b, err)
	}
}

// With every layer on, Chromium's L3T3 frames each match a template exactly, in the order
// ScalabilityStructureL3T3 lists them: key, T2A, T1, T2B, then T0, T2A, T1, T2B.
func TestL3T3FramesMatchChromiumTemplates(t *testing.T) {
	s := L3T3Structure([]uint16{480, 960, 1920}, []uint16{270, 540, 1080})
	f := NewL3T3Frames()
	want := [][3]int{{0x1, 0x6, 0xB}, {0x3, 0x8, 0xD}, {0x2, 0x7, 0xC}, {0x4, 0x9, 0xE}, {0x0, 0x5, 0xA}, {0x3, 0x8, 0xD}, {0x2, 0x7, 0xC}, {0x4, 0x9, 0xE}, {0x0, 0x5, 0xA}}
	tids := []int{0, 2, 1, 2}
	for picture, templates := range want {
		for sid := range 3 {
			frame := f.Next(sid, tids[picture%4], picture == 0)
			d := DependencyDescriptor{FirstPacketInFrame: true, LastPacketInFrame: true, FrameNumber: frame.FrameNumber, Frame: frame.Frame}
			if frame.Keyframe {
				d.AttachedStructure = s
			}
			b, err := MarshalDependencyDescriptor(s, frame.ActiveChains, &d)
			if err != nil {
				t.Fatal(err)
			}
			if picture > 0 && (len(b) != 3 || int(b[0]&0x3F) != templates[sid]) {
				t.Fatalf("picture %d S%d: %x (frame %+v), want template %#x in 3 bytes", picture, sid, b, frame.Frame, templates[sid])
			}
			if picture == 0 && sid == 0 && (!frame.Keyframe || int(b[0]&0x3F) != templates[0] || b[3]&0x80 == 0) {
				t.Fatalf("key frame %x: want template 1 with the structure attached", b)
			}
		}
	}
}

// Chromium's StructureSizeBits (rtp_dependency_descriptor_writer.cc) for L3T3 with resolutions.
func TestL3T3StructureSize(t *testing.T) {
	s := L3T3Structure([]uint16{480, 960, 1920}, []uint16{270, 540, 1080})
	bits := 11 + 2*15 + 2*15*9 + 15
	for _, tmpl := range s.Templates {
		bits += 5 * len(tmpl.FrameDiffs)
	}
	bits += nonSymmetricBits(3, 10)
	for _, c := range s.DecodeTargetProtectedByChain {
		bits += nonSymmetricBits(uint32(c), 3)
	}
	bits += 4*15*3 + 1 + 32*3
	w := &bitWriter{}
	if err := writeStructure(w, s); err != nil || w.pos != bits {
		t.Fatalf("structure %d bits %v, want %d", w.pos, err, bits)
	}
}

// Dropping the top layer signals the remaining decode targets until every active chain
// has carried them, as ActiveDecodeTargetsHelper does.
func TestL3T3ActiveDecodeTargets(t *testing.T) {
	f := NewL3T3Frames()
	for sid := range 3 {
		if fr := f.Next(sid, 0, true); fr.ActiveDecodeTargets != nil {
			t.Fatalf("key S%d signalled %b with every layer on", sid, *fr.ActiveDecodeTargets)
		}
	}
	f.SetActiveLayers(2)
	signalled := 0
	for picture, tid := range []int{2, 1, 2, 0, 2} {
		for sid := range 2 {
			fr := f.Next(sid, tid, false)
			if fr.ActiveDecodeTargets != nil {
				if *fr.ActiveDecodeTargets != 0b000111111 || fr.ActiveChains != 0b011 {
					t.Fatalf("picture %d S%d: targets %b chains %b", picture, sid, *fr.ActiveDecodeTargets, fr.ActiveChains)
				}
				signalled++
			}
		}
	}
	// Both active chains run through the base layer's T0 frames, and a chain counts as served
	// once the frame after one of its frames is sent: the bitmask rides every frame up to and
	// including the T0 picture's base layer frame, then stops.
	if signalled != 7 {
		t.Fatalf("bitmask on %d frames, want 7", signalled)
	}
}
