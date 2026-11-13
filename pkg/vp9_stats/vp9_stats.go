package vp9_stats

import (
	"encoding/json"
	"fmt"
	"math"
	"math/bits"

	"github.com/rtcbench/rtcbench/pkg/tuning"
	"github.com/rtcbench/rtcbench/pkg/vp9"
)

const (
	maxLayerSpatialID  = 2
	maxLayerTemporalID = 2

	nSpatialLayers  = maxLayerSpatialID + 1
	nTemporalLayers = maxLayerTemporalID + 1

	DefaultStatsBufferSize = 768

	fpsEWMAAlpha     = float32(0.9)
	bitrateEWMAAlpha = fpsEWMAAlpha

	rtpClockRate = 90_000

	frameJitterGain = 1.0 / 16.0

	jitterMaxDiffUS = 5 * 1_000_000.0

	DefaultIntervalUS = int64(1_000_000)
)

const (
	pictureWaiting = iota
	pictureDecodable
	pictureDead
)

type pendingLayer struct {
	beginSeq   uint16
	endSeq     uint16
	hasBegin   bool
	hasEnd     bool
	predicted  bool
	interLayer bool
	marker     bool
	numRefs    uint8
	refs       [3]uint8
	received   sequenceSet
}

type pendingPicture struct {
	rtpTimestamp uint32
	firstSeq     uint16
	lastSeq      uint16
	lastArrival  int64
	tid          uint8
	maxSID       uint8
	flexible     bool
	hasPictureID bool
	pictureID    uint16
	pictureMask  uint16
	invalidRefs  bool
	hasTL0       bool
	tl0          uint8
	layers       [vp9.MaxSSLayers]pendingLayer
	widths       [vp9.MaxSSLayers]uint16
	heights      [vp9.MaxSSLayers]uint16
}

type referencePicture struct {
	id    int64
	ready uint8
}

type FrameStatistics struct {
	onFrameLost func(nowNano int64)

	// bufferSize ring buffer capacity
	bufferSize int

	// sampleSequenceNo this sequence number counts the number of calls to TakeSample which writes it to each sample
	sampleSequenceNo uint64

	// pos current position in the buffer
	pos int

	// len number of packets in the buffer
	len int

	// packets buffer of parsed frameInfo per VP9 payload
	packets []frameInfo

	// layers histogram of SID x TID counts
	layers [nSpatialLayers][nTemporalLayers]int

	// rtpTimestamps histogram of rtpTimestamps (used for frame counting)
	rtpTimestamps map[uint32]int

	// uniqueRtpTimestamps cached count of unique packet timestamps (used as estimated count of frames)
	uniqueRtpTimestamps int

	// latestSmoothFPS latest computed smoothed frame per second value
	latestSmoothFPS float32

	// latestSmoothBPS latest computed smoothed bits per second value
	latestSmoothBitrate float32

	// skipInvalidPackets count of packets skipped from stats due to invalid data
	skipInvalidPackets int64

	// sumBytes total byte sum of all rtp payloads in the buffer
	sumBytes int64

	// initialized indicates that the buffer has been initialized
	initialized bool

	// sample contains measurements that reset on successful publish
	sample SampleData

	// --- frame tracking ---

	pending             map[uint32]*pendingPicture
	pendingOrder        []uint32
	finalizedTimestamp  uint32
	hasFinalizedPicture bool
	nextSeq             uint16
	blocked             bool
	blockedHead         uint32
	framesChanged       bool
	hasAssembledFrame   bool
	keyframeDeadline    int64
	lastPacketArrival   int64
	lastKeyPacket       int64
	keyTimestamp        uint32
	hasKeyPacket        bool

	// Tracks descriptor reference continuity, not decoding or presentation.
	tl0Ready    uint8
	prevReady   uint8
	prevPID     uint16
	prevPIDMask uint16
	hasPrevPID  bool
	hasTL0      bool
	lastTL0     uint8
	flexHistory [128]referencePicture
	flexID      int64
	flexRawID   uint16
	hasFlexID   bool

	// frameComplete tracks whether each finalized frame (by RTP timestamp) was complete
	frameComplete map[uint32]bool

	// uniqueCompleteFrames count of complete frames currently in the ring buffer
	uniqueCompleteFrames int

	// latestDecoderBufferFPS most recent decoder buffer FPS (excludes incomplete frames)
	latestDecoderBufferFPS float32

	// latestSmoothDecoderFPS EWMA-smoothed decoder FPS
	latestSmoothDecoderFPS float32

	// framesComplete monotonic count of finalized complete frames
	framesComplete int64

	// framesLost monotonic count of finalized incomplete frames
	framesLost int64

	hasInOrderPacket bool

	recvSeqMax int64

	inOrderPackets int64

	lastInOrderArrival int64

	lastInOrderRTPTimestamp uint32

	frameJitterQ4 int32

	packetJitterUS float64

	layerWidth  [vp9.MaxSSLayers]uint16
	layerHeight [vp9.MaxSSLayers]uint16

	lastFrameSID uint8

	frameWidth  uint16
	frameHeight uint16

	keyframeStartupUS, keyframeStallUS, keyframeRetryUS, inactivityUS, holdUS int64
	maxPending                                                                int

	intervalStart       int64
	intervalBytes       int64
	intervalFrames      int64
	lastIntervalBitrate float32
	lastIntervalFPS     float32
	lastIntervalStartUS int64
	lastIntervalEndUS   int64
}

