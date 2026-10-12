package vp9

// FrameHeader is what the sender reads from a frame's uncompressed header (VP9 bitstream
// specification, section 6.2): its kind, its coded size and its base quantizer index.
type FrameHeader struct {
	KeyFrame, ShowExistingFrame bool
	Width, Height               uint16 // zero when the frame takes its size from a reference
	BaseQIdx                    int
}

// ParseFrameHeader reads a frame's uncompressed header through its quantization parameters.
func ParseFrameHeader(data []byte) (FrameHeader, bool) {
	h, _, ok := parseFrameHeader(data)
	return h, ok
}

func FrameDimensions(data []byte) (uint16, uint16, bool) {
	h, sized, _ := parseFrameHeader(data)
	if !sized || h.Width == 0 {
		return 0, 0, false
	}
	return h.Width, h.Height, true
}

// parseFrameHeader reports separately whether the header was readable through the frame
// size and through the base quantizer index.
func parseFrameHeader(data []byte) (h FrameHeader, sized, ok bool) {
	pos := 0
	valid := true
	read := func(n int) uint32 {
		if pos+n > len(data)*8 {
			valid = false
			return 0
		}
		var value uint32
		for range n {
			value = value<<1 | uint32((data[pos/8]>>uint(7-pos%8))&1)
			pos++
		}
		return value
	}
	if read(2) != 2 {
		return h, false, false
	}
	profile := read(1) | read(1)<<1
	if profile == 3 && read(1) != 0 {
		return h, false, false
	}
	if read(1) != 0 {
		h.ShowExistingFrame = true
		return h, false, false
	}
	h.KeyFrame = read(1) == 0
	showFrame := read(1) != 0
	errorResilient := read(1) != 0
	intraOnly := false
	if !h.KeyFrame {
		if !showFrame {
			intraOnly = read(1) != 0
		}
		if !errorResilient {
			read(2)
		}
	}
	if h.KeyFrame || intraOnly {
		if read(24) != 0x498342 {
			return h, false, false
		}
		if h.KeyFrame || profile > 0 {
			if profile >= 2 {
				read(1)
			}
			colorSpace := read(3)
			if colorSpace != 7 {
				read(1)
				if profile == 1 || profile == 3 {
					read(2)
					if read(1) != 0 {
						return h, false, false
					}
				}
			} else if profile == 1 || profile == 3 {
				if read(1) != 0 {
					return h, false, false
				}
			} else {
				return h, false, false
			}
		}
		if intraOnly {
			read(8)
		}
		h.Width, h.Height = uint16(read(16)+1), uint16(read(16)+1)
		sized = valid
		if read(1) != 0 {
			read(32)
		}
	} else {
		read(8)
		read(12)
		found := false
		for range 3 {
			if read(1) != 0 {
				found = true
				break
			}
		}
		if !found {
			h.Width, h.Height = uint16(read(16)+1), uint16(read(16)+1)
		}
		sized = valid
		if read(1) != 0 {
			read(32)
		}
		read(1)
		if read(1) == 0 {
			read(2)
		}
	}
	if !errorResilient {
		read(2)
	}
	read(2)
	read(6)
	read(3)
	if read(1) != 0 && read(1) != 0 {
		for range 4 {
			if read(1) != 0 {
				read(7)
			}
		}
		for range 2 {
			if read(1) != 0 {
				read(7)
			}
		}
	}
	h.BaseQIdx = int(read(8))
	return h, sized, valid
}
