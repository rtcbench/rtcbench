package vp9

type PayloadSizeLimits struct {
	MaxPayloadLen            int
	FirstPacketReductionLen  int
	LastPacketReductionLen   int
	SinglePacketReductionLen int
}

func SplitAboutEqually(payloadLen int, limits PayloadSizeLimits) []int {
	if payloadLen <= 0 {
		return nil
	}
	if limits.MaxPayloadLen >= limits.SinglePacketReductionLen+payloadLen {
		return []int{payloadLen}
	}
	if limits.MaxPayloadLen-limits.FirstPacketReductionLen < 1 || limits.MaxPayloadLen-limits.LastPacketReductionLen < 1 {
		return nil
	}
	totalBytes := payloadLen + limits.FirstPacketReductionLen + limits.LastPacketReductionLen
	numPacketsLeft := (totalBytes + limits.MaxPayloadLen - 1) / limits.MaxPayloadLen
	if numPacketsLeft == 1 {
		numPacketsLeft = 2
	}
	if payloadLen < numPacketsLeft {
		return nil
	}
	bytesPerPacket := totalBytes / numPacketsLeft
	numLargerPackets := totalBytes % numPacketsLeft
	remaining := payloadLen
	result := make([]int, 0, numPacketsLeft)
	first := true
	for remaining > 0 {
		if numPacketsLeft == numLargerPackets {
			bytesPerPacket++
		}
		current := bytesPerPacket
		if first {
			if current > limits.FirstPacketReductionLen+1 {
				current -= limits.FirstPacketReductionLen
			} else {
				current = 1
			}
		}
		current = min(current, remaining)
		if numPacketsLeft == 2 && current == remaining {
			current--
		}
		result = append(result, current)
		remaining -= current
		numPacketsLeft--
		first = false
	}
	return result
}