// SampleData per-sample data which is reset on EndSample()
type SampleData struct {
	TotalBytes                int64 `json:"total_bytes"`
	FirstPacketClientReadTime int64 `json:"first_pkt_cl_read_t"`
	LastPacketClientReadTime  int64 `json:"last_pkt_cl_read_t"`
}

type frameInfo struct {
	// clientReadTime packet received-at time (epoch utc microseconds)
	clientReadTime int64

	// rtpTimestamp remote timestamp (all packets of the same frame have the same timestamp)
	rtpTimestamp uint32

	// seqNo RTP sequence number
	seqNo uint16

	// nBytes is byte count of the packet used to calculate bitrate (configured by caller of AcceptPacket)
	nBytes int

	// bufferFPS FPS computed using start and end time of packets in buffer
	bufferFPS float32

	// bufferBitrate bits per second computed using start and end time of packets in buffer
	bufferBitrate float32

	// spatialID video resolution (see PayloadDescriptor.SID)
	spatialID uint8

	// temporalID video frame rate (see PayloadDescriptor.TID)
	temporalID uint8
}

type VideoQualitySample struct {
	// SequenceNo monotonic sequence number
	SequenceNo uint64 `json:"seq"`

	// Nickname participant nickname
	Nickname string `json:"nickname"`

	// SmoothFPS latest computed smoothed frame per second value
	SmoothFPS float32 `json:"sm_fps"`

	// BufferFPS latest computed bufferFPS (non-smoothed FPS)
	BufferFPS float32 `json:"buf_fps"`

	// SmoothBitrate latest computed smoothed bits per second value
	SmoothBitrate float32 `json:"sm_br"`

	// BufferBitrate latest computed bufferBitrate (non-smoothed bitrate)
	BufferBitrate float32 `json:"buf_br"`

	// EstimatedFPS best frame per second value we offer
	EstimatedFPS int `json:"est_fps"`

	// DecoderSmoothFPS EWMA-smoothed FPS counting only decodable (complete) frames
	DecoderSmoothFPS float32 `json:"dec_sm_fps"`

	// DecoderBufferFPS buffer-window FPS counting only decodable (complete) frames
	DecoderBufferFPS float32 `json:"dec_buf_fps"`

	// EstimatedDecoderFPS best decodable frame per second value we offer
	EstimatedDecoderFPS int `json:"est_dec_fps"`

	IntervalBitrate float32 `json:"int_br"`

	IntervalFPS     float32 `json:"int_fps"`
	IntervalStartUS int64   `json:"int_start_us"`
	IntervalEndUS   int64   `json:"int_end_us"`

	FrameWidth  uint16 `json:"frame_width"`
	FrameHeight uint16 `json:"frame_height"`

	FrameSID uint8 `json:"frame_sid"`

	// FrameJitterUS EWMA frame interarrival jitter in microseconds
	FrameJitterUS float64 `json:"frame_jitter_us"`

	// PacketJitterUS RFC 3550 packet-level interarrival jitter in microseconds
	PacketJitterUS float64 `json:"packet_jitter_us"`

	// FramesComplete monotonic count of complete frames
	FramesComplete int64 `json:"frames_complete"`

	// FramesLost monotonic count of incomplete (undecodable) frames
	FramesLost int64 `json:"frames_lost"`

	// SVC scalable video coding specific measurements
	SVC SVCData `json:"svc"`

	// RTCP feedback stats (populated when RTCPTracker is present)
	RTCP RTCPData `json:"rtcp,omitzero"`

	// Sample contains the per-sample measurements
	Sample SampleData `json:"sample"`
}

type SVCData struct {
	// Layers histogram of SID x TID counts (counted by packet)
	Layers [nSpatialLayers][nTemporalLayers]int `json:"layers"`

	// MaxRecvSID highest spatial layer observed in the current sample window
	MaxRecvSID uint8 `json:"max_recv_sid"`

	// MaxRecvTID highest temporal layer observed in the current sample window
	MaxRecvTID uint8 `json:"max_recv_tid"`
}

// NewFrameStatistics creates a FrameStatistics with the given ring buffer capacity.
func NewFrameStatistics(bufferSize int) *FrameStatistics {
	return NewTunedFrameStatistics(bufferSize, tuning.Default().Receiver)
}

