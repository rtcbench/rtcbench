package vp9

import (
	"bytes"
	"slices"
	"testing"
)

func newTestPayloader() *SVCPayloader {
	return &SVCPayloader{
		Config: SVCLayerConfig{
			NumSpatialLayers:  3,
			NumTemporalLayers: 3,
			Widths:            []uint16{480, 960, 1920},
			Heights:           []uint16{270, 540, 1080},
		},
		started: true,
	}
}

func TestSVCPayloader_KeyframeBaseLayer(t *testing.T) {
	p := newTestPayloader()
	frameData := bytes.Repeat([]byte{0xFF}, 100)

	payloads := p.PayloadSVC(1200, frameData, SVCFrameInfo{
		SID: 0, TID: 0, IsKeyframe: true,
	})
	if len(payloads) != 1 {
		t.Fatalf("got %d payloads, want 1", len(payloads))
	}

	var desc PayloadDescriptor
	if err := ParseVP9PayloadDescriptor(payloads[0], &desc); err != nil {
		t.Fatalf("parse descriptor: %v", err)
	}

	assertBit(t, "I", desc.I, 1)
	assertBit(t, "P", desc.P, 0) // keyframe
	assertBit(t, "L", desc.L, 1)
	assertBit(t, "F", desc.F, 1)
	assertBit(t, "B", desc.B, 1) // first packet
	assertBit(t, "E", desc.E, 1) // last packet (single)
	assertBit(t, "V", desc.V, 1) // SS present on keyframe
	assertBit(t, "SID", desc.SID, 0)
	assertBit(t, "TID", desc.TID, 0)
	assertBit(t, "SSPresent", desc.SSPresent, 1)

	// Verify frame data is at the end
	payload := payloads[0][desc.ByteLength:]
	if !bytes.Equal(payload, frameData) {
		t.Fatalf("frame payload mismatch: got %d bytes, want %d", len(payload), len(frameData))
	}
}

func TestSVCPayloader_NonKeyframe(t *testing.T) {
	p := newTestPayloader()
	frameData := bytes.Repeat([]byte{0xAA}, 50)

	payloads := p.PayloadSVC(1200, frameData, SVCFrameInfo{
		SID: 1, TID: 2, IsKeyframe: false,
	})
	if len(payloads) != 1 {
		t.Fatalf("got %d payloads, want 1", len(payloads))
	}

	var desc PayloadDescriptor
	if err := ParseVP9PayloadDescriptor(payloads[0], &desc); err != nil {
		t.Fatalf("parse descriptor: %v", err)
	}

	assertBit(t, "P", desc.P, 1) // non-keyframe
	assertBit(t, "L", desc.L, 1) // always set
	assertBit(t, "V", desc.V, 0) // no SS on non-keyframe
	assertBit(t, "SID", desc.SID, 1)
	assertBit(t, "TID", desc.TID, 2)
	assertBit(t, "DBit", desc.DBit, 1) // SID>0 → inter-layer dependency
	assertBit(t, "UBit", desc.UBit, 1)

	payloads = p.PayloadSVC(1200, frameData, SVCFrameInfo{SID: 0, TID: 0})
	if err := ParseVP9PayloadDescriptor(payloads[0], &desc); err != nil {
		t.Fatal(err)
	}
	assertBit(t, "UBit", desc.UBit, 1)
}

func TestSVCPayloader_Fragmentation(t *testing.T) {
	p := newTestPayloader()

	// 2000 bytes of frame data with MTU=1200 should fragment into 2 packets.
	frameData := bytes.Repeat([]byte{0xBB}, 2000)

	payloads := p.PayloadSVC(1200, frameData, SVCFrameInfo{
		SID: 0, TID: 0, IsKeyframe: true,
	})
	if len(payloads) < 2 {
		t.Fatalf("expected at least 2 fragments, got %d", len(payloads))
	}

	// First packet: B=1, E=0
	var desc0 PayloadDescriptor
	if err := ParseVP9PayloadDescriptor(payloads[0], &desc0); err != nil {
		t.Fatalf("parse first: %v", err)
	}
	assertBit(t, "B", desc0.B, 1)
	assertBit(t, "E", desc0.E, 0)
	assertBit(t, "V", desc0.V, 1) // SS only on first

	// Last packet: B=0, E=1
	var descN PayloadDescriptor
	last := payloads[len(payloads)-1]
	if err := ParseVP9PayloadDescriptor(last, &descN); err != nil {
		t.Fatalf("parse last: %v", err)
	}
	assertBit(t, "B", descN.B, 0)
	assertBit(t, "E", descN.E, 1)
	assertBit(t, "V", descN.V, 0) // no SS on continuation

	// Verify all fragments reconstruct the original frame
	var reassembled []byte
	for _, pl := range payloads {
		var d PayloadDescriptor
		ParseVP9PayloadDescriptor(pl, &d)
		reassembled = append(reassembled, pl[d.ByteLength:]...)
	}
	if !bytes.Equal(reassembled, frameData) {
		t.Fatalf("reassembled data length %d != original %d", len(reassembled), len(frameData))
	}
}

