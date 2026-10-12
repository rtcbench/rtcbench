package ivf

// BuildSuperframe constructs a VP9 superframe from the given sub-frame data.
// The superframe format is:
//
//	[frame_0][frame_1]...[frame_N][marker][size_0]...[size_N][marker]
//
// Marker byte: bits[7:5]=110, bits[4:3]=mag_minus_1, bits[2:0]=frames_minus_1
func BuildSuperframe(subFrames [][]byte) []byte {
	// Determine the number of bytes needed per size field.
	maxSize := 0
	totalData := 0
	for _, f := range subFrames {
		if len(f) > maxSize {
			maxSize = len(f)
		}
		totalData += len(f)
	}

	sizeBytes := 1
	for maxSize >= (1 << (8 * sizeBytes)) {
		sizeBytes++
	}

	numFrames := len(subFrames)
	indexSize := 2 + numFrames*sizeBytes
	out := make([]byte, 0, totalData+indexSize)

	// Write frame data
	for _, f := range subFrames {
		out = append(out, f...)
	}

	marker := byte(0xC0) | byte((sizeBytes-1)<<3) | byte(numFrames-1)
	out = append(out, marker)

	// Write sizes (little-endian)
	for _, f := range subFrames {
		size := len(f)
		for j := range sizeBytes {
			out = append(out, byte(size>>(8*j)))
		}
	}

	out = append(out, marker)
	return out
}