func NewTunedFrameStatistics(bufferSize int, r tuning.Receiver) *FrameStatistics {
	return &FrameStatistics{
		bufferSize:        bufferSize,
		packets:           make([]frameInfo, bufferSize),
		frameComplete:     make(map[uint32]bool),
		pending:           make(map[uint32]*pendingPicture),
		keyframeStartupUS: r.KeyframeRequest.StartupWait.Microseconds(),
		keyframeStallUS:   r.KeyframeRequest.StallWait.Microseconds(),
		keyframeRetryUS:   r.KeyframeRequest.RetryInterval.Microseconds(),
		inactivityUS:      r.KeyframeRequest.InactivityTimeout.Microseconds(),
		holdUS:            r.ReorderHold.Microseconds(),
		maxPending:        r.MaxPendingPictures,
	}
}

func (stats *FrameStatistics) SetOnFrameLost(fn func(nowNano int64)) {
	stats.onFrameLost = fn
}

// AcceptPacket updates the stat tracker with information about the newly arrived VP9 RTP packet.
func (stats *FrameStatistics) AcceptPacket(clientReadTime int64, seqNo uint16, rtpTimestamp uint32, nBytes int, payloadDesc *vp9.PayloadDescriptor, marker bool) {
	stats.acceptPacket(clientReadTime, seqNo, rtpTimestamp, nBytes, payloadDesc, marker, false)
}

func (stats *FrameStatistics) AcceptRecoveredPacket(clientReadTime int64, seqNo uint16, rtpTimestamp uint32, nBytes int, payloadDesc *vp9.PayloadDescriptor, marker bool) {
	stats.acceptPacket(clientReadTime, seqNo, rtpTimestamp, nBytes, payloadDesc, marker, true)
}

func (stats *FrameStatistics) AcceptBytes(clientReadTime int64, nBytes int) {
	if nBytes <= 0 {
		return
	}
	stats.addBytes(clientReadTime, nBytes)
	stats.updateInterval(clientReadTime)
}

func (stats *FrameStatistics) addBytes(clientReadTime int64, nBytes int) {
	stats.sample.TotalBytes += int64(nBytes)
	if stats.sample.FirstPacketClientReadTime == 0 {
		stats.sample.FirstPacketClientReadTime = clientReadTime
	}
	stats.sample.LastPacketClientReadTime = clientReadTime
	if stats.intervalStart == 0 && stats.intervalBytes == 0 {
		stats.intervalStart = clientReadTime
	}
	stats.intervalBytes += int64(nBytes)
}