func TestSVCPayloader_PictureIDAdvance(t *testing.T) {
	p := newTestPayloader()
	frameData := []byte{0x01}

	// First access unit: PID=0
	payloads := p.PayloadSVC(1200, frameData, SVCFrameInfo{SID: 0, TID: 0, IsKeyframe: true})
	var desc0 PayloadDescriptor
	ParseVP9PayloadDescriptor(payloads[0], &desc0)
	if desc0.PictureID != 0 {
		t.Fatalf("first PID: got %d, want 0", desc0.PictureID)
	}

	p.AdvancePicture(0)

	// Second access unit: PID=1
	payloads = p.PayloadSVC(1200, frameData, SVCFrameInfo{SID: 0, TID: 1, IsKeyframe: false})
	var desc1 PayloadDescriptor
	ParseVP9PayloadDescriptor(payloads[0], &desc1)
	if desc1.PictureID != 1 {
		t.Fatalf("second PID: got %d, want 1", desc1.PictureID)
	}
}

func TestSVCPayloader_FlexibleReferences(t *testing.T) {
	for _, pattern := range [][]uint8{{0}, {0, 1}, {0, 2, 1, 2}} {
		p := newTestPayloader()
		p.Config.NumTemporalLayers = map[int]int{1: 1, 2: 2, 4: 3}[len(pattern)]
		for picture := 0; picture < 9; picture++ {
			tid := pattern[picture%len(pattern)]
			for sid := uint8(0); sid < 3; sid++ {
				raw := p.PayloadSVC(1200, []byte{0xde, 0xad}, SVCFrameInfo{SID: sid, TID: tid, IsKeyframe: picture == 0})[0]
				var d PayloadDescriptor
				if err := ParseVP9PayloadDescriptor(raw, &d); err != nil {
					t.Fatal(err)
				}
				if d.F != 1 || d.PictureID != uint16(picture) || !bytes.Equal(raw[d.ByteLength:], []byte{0xde, 0xad}) {
					t.Fatalf("bad flexible descriptor: %+v", d)
				}
				if picture > 0 {
					want := uint8(1)
					if tid == 0 {
						want = uint8(len(pattern))
					} else if len(pattern) == 4 && tid == 1 {
						want = 2
					}
					if raw[4] != want<<1 || d.ByteLength != 5 {
						t.Fatalf("layers=%d picture=%d SID=%d reference=%x length=%d", p.Config.NumTemporalLayers, picture, sid, raw[4], d.ByteLength)
					}
				} else if sid > 0 && d.ByteLength != 4 {
					t.Fatal("key upper layer contains temporal reference")
				}
			}
			p.AdvancePicture(tid)
		}
	}
}

func TestSVCPayloader_EmptyData(t *testing.T) {
	p := newTestPayloader()
	payloads := p.PayloadSVC(1200, nil, SVCFrameInfo{})
	if payloads != nil {
		t.Fatalf("expected nil for empty data, got %d payloads", len(payloads))
	}
}

func TestSVCPayloader_SSResolutions(t *testing.T) {
	p := newTestPayloader()
	frameData := bytes.Repeat([]byte{0x01}, 10)

	payloads := p.PayloadSVC(1200, frameData, SVCFrameInfo{
		SID: 0, TID: 0, IsKeyframe: true,
	})

	var desc PayloadDescriptor
	ParseVP9PayloadDescriptor(payloads[0], &desc)
	assertBit(t, "V", desc.V, 1)

	// The SS data starts at byte 4 (after flags + PID + layer).
	// SS format: [N_S|Y|G|---] then [W_hi, W_lo, H_hi, H_lo] * (N_S+1)
	ssOff := 4
	ssHeader := payloads[0][ssOff]
	nS := int(ssHeader>>5) + 1
	if nS != 3 {
		t.Fatalf("N_S+1: got %d, want 3", nS)
	}
	yBit := (ssHeader >> 4) & 1
	if yBit != 1 {
		t.Fatal("Y bit should be 1")
	}

	// Parse resolutions
	off := ssOff + 1
	for i, wantW := range []uint16{480, 960, 1920} {
		w := uint16(payloads[0][off])<<8 | uint16(payloads[0][off+1])
		if w != wantW {
			t.Fatalf("layer %d width: got %d, want %d", i, w, wantW)
		}
		off += 4 // skip height too
	}
	off = ssOff + 1 + 2 // skip first width
	for i, wantH := range []uint16{270, 540, 1080} {
		h := uint16(payloads[0][off])<<8 | uint16(payloads[0][off+1])
		if h != wantH {
			t.Fatalf("layer %d height: got %d, want %d", i, h, wantH)
		}
		off += 4 // next layer
	}
}

