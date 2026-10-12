package vp9

import "testing"

// keyframeHeader is a profile 0 key frame header through its base quantizer index, with
// loop filter deltas present so the bits before the quantizer are all exercised.
func keyframeHeader(width, height uint16, baseQIdx int) []byte {
	var data []byte
	pos := 0
	write := func(value uint32, n int) {
		for i := n - 1; i >= 0; i-- {
			if pos%8 == 0 {
				data = append(data, 0)
			}
			data[pos/8] |= byte((value>>uint(i))&1) << uint(7-pos%8)
			pos++
		}
	}
	write(2, 2)         // frame marker
	write(0, 2)         // profile 0
	write(0, 1)         // show_existing_frame
	write(0, 1)         // key frame
	write(1, 1)         // show_frame
	write(0, 1)         // error_resilient_mode
	write(0x498342, 24) // sync code
	write(1, 3)         // color space
	write(0, 1)         // color range
	write(uint32(width-1), 16)
	write(uint32(height-1), 16)
	write(0, 1)  // render size same as frame size
	write(1, 1)  // refresh_frame_context
	write(0, 1)  // frame_parallel_decoding_mode
	write(0, 2)  // frame_context_idx
	write(10, 6) // loop filter level
	write(0, 3)  // sharpness
	write(1, 1)  // mode_ref_delta_enabled
	write(1, 1)  // mode_ref_delta_update
	for i := range 4 {
		write(1, 1) // update_ref_delta
		write(uint32(i), 7)
	}
	write(0, 1) // update_mode_delta
	write(1, 1)
	write(5, 7)
	write(uint32(baseQIdx), 8)
	write(0, 8) // delta flags and beyond, not read
	return data
}

func TestParseFrameHeaderReadsSizeAndQuantizer(t *testing.T) {
	h, ok := ParseFrameHeader(keyframeHeader(1280, 720, 213))
	if !ok || !h.KeyFrame || h.Width != 1280 || h.Height != 720 || h.BaseQIdx != 213 {
		t.Fatalf("header=%+v ok=%v", h, ok)
	}
	if w, hh, ok := FrameDimensions(keyframeHeader(1920, 1080, 0)); !ok || w != 1920 || hh != 1080 {
		t.Fatalf("dimensions %dx%d ok=%v", w, hh, ok)
	}
}

func TestParseFrameHeaderRejectsTruncation(t *testing.T) {
	full := keyframeHeader(640, 360, 100)
	if _, ok := ParseFrameHeader(full[:len(full)-2]); ok {
		t.Fatal("a header cut before its quantizer parsed")
	}
	if w, h, ok := FrameDimensions(full[:len(full)-2]); !ok || w != 640 || h != 360 {
		t.Fatalf("the size should still read: %dx%d ok=%v", w, h, ok)
	}
}