func (stats *FrameStatistics) acceptPacket(clientReadTime int64, seqNo uint16, rtpTimestamp uint32, nBytes int, payloadDesc *vp9.PayloadDescriptor, marker, recovered bool) {
	spatialID := payloadDesc.SID
	temporalID := payloadDesc.TID

	if !recovered {
		stats.lastPacketArrival = clientReadTime
		if (payloadDesc.P == 0 && payloadDesc.DBit == 0) || (stats.hasKeyPacket && rtpTimestamp == stats.keyTimestamp) {
			stats.keyTimestamp, stats.lastKeyPacket, stats.hasKeyPacket = rtpTimestamp, clientReadTime, true
		}
	}
	stats.addBytes(clientReadTime, nBytes)

	if spatialID > maxLayerSpatialID || temporalID > maxLayerTemporalID {
		stats.skipInvalidPackets++
		stats.updateInterval(clientReadTime)
		return
	}

	if stats.pending[rtpTimestamp] == nil && stats.hasFinalizedPicture && int32(rtpTimestamp-stats.finalizedTimestamp) <= 0 {
		stats.updateInterval(clientReadTime)
		return
	}
	if !recovered && !stats.hasInOrderPacket {
		stats.keyframeDeadline = clientReadTime + stats.keyframeStartupUS
	}

	if payloadDesc.SSResolutionPresent != 0 {
		stats.updateLayerResolutions(payloadDesc)
	}

	if !recovered {
		stats.updateOrderAndJitter(clientReadTime, seqNo, rtpTimestamp)
	}

	stats.framesChanged = false
	stats.trackPicture(clientReadTime, seqNo, rtpTimestamp, payloadDesc, marker)
	stats.finalizePictures(clientReadTime, &rtpTimestamp)
	stats.requestKeyframe(clientReadTime)

	stats.updateInterval(clientReadTime)

	// --- ring buffer logic ---
	evictedPacket := stats.packets[stats.pos]

	stats.packets[stats.pos] = frameInfo{
		clientReadTime: clientReadTime,
		rtpTimestamp:   rtpTimestamp,
		seqNo:          seqNo,
		nBytes:         nBytes,
		bufferFPS:      float32(0),
		bufferBitrate:  float32(0),
		spatialID:      spatialID,
		temporalID:     temporalID,
	}

	if stats.len < stats.bufferSize {
		stats.bufferGrowthPhase()
		return
	}

	stats.layers[evictedPacket.spatialID][evictedPacket.temporalID]--
	stats.layers[spatialID][temporalID]++

	stats.rtpTimestamps[evictedPacket.rtpTimestamp]--
	if stats.rtpTimestamps[evictedPacket.rtpTimestamp] == 0 {
		delete(stats.rtpTimestamps, evictedPacket.rtpTimestamp)
		stats.uniqueRtpTimestamps--

		// evict frame completeness and update decoder frame count
		if complete, ok := stats.frameComplete[evictedPacket.rtpTimestamp]; ok {
			if complete {
				stats.uniqueCompleteFrames--
			}
			if evictedPacket.rtpTimestamp != rtpTimestamp {
				delete(stats.frameComplete, evictedPacket.rtpTimestamp)
			}
		}
	}

	stats.sumBytes -= int64(evictedPacket.nBytes)
	stats.sumBytes += int64(nBytes)

	_, frameExists := stats.rtpTimestamps[stats.packets[stats.pos].rtpTimestamp]
	stats.rtpTimestamps[stats.packets[stats.pos].rtpTimestamp]++

	if !frameExists {
		stats.uniqueRtpTimestamps++

		// if frame was already finalized, count it for decoder FPS
		if complete, ok := stats.frameComplete[rtpTimestamp]; ok && complete {
			stats.uniqueCompleteFrames++
		}
	}

	elapsedUS := stats.packets[stats.pos].clientReadTime - stats.packets[(stats.pos+1)%stats.bufferSize].clientReadTime
	if elapsedUS <= 0 {
		elapsedUS = 1
	}

	// TODO: only latest bufferFPS and bufferBitrate is needed, uses extra memory in frameInfo
	bufferFPS := float32(stats.uniqueRtpTimestamps) / (float32(elapsedUS) / float32(1_000_000))
	stats.packets[stats.pos].bufferFPS = bufferFPS
	bufferBitrate := float32(stats.sumBytes*8) / (float32(elapsedUS) / float32(1_000_000))
	stats.packets[stats.pos].bufferBitrate = bufferBitrate

	decoderBufferFPS := float32(stats.uniqueCompleteFrames) / (float32(elapsedUS) / float32(1_000_000))
	stats.latestDecoderBufferFPS = decoderBufferFPS

	if !frameExists {
		stats.latestSmoothFPS = fpsEWMAAlpha*stats.latestSmoothFPS + (1.0-fpsEWMAAlpha)*bufferFPS
		stats.latestSmoothDecoderFPS = fpsEWMAAlpha*stats.latestSmoothDecoderFPS + (1.0-fpsEWMAAlpha)*decoderBufferFPS
	}

	stats.latestSmoothBitrate = bitrateEWMAAlpha*stats.latestSmoothBitrate + (1.0-bitrateEWMAAlpha)*bufferBitrate

	stats.pos = (stats.pos + 1) % stats.bufferSize
}

func (stats *FrameStatistics) Tick(nowUS int64) {
	if !stats.hasInOrderPacket {
		return
	}
	stats.finalizePictures(nowUS, nil)
	stats.requestKeyframe(nowUS)
	for nowUS-stats.intervalStart >= DefaultIntervalUS {
		stats.updateInterval(stats.intervalStart + DefaultIntervalUS)
	}
}

func (stats *FrameStatistics) requestKeyframe(nowUS int64) {
	if !stats.hasInOrderPacket || nowUS < stats.keyframeDeadline {
		return
	}
	period := stats.keyframeStallUS
	if stats.framesComplete == 0 {
		period = stats.keyframeRetryUS
	}
	if period > 0 {
		stats.keyframeDeadline += ((nowUS-stats.keyframeDeadline)/period + 1) * period
	} else {
		stats.keyframeDeadline = nowUS
	}
	if stats.onFrameLost == nil || nowUS-stats.lastPacketArrival >= stats.inactivityUS {
		return
	}
	if stats.hasKeyPacket && nowUS-stats.lastKeyPacket < stats.keyframeStartupUS {
		return
	}
	stats.onFrameLost(nowUS * 1000)
}

func (stats *FrameStatistics) updateLayerResolutions(payloadDesc *vp9.PayloadDescriptor) {
	n := int(payloadDesc.SSNumLayers)
	if n > vp9.MaxSSLayers {
		n = vp9.MaxSSLayers
	}
	for i := 0; i < n; i++ {
		stats.layerWidth[i] = payloadDesc.SSWidths[i]
		stats.layerHeight[i] = payloadDesc.SSHeights[i]
	}
	for i := n; i < vp9.MaxSSLayers; i++ {
		stats.layerWidth[i] = 0
		stats.layerHeight[i] = 0
	}
}

