package vp9

import "testing"

func dimensionHeader(profile, kind int, width, height uint16, inherited bool) []byte {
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
	write(2, 2)
	write(uint32(profile&1), 1)
	write(uint32(profile>>1), 1)
	if profile == 3 {
		write(0, 1)
	}
	write(0, 1)
	if kind == 0 {
		write(0, 1)
	} else {
		write(1, 1)
	}
	write(0, 1)
	write(0, 1)
	if kind != 0 {
		if kind == 1 {
			write(1, 1)
		} else {
			write(0, 1)
		}
		write(0, 2)
	}
	if kind < 2 {
		write(0x498342, 24)
		if kind == 0 || profile > 0 {
			if profile >= 2 {
				write(0, 1)
			}
			write(1, 3)
			write(0, 1)
			if profile == 1 || profile == 3 {
				write(0, 3)
			}
		}
		if kind == 1 {
			write(0, 8)
		}
	} else {
		write(0, 8)
		write(0, 12)
		if inherited {
			write(1, 1)
			return data
		}
		write(0, 3)
	}
	write(uint32(width-1), 16)
	write(uint32(height-1), 16)
	return data
}

func TestFrameDimensions(t *testing.T) {
	for profile := 0; profile < 4; profile++ {
		for kind := 0; kind < 3; kind++ {
			data := dimensionHeader(profile, kind, 960, 540, false)
			width, height, known := FrameDimensions(data)
			if !known || width != 960 || height != 540 {
				t.Fatalf("profile=%d kind=%d: %dx%d known=%v", profile, kind, width, height, known)
			}
			for n := 0; n < len(data); n++ {
				if _, _, known := FrameDimensions(data[:n]); known {
					t.Fatalf("profile=%d kind=%d: truncated length %d was accepted", profile, kind, n)
				}
			}
		}
	}
	for _, data := range [][]byte{{0x88}, dimensionHeader(0, 2, 960, 540, true), {0}} {
		width, height, known := FrameDimensions(data)
		if known || width != 0 || height != 0 {
			t.Fatalf("unknown size: %dx%d known=%v", width, height, known)
		}
	}
}