func TestSVCPayloader_FlexibleSSOmitsGOF(t *testing.T) {
	p := newTestPayloader()
	ss := p.buildSS()
	if ss[0]&0x08 != 0 || len(ss) != 13 {
		t.Fatalf("flexible SS unexpectedly includes GOF: %x", ss)
	}
}

func assertBit(t *testing.T, name string, got, want uint8) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %d, want %d", name, got, want)
	}
}

func TestSVCPayloader_UpSwitchAndNonReferenceBits(t *testing.T) {
	for _, tc := range []struct {
		configured, active int
		widths             []uint16
		z                  [3]uint8
	}{
		{3, 3, []uint16{480, 960, 1920}, [3]uint8{0, 0, 1}},
		{3, 2, []uint16{480, 960, 1920}, [3]uint8{0, 0, 1}},
		{0, 2, []uint16{480, 960, 1920}, [3]uint8{0, 0, 1}},
		{3, 1, []uint16{480}, [3]uint8{0, 0, 1}},
		{2, 2, []uint16{960, 1920}, [3]uint8{0, 1, 0}},
	} {
		p := newTestPayloader()
		p.Config.ConfiguredSpatialLayers, p.Config.NumSpatialLayers, p.Config.Widths = tc.configured, tc.active, tc.widths
		for picture, tid := range []uint8{0, 2, 1, 2, 0} {
			for sid := range uint8(tc.active) {
				var d PayloadDescriptor
				if err := ParseVP9PayloadDescriptor(p.PayloadSVC(1200, []byte{1, 2, 3}, SVCFrameInfo{SID: sid, TID: tid, IsKeyframe: picture == 0})[0], &d); err != nil {
					t.Fatal(err)
				}
				if d.UBit != 1 || d.Z != tc.z[sid] {
					t.Fatalf("%+v picture %d S%d T%d: U=%d Z=%d", tc, picture, sid, tid, d.UBit, d.Z)
				}
			}
			p.AdvancePicture(tid)
		}
	}
}

func TestSVCPayloader_RandomPictureIDStart(t *testing.T) {
	starts := map[uint16]bool{}
	for range 16 {
		p := &SVCPayloader{Config: SVCLayerConfig{NumSpatialLayers: 1, NumTemporalLayers: 1}}
		var first, second PayloadDescriptor
		ParseVP9PayloadDescriptor(p.PayloadSVC(1200, []byte{1}, SVCFrameInfo{IsKeyframe: true})[0], &first)
		p.AdvancePicture(0)
		ParseVP9PayloadDescriptor(p.PayloadSVC(1200, []byte{1}, SVCFrameInfo{})[0], &second)
		if first.M != 1 || first.PictureID >= 0x8000 || second.PictureID != (first.PictureID+1)&0x7FFF {
			t.Fatalf("picture IDs %d then %d", first.PictureID, second.PictureID)
		}
		starts[first.PictureID] = true
	}
	if len(starts) < 2 {
		t.Fatalf("16 payloaders started at %v", starts)
	}
}

func TestSVCPayloader_PictureIDWraps(t *testing.T) {
	p := newTestPayloader()
	p.pictureID = 0x7FFF
	p.AdvancePicture(0)
	var d PayloadDescriptor
	ParseVP9PayloadDescriptor(p.PayloadSVC(1200, []byte{1}, SVCFrameInfo{TID: 2})[0], &d)
	if d.PictureID != 0 {
		t.Fatalf("picture ID after 0x7FFF: %d", d.PictureID)
	}
}

func TestSVCPayloader_PacketSizeLimit(t *testing.T) {
	for _, tc := range []struct {
		transportCC, frame int
		key                bool
		want               []int
	}{
		{2, 1173, false, []int{1173}},
		{2, 1174, false, []int{587, 587}},
		{0, 1181, false, []int{1181}},
		{0, 1182, false, []int{591, 591}},
		{2, 1161, true, []int{1161}},
		{2, 1162, true, []int{574, 588}},
	} {
		p := newTestPayloader()
		p.Config.Extensions.TransportSequenceNumber = tc.transportCC
		var got []int
		info := SVCFrameInfo{SID: 1, TID: 0}
		if tc.key {
			info = SVCFrameInfo{SID: 0, TID: 0, IsKeyframe: true}
		}
		payloads := p.PayloadSVC(1200, bytes.Repeat([]byte{1}, tc.frame), info)
		for _, payload := range payloads {
			var d PayloadDescriptor
			if err := ParseVP9PayloadDescriptor(payload, &d); err != nil {
				t.Fatal(err)
			}
			got = append(got, len(payload)-d.ByteLength)
			if size := len(payload) + 12 + map[bool]int{false: 0, true: 8}[tc.transportCC > 0]; size > 1198 {
				t.Fatalf("%+v: %d-byte packet", tc, size)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Fatalf("%+v: %v", tc, got)
		}
	}
}