func (stats *FrameStatistics) updateOrderAndJitter(arrivalUS int64, seqNo uint16, rtpTimestamp uint32) (inOrder bool) {
	if !stats.hasInOrderPacket {
		stats.hasInOrderPacket = true
		stats.recvSeqMax = int64(seqNo)
		stats.inOrderPackets = 1
		stats.lastInOrderArrival = arrivalUS
		stats.lastInOrderRTPTimestamp = rtpTimestamp
		return true
	}

	delta := int16(seqNo - uint16(stats.recvSeqMax))
	if delta <= 0 {
		return false
	}
	stats.recvSeqMax += int64(delta)
	stats.inOrderPackets++

	dR := float64(arrivalUS - stats.lastInOrderArrival)
	tsDiff := int32(rtpTimestamp - stats.lastInOrderRTPTimestamp)
	dS := float64(tsDiff) * 1_000_000.0 / float64(rtpClockRate)
	d := dR - dS

	if d < jitterMaxDiffUS && d > -jitterMaxDiffUS {
		absD := math.Abs(d)
		stats.packetJitterUS += (absD - stats.packetJitterUS) * frameJitterGain
	}
	if rtpTimestamp != stats.lastInOrderRTPTimestamp && stats.inOrderPackets > 1 {
		// Chromium rounds arrival deltas to RTP ticks and keeps jitter in Q4;
		// the report discards the fractional tick bits.
		receiveDiffRTP := uint32(((arrivalUS-stats.lastInOrderArrival)*int64(rtpClockRate) + 500_000) / 1_000_000)
		diff := int32(receiveDiffRTP - (rtpTimestamp - stats.lastInOrderRTPTimestamp))
		if diff < 5*rtpClockRate && diff > -5*rtpClockRate {
			if diff < 0 {
				diff = -diff
			}
			stats.frameJitterQ4 += ((diff << 4) - stats.frameJitterQ4 + 8) >> 4
		}
	}

	stats.lastInOrderArrival = arrivalUS
	stats.lastInOrderRTPTimestamp = rtpTimestamp
	return true
}

func (stats *FrameStatistics) updateInterval(clientReadTime int64) {
	elapsedUS := clientReadTime - stats.intervalStart
	if elapsedUS < DefaultIntervalUS || elapsedUS <= 0 {
		return
	}
	seconds := float64(elapsedUS) / 1_000_000.0
	stats.lastIntervalBitrate = float32(float64(stats.intervalBytes*8) / seconds)
	stats.lastIntervalFPS = float32(float64(stats.intervalFrames) / seconds)
	stats.lastIntervalStartUS = stats.intervalStart
	stats.lastIntervalEndUS = clientReadTime
	stats.intervalStart = clientReadTime
	stats.intervalBytes = 0
	stats.intervalFrames = 0
}

func (stats *FrameStatistics) trackPicture(clientReadTime int64, seqNo uint16, rtpTimestamp uint32, desc *vp9.PayloadDescriptor, marker bool) {
	picture := stats.pending[rtpTimestamp]
	mask := uint16(127)
	if desc.M != 0 {
		mask = 32767
	}
	if picture == nil {
		picture = &pendingPicture{rtpTimestamp: rtpTimestamp, firstSeq: seqNo, lastSeq: seqNo, tid: desc.TID,
			flexible: desc.F != 0, hasPictureID: desc.I != 0, pictureID: desc.PictureID, pictureMask: mask,
			widths: stats.layerWidth, heights: stats.layerHeight}
		stats.pending[rtpTimestamp] = picture
		index := len(stats.pendingOrder)
		for index > 0 && int32(rtpTimestamp-stats.pendingOrder[index-1]) < 0 {
			index--
		}
		stats.pendingOrder = append(stats.pendingOrder, 0)
		copy(stats.pendingOrder[index+1:], stats.pendingOrder[index:])
		stats.pendingOrder[index] = rtpTimestamp
	}
	if desc.SSResolutionPresent != 0 {
		picture.widths, picture.heights = stats.layerWidth, stats.layerHeight
	}
	if picture.flexible && (desc.I == 0 || desc.F == 0 || desc.PictureID != picture.pictureID || mask != picture.pictureMask) {
		picture.invalidRefs = true
	}
	picture.lastArrival = clientReadTime
	if int16(seqNo-picture.lastSeq) > 0 {
		picture.lastSeq = seqNo
	}
	if int16(seqNo-picture.firstSeq) < 0 {
		picture.firstSeq = seqNo
	}
	if desc.L != 0 {
		picture.tid = desc.TID
		if desc.F == 0 {
			picture.hasTL0, picture.tl0 = true, desc.TL0PicIdx
		}
	}
	if desc.SID > picture.maxSID {
		picture.maxSID = desc.SID
	}
	layer := &picture.layers[desc.SID]
	if !layer.received.add(seqNo) {
		return
	}
	wasAssembled := layer.assembled()
	stats.framesChanged = wasAssembled && marker && !layer.marker
	layer.marker = layer.marker || marker
	if desc.B != 0 {
		layer.beginSeq = seqNo
		layer.hasBegin = true
		layer.predicted = desc.P != 0
		layer.interLayer = desc.DBit != 0
		layer.numRefs, layer.refs = desc.NumRefs, desc.PDiff
	}
	if desc.E != 0 {
		layer.endSeq = seqNo
		layer.hasEnd = true
	}
	if wasAssembled || !layer.assembled() {
		return
	}
	stats.framesChanged = true
	if !stats.hasAssembledFrame {
		stats.hasAssembledFrame = true
		if (layer.predicted || layer.interLayer) && stats.onFrameLost != nil {
			stats.onFrameLost(clientReadTime * 1000)
		}
	}
}

func (layer *pendingLayer) assembled() bool {
	return layer.hasBegin && layer.hasEnd && layer.received.len() == int(uint16(layer.endSeq-layer.beginSeq))+1
}

func (picture *pendingPicture) frames() (present uint8, top int) {
	for i := 0; i <= int(picture.maxSID); i++ {
		layer := &picture.layers[i]
		if !layer.assembled() {
			continue
		}
		present |= 1 << uint(i)
		if layer.marker {
			return present, i
		}
	}
	return present, -1
}

func (stats *FrameStatistics) evaluate(picture *pendingPicture) (int, uint8) {
	present, top := picture.frames()
	var (
		refReady uint8
		refState int
		id       int64
		reset    bool
	)
	if !picture.flexible {
		refReady, refState = stats.nonFlexibleReference(picture)
	} else if picture.invalidRefs || !picture.hasPictureID {
		return pictureDead, 0
	} else {
		id, reset = stats.flexibleID(picture)
	}
	waiting, dead := top < 0, false
	for i := 0; i < vp9.MaxSSLayers && present>>uint(i) != 0; i++ {
		if present&(1<<uint(i)) == 0 {
			continue
		}
		layer := &picture.layers[i]
		if layer.interLayer {
			if i == 0 {
				dead = true
			} else if present&(1<<uint(i-1)) == 0 {
				waiting = true
			}
		}
		if !layer.predicted {
			continue
		}
		if !picture.flexible {
			switch {
			case refState == pictureWaiting:
				waiting = true
			case refState == pictureDead || refReady&(1<<uint(i)) == 0:
				dead = true
			}
			continue
		}
		if reset || layer.numRefs == 0 || layer.numRefs > 3 {
			dead = true
			continue
		}
		for j, diff := range layer.refs[:layer.numRefs] {
			duplicate := diff == 0
			for _, previous := range layer.refs[:j] {
				duplicate = duplicate || previous == diff
			}
			refID := id - int64(diff)
			ref := stats.flexHistory[uint64(refID)&127]
			switch {
			case duplicate:
				dead = true
			case refID > stats.flexID:
				waiting = true
			case ref.id != refID || ref.ready&(1<<uint(i)) == 0:
				dead = true
			}
		}
	}
	switch {
	case dead:
		return pictureDead, 0
	case waiting:
		return pictureWaiting, 0
	}
	return pictureDecodable, present
}

func (stats *FrameStatistics) nonFlexibleReference(picture *pendingPicture) (uint8, int) {
	if picture.hasTL0 && picture.tid <= 1 {
		if !stats.hasTL0 {
			return 0, pictureDead
		}
		expected := stats.lastTL0
		if picture.tid == 0 {
			expected++
		}
		switch diff := int8(picture.tl0 - expected); {
		case diff == 0:
			return stats.tl0Ready, pictureDecodable
		case diff > 0:
			return 0, pictureWaiting
		}
		return 0, pictureDead
	}
	if picture.hasTL0 && stats.hasTL0 && picture.tl0 != stats.lastTL0 {
		if int8(picture.tl0-stats.lastTL0) > 0 {
			return 0, pictureWaiting
		}
		return 0, pictureDead
	}
	if !stats.hasFinalizedPicture {
		return 0, pictureDead
	}
	gap := picture.firstSeq != stats.nextSeq
	if picture.hasPictureID && stats.hasPrevPID && picture.pictureMask == stats.prevPIDMask {
		gap = (picture.pictureID-stats.prevPID)&picture.pictureMask != 1
	}
	if gap {
		return 0, pictureWaiting
	}
	return stats.prevReady, pictureDecodable
}

func (stats *FrameStatistics) flexibleID(picture *pendingPicture) (int64, bool) {
	delta := (picture.pictureID - (stats.flexRawID & picture.pictureMask)) & picture.pictureMask
	reset := !stats.hasFlexID || delta == 0 || picture.invalidRefs || !picture.hasPictureID
	if reset {
		return int64(picture.pictureID), true
	}
	return stats.flexID + int64(delta), false
}

func (stats *FrameStatistics) laterDecodable(head *pendingPicture, incomingTimestamp *uint32) int {
	if stats.blocked && stats.blockedHead == head.rtpTimestamp {
		if incomingTimestamp == nil || *incomingTimestamp == head.rtpTimestamp || !stats.framesChanged {
			return 0
		}
		if state, _ := stats.evaluate(stats.pending[*incomingTimestamp]); state != pictureDecodable {
			return 0
		}
	}
	for i, timestamp := range stats.pendingOrder[1:] {
		if state, _ := stats.evaluate(stats.pending[timestamp]); state == pictureDecodable {
			return i + 1
		}
	}
	stats.blocked, stats.blockedHead = true, head.rtpTimestamp
	return 0
}

func (stats *FrameStatistics) finalizePictures(now int64, incomingTimestamp *uint32) {
	for len(stats.pendingOrder) > 0 {
		picture := stats.pending[stats.pendingOrder[0]]
		state, ready := pictureWaiting, uint8(0)
		if !stats.blocked || stats.blockedHead != picture.rtpTimestamp || (incomingTimestamp != nil && *incomingTimestamp == picture.rtpTimestamp) {
			state, ready = stats.evaluate(picture)
		}
		if state == pictureWaiting && len(stats.pendingOrder) <= stats.maxPending && (stats.holdUS == 0 || now-picture.lastArrival < stats.holdUS) {
			later := stats.laterDecodable(picture, incomingTimestamp)
			if later == 0 {
				return
			}
			for ; later > 0; later-- {
				stats.finalize(now, stats.pending[stats.pendingOrder[0]], 0, incomingTimestamp)
			}
			continue
		}
		stats.finalize(now, picture, ready, incomingTimestamp)
	}
}

func (stats *FrameStatistics) finalize(now int64, picture *pendingPicture, ready uint8, incomingTimestamp *uint32) {
	if picture.flexible {
		id, reset := stats.flexibleID(picture)
		if reset {
			stats.flexHistory = [128]referencePicture{}
		}
		stats.flexID, stats.flexRawID = id, picture.pictureID
		stats.hasFlexID = !picture.invalidRefs && picture.hasPictureID
		stats.flexHistory[uint64(id)&127] = referencePicture{id: id, ready: ready}
		stats.hasTL0 = false
	} else {
		stats.hasFlexID = false
		if picture.hasTL0 && picture.tid == 0 {
			stats.hasTL0, stats.lastTL0, stats.tl0Ready = true, picture.tl0, ready
		}
	}
	stats.prevReady = ready
	stats.prevPID, stats.prevPIDMask, stats.hasPrevPID = picture.pictureID, picture.pictureMask, picture.hasPictureID

	decodable := ready != 0
	if !stats.initialized || stats.rtpTimestamps[picture.rtpTimestamp] > 0 || (incomingTimestamp != nil && picture.rtpTimestamp == *incomingTimestamp) {
		stats.frameComplete[picture.rtpTimestamp] = decodable
	}
	if decodable {
		sid := bits.Len8(ready) - 1
		stats.framesComplete++
		stats.intervalFrames++
		stats.keyframeDeadline = now + stats.keyframeStallUS
		stats.lastFrameSID = uint8(sid)
		stats.frameWidth = picture.widths[sid]
		stats.frameHeight = picture.heights[sid]
		if stats.initialized && stats.rtpTimestamps[picture.rtpTimestamp] > 0 {
			stats.uniqueCompleteFrames++
		}
	} else {
		stats.framesLost++
	}
	stats.finalizedTimestamp, stats.hasFinalizedPicture = picture.rtpTimestamp, true
	stats.nextSeq = picture.lastSeq + 1
	stats.blocked = false
	delete(stats.pending, picture.rtpTimestamp)
	copy(stats.pendingOrder, stats.pendingOrder[1:])
	stats.pendingOrder = stats.pendingOrder[:len(stats.pendingOrder)-1]
}

func (stats *FrameStatistics) bufferGrowthPhase() {
	stats.pos++
	stats.len++
	if stats.len == stats.bufferSize { // stats initialization
		stats.initBufferStats()
	}
}

func (stats *FrameStatistics) initBufferStats() {
	stats.rtpTimestamps = make(map[uint32]int) // TODO reuse map

	for i := 0; i < stats.bufferSize; i++ {
		stats.layers[stats.packets[i].spatialID][stats.packets[i].temporalID]++
		if _, frameExists := stats.rtpTimestamps[stats.packets[i].rtpTimestamp]; !frameExists {
			stats.uniqueRtpTimestamps++
		}
		stats.rtpTimestamps[stats.packets[i].rtpTimestamp]++
		stats.sumBytes += int64(stats.packets[i].nBytes)
	}

	// count complete frames in the buffer
	stats.uniqueCompleteFrames = 0
	for ts := range stats.rtpTimestamps {
		if complete, ok := stats.frameComplete[ts]; ok && complete {
			stats.uniqueCompleteFrames++
		}
	}

	elapsedUS := stats.packets[stats.bufferSize-1].clientReadTime - stats.packets[0].clientReadTime
	if elapsedUS <= 0 {
		elapsedUS = 1
	}

	bufferFPS := float32(stats.uniqueRtpTimestamps) / (float32(elapsedUS) / float32(1_000_000))
	stats.latestSmoothFPS = bufferFPS

	bufferBitrate := float32(stats.sumBytes*8) / (float32(elapsedUS) / float32(1_000_000))
	stats.latestSmoothBitrate = bufferBitrate

	decoderBufferFPS := float32(stats.uniqueCompleteFrames) / (float32(elapsedUS) / float32(1_000_000))
	stats.latestDecoderBufferFPS = decoderBufferFPS
	stats.latestSmoothDecoderFPS = decoderBufferFPS

	for i := 0; i < stats.bufferSize; i++ {
		stats.packets[i].bufferFPS = bufferFPS
		stats.packets[i].bufferBitrate = bufferBitrate
	}

	stats.pos = 0
	stats.initialized = true
}

// TakeSample copies the histogram and current FPS into sample (or copies zero's if sample is too small)
func (stats *FrameStatistics) TakeSample(sample *VideoQualitySample) {
	if stats.len < stats.bufferSize {
		*sample = VideoQualitySample{
			SequenceNo: stats.sampleSequenceNo,
			Sample:     stats.sample,
		}
		stats.fillBufferIndependent(sample)
		return
	}

	sample.SequenceNo = stats.sampleSequenceNo
	sample.Sample = stats.sample

	var maxSID, maxTID uint8
	for sid := range nSpatialLayers {
		for tid := range nTemporalLayers {
			sample.SVC.Layers[sid][tid] = stats.layers[sid][tid]
			if stats.layers[sid][tid] > 0 {
				if uint8(sid) > maxSID {
					maxSID = uint8(sid)
				}
				if uint8(tid) > maxTID {
					maxTID = uint8(tid)
				}
			}
		}
	}
	sample.SVC.MaxRecvSID = maxSID
	sample.SVC.MaxRecvTID = maxTID

	// use stats.pos-1 because stats.pos points to the next eviction (eldest member)
	lastPos := stats.pos - 1
	if lastPos < 0 {
		lastPos = stats.bufferSize - 1
	}
	sample.SmoothFPS = stats.latestSmoothFPS
	sample.BufferFPS = stats.packets[lastPos].bufferFPS
	sample.SmoothBitrate = stats.latestSmoothBitrate
	sample.BufferBitrate = stats.packets[lastPos].bufferBitrate

	sample.EstimatedFPS = int(math.Ceil(float64(sample.SmoothFPS))) - 2 /* we overcount the first and last frames */

	// decoder FPS (complete frames only)
	sample.DecoderSmoothFPS = stats.latestSmoothDecoderFPS
	sample.DecoderBufferFPS = stats.latestDecoderBufferFPS
	sample.EstimatedDecoderFPS = int(math.Ceil(float64(sample.DecoderSmoothFPS))) - 2

	stats.fillBufferIndependent(sample)
}

func (stats *FrameStatistics) fillBufferIndependent(sample *VideoQualitySample) {
	// jitter
	sample.FrameJitterUS = float64(uint32(stats.frameJitterQ4>>4)/(rtpClockRate/1000)) * 1000
	sample.PacketJitterUS = stats.packetJitterUS

	// frame counts
	sample.FramesComplete = stats.framesComplete
	sample.FramesLost = stats.framesLost

	sample.IntervalBitrate = stats.lastIntervalBitrate
	sample.IntervalFPS = stats.lastIntervalFPS
	sample.IntervalStartUS = stats.lastIntervalStartUS
	sample.IntervalEndUS = stats.lastIntervalEndUS

	sample.FrameWidth = stats.frameWidth
	sample.FrameHeight = stats.frameHeight
	sample.FrameSID = stats.lastFrameSID
}

// EndSample must be called if your data in TakeSample was successfully published,
// otherwise don't call this and let the sample grow automatically
func (stats *FrameStatistics) EndSample() {
	stats.sample = SampleData{}
	stats.sampleSequenceNo++
}

func (stats *FrameStatistics) Initialized() bool {
	return stats.initialized
}

// String formats the video quality sample for debug purposes
func (sample *VideoQualitySample) String() string {
	b, _ := json.Marshal(sample)
	return fmt.Sprintf("vp9.VideoQualitySample[%s]", string(b))
}

// Mbps returns the smooth bitrate formatted as megabits per second, e.g. "1.23 Mbps"
func (sample *VideoQualitySample) Mbps() string {
	return fmt.Sprintf("%0.2f Mbps", sample.SmoothBitrate/1_000_000)
}
