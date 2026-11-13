package gcc

import (
	"encoding/binary"
	"errors"
	"math"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/rtcbench/rtcbench/pkg/tuning"
)

const (
	ntpUnixEpochOffsetSeconds = 2_208_988_800 // NTP starts in 1900; Unix starts in 1970.
	compactNTPFractionBits    = 16
	compactNTPTicksPerSecond  = 1 << compactNTPFractionBits
)

func compactNTP(now time.Time) uint32 {
	// RTCP LSR stores NTP's middle 32 bits: 16 seconds bits and 16 fractional
	// bits, wrapping every 65536 s. DLSR uses the same 1/65536 s units for a delay
	// (RFC 3550, section 6.4.1).
	seconds := uint64(now.Unix() + ntpUnixEpochOffsetSeconds)
	fraction := uint64(now.Nanosecond()) * compactNTPTicksPerSecond / uint64(time.Second)
	return uint32(seconds<<compactNTPFractionBits | fraction)
}

type sentPacket struct {
	sent       time.Time
	size       int
	reported   bool
	lossWindow uint64
}

type ratePoint struct {
	at    int64
	bytes int
}

type BandwidthEstimator struct {
	repairGate      chan struct{}
	paceTime        time.Time
	paceDebt        float64
	done            chan struct{}
	nextTransport   uint16
	localSSRCs      map[uint32]bool
	mu              sync.Mutex
	now             func() time.Time
	epoch           time.Time
	target, maximum float64
	rembLimit       float64
	history         map[uint16]sentPacket
	closed          bool
	onChange        func(int)
	refTime         int64
	hasRef          bool
	delayEstimator
	state                      string
	lastControl, lastDecrease  time.Time
	capacity                   float64
	normalSince                time.Time
	rtt                        time.Duration
	hasRTT                     bool
	lastAck                    time.Time
	lastAckArrival             int64
	received, sent             []ratePoint
	throughput, sentRate, loss float64
	lossReceived, lossTotal    int
	lossStart                  time.Time
	lossWindow                 uint64
	pad                        func(bytes int) int
	padding                    *Padding
	repaired                   int
	mediaBytes, repairBytes    int64
	cfg                        tuning.WebRTC
	minimum                    float64
	windowUS                   int64
}

type paddingKey struct{}

func NewBandwidthEstimator(initial, maximum int) (*BandwidthEstimator, error) {
	return NewTunedBandwidthEstimator(nil, initial, maximum)
}

func NewTunedBandwidthEstimator(t *tuning.WebRTC, initial, maximum int) (*BandwidthEstimator, error) {
	cfg := *tuning.OrDefault(t)
	minimum := cfg.BandwidthEstimation.MinBitrateKbps * 1000
	if maximum < minimum || initial <= 0 {
		return nil, errors.New("invalid bandwidth estimator bounds")
	}
	now := time.Now()
	return &BandwidthEstimator{
		now:            time.Now,
		epoch:          now,
		target:         float64(max(minimum, min(initial, maximum))),
		maximum:        float64(maximum),
		history:        make(map[uint16]sentPacket),
		done:           make(chan struct{}),
		repairGate:     make(chan struct{}, 1),
		delayEstimator: newDelayEstimator(cfg.BandwidthEstimation),
		state:          "hold",
		rtt:            cfg.BandwidthEstimation.InitialRTT,
		cfg:            cfg,
		minimum:        float64(minimum),
		windowUS:       cfg.BandwidthEstimation.ThroughputWindow.Microseconds(),
	}, nil
}

func (e *BandwidthEstimator) AddStream(info *interceptor.StreamInfo, writer interceptor.RTPWriter) interceptor.RTPWriter {
	e.mu.Lock()
	if e.localSSRCs == nil {
		e.localSSRCs = make(map[uint32]bool)
	}
	e.localSSRCs[info.SSRC] = true
	if info.SSRCRetransmission != 0 {
		e.localSSRCs[info.SSRCRetransmission] = true
	}
	e.mu.Unlock()
	type mediaPacket struct {
		sequence       uint16
		timestamp      uint32
		valid, pending bool
		lastRepair     time.Time
	}
	mediaHistory := make([]mediaPacket, 1024)
	var nextRTX uint16
	var hasRTX bool
	var extID uint8
	for _, ext := range info.RTPHeaderExtensions {
		if ext.URI == sdp.TransportCCURI {
			extID = uint8(ext.ID)
			break
		}
	}
	var large *rtp.Packet
	var write interceptor.RTPWriterFunc
	write = func(header *rtp.Header, payload []byte, attrs interceptor.Attributes) (int, error) {
		copy := header.Clone()
		header = &copy
		if extID != 0 {
			if err := header.SetExtension(extID, []byte{0, 0}); err != nil {
				return 0, err
			}
		}
		e.mu.Lock()
		padding := attrs[paddingKey{}] != nil
		rtx := info.SSRCRetransmission != 0 && header.SSRC == info.SSRCRetransmission
		originalSequence := header.SequenceNumber
		if rtx && len(payload) >= 2 {
			originalSequence = binary.BigEndian.Uint16(payload[:2])
		}
		original := mediaHistory[int(originalSequence)%len(mediaHistory)]
		knownOriginal := original.valid && original.sequence == originalSequence && original.timestamp == header.Timestamp
		repair := !padding && (rtx || (header.SSRC == info.SSRC && knownOriginal))
		if repair {
			if knownOriginal {
				if original.pending || (!original.lastRepair.IsZero() && e.now().Sub(original.lastRepair) < e.rtt+e.cfg.Retransmission.ResendRTTMargin) {
					e.mu.Unlock()
					return header.MarshalSize() + len(payload), nil
				}
				mediaHistory[int(originalSequence)%len(mediaHistory)].pending = true
				defer func() {
					e.mu.Lock()
					p := &mediaHistory[int(originalSequence)%len(mediaHistory)]
					if p.sequence == originalSequence && p.timestamp == header.Timestamp {
						p.pending = false
					}
					e.mu.Unlock()
				}()
			}
			e.mu.Unlock()
			select {
			case e.repairGate <- struct{}{}:
				defer func() { <-e.repairGate }()
			case <-e.done:
				return 0, errors.New("bandwidth estimator closed")
			}
			e.mu.Lock()
		}
		if e.closed {
			e.mu.Unlock()
			return 0, errors.New("bandwidth estimator closed")
		}
		now := e.now()
		size := header.MarshalSize() + len(payload) + int(header.PaddingSize)
		for {
			now = e.now()
			// Chromium defaults to 1.1 pacing for video with send-side TWCC.
			rate := e.cfg.Pacing.Factor * max(e.target, e.minimum)
			if !e.paceTime.IsZero() {
				e.paceDebt = max(0, e.paceDebt-now.Sub(e.paceTime).Seconds()*rate/8)
			}
			e.paceTime = now
			wait := time.Duration(e.paceDebt * 8 * float64(time.Second) / rate)
			burst := min(e.cfg.Pacing.BurstInterval, time.Duration(float64(e.cfg.Pacing.MaxBurstBytes)*8*float64(time.Second)/rate))
			if !repair || wait <= burst {
				e.paceDebt = min(e.paceDebt+float64(size), e.cfg.Pacing.MaxDebt.Seconds()*rate/8)
				break
			}
			e.mu.Unlock()
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-e.done:
				timer.Stop()
				return 0, errors.New("bandwidth estimator closed")
			}
			e.mu.Lock()
			if e.closed {
				e.mu.Unlock()
				return 0, errors.New("bandwidth estimator closed")
			}
		}
		if rtx {
			if !hasRTX {
				nextRTX = header.SequenceNumber
				hasRTX = true
			}
			header.SequenceNumber = nextRTX
			nextRTX++
		}

		if raw := header.GetExtension(extID); extID != 0 && len(raw) == 2 {
			seq := e.nextTransport
			e.nextTransport++
			binary.BigEndian.PutUint16(raw, seq)
			size := header.MarshalSize() + len(payload) + int(header.PaddingSize)
			packet := sentPacket{sent: now, size: size}
			e.history[seq] = packet
		}
		e.mu.Unlock()
		n, err := writer.Write(header, payload, attrs)
		e.mu.Lock()
		defer e.mu.Unlock()
		if err != nil || n == 0 {
			if raw := header.GetExtension(extID); extID != 0 && len(raw) == 2 {
				delete(e.history, binary.BigEndian.Uint16(raw))
			}
			return n, err
		}
		if !repair && !padding && !header.Padding {
			mediaHistory[int(header.SequenceNumber)%len(mediaHistory)] = mediaPacket{sequence: header.SequenceNumber, timestamp: header.Timestamp, valid: true}
			// Chromium's kRecentLargePacket: replace when not 100 bytes smaller, or older than 2^13 packets.
			replace := large == nil || len(payload)+100 > len(large.Payload)
			if !replace {
				d := header.SequenceNumber - (large.SequenceNumber + 1<<13)
				replace = d != 0 && d < 0x8000
			}
			if replace {
				large = &rtp.Packet{Header: header.Clone(), Payload: append([]byte(nil), payload...)}
			}
		}
		if extID != 0 {
			at := e.now().Sub(e.epoch).Microseconds()
			e.sent = append(e.sent, ratePoint{at, size})
			e.sent, e.sentRate = windowRate(e.sent, at, e.windowUS)
		}
		if repair {
			e.repaired += size
			e.repairBytes += int64(size)
		} else if !padding && !header.Padding {
			e.mediaBytes += int64(size)
		}
		if repair && knownOriginal {
			p := &mediaHistory[int(originalSequence)%len(mediaHistory)]
			if p.sequence == originalSequence && p.timestamp == header.Timestamp {
				p.lastRepair = now
			}
		}
		return n, err
	}
	if info.SSRCRetransmission != 0 && extID != 0 {
		e.mu.Lock()
		e.pad = func(bytes int) int {
			e.mu.Lock()
			if large == nil {
				e.mu.Unlock()
				return 0
			}
			packets := paddingPackets(large, info.SSRCRetransmission, info.PayloadTypeRetransmission, bytes, e.cfg.Padding)
			e.mu.Unlock()
			sent := 0
			for _, p := range packets {
				if n, err := write(&p.Header, p.Payload, interceptor.Attributes{paddingKey{}: true}); err != nil || n == 0 {
					break
				}
				sent += p.Header.MarshalSize() + len(p.Payload) + int(p.Header.PaddingSize)
			}
			return sent
		}
		padding := e.padding
		e.mu.Unlock()
		if padding != nil {
			padding.set(e)
		}
	}
	return write
}

// paddingPackets follows Chromium's RTPSender::GeneratePadding for video with RTX: copies of the most
// recent large media packet while at least 50 bytes are wanted and the overshoot stays within 3x,
// then full 224-byte padding-only packets (rtp_sender.cc kMaxPaddingLength)
func paddingPackets(large *rtp.Packet, ssrc uint32, payloadType uint8, target int, t tuning.Padding) []*rtp.Packet {
	var packets []*rtp.Packet
	left := target
	overshoot := int((t.MaxPaddingSizeFactor-1)*float64(target) + .5)
	for left >= t.MinPayloadPaddingBytes && len(large.Payload)+2 <= overshoot+left {
		header := large.Header.Clone()
		header.SSRC, header.PayloadType = ssrc, payloadType
		payload := make([]byte, 2+len(large.Payload))
		binary.BigEndian.PutUint16(payload, large.SequenceNumber)
		copy(payload[2:], large.Payload)
		packets = append(packets, &rtp.Packet{Header: header, Payload: payload})
		left -= min(left, len(payload))
	}
	for left > 0 {
		header := large.Header.Clone()
		header.SSRC, header.PayloadType, header.Marker = ssrc, payloadType, false
		header.Padding, header.PaddingSize = true, byte(t.PaddingPacketBytes)
		packets = append(packets, &rtp.Packet{Header: header})
		left -= min(left, t.PaddingPacketBytes)
	}
	return packets
}

// Pad sends about bytes of padding now on the RTX SSRC, as Chromium's
// RTPSender::GeneratePadding would, less the retransmissions sent since the last
// call, and returns the bytes of both.
func (e *BandwidthEstimator) Pad(bytes int) int {
	e.mu.Lock()
	pad, repaired := e.pad, e.repaired
	e.repaired = 0
	e.mu.Unlock()
	// Retransmissions spend the padding budget too (pacing_controller.cc UpdatePaddingBudgetWithSentData).
	if pad == nil || bytes <= repaired {
		return repaired
	}
	return repaired + pad(bytes-repaired)
}

func (e *BandwidthEstimator) SendCounts() (media, repair int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.mediaBytes, e.repairBytes
}

func (e *BandwidthEstimator) PadThrough(p *Padding) {
	e.mu.Lock()
	e.padding = p
	e.mu.Unlock()
}

type Padding struct {
	estimator atomic.Pointer[BandwidthEstimator]
}

func (p *Padding) set(e *BandwidthEstimator) { p.estimator.Store(e) }

func (p *Padding) SendCounts() (media, repair int64) {
	if e := p.estimator.Load(); e != nil {
		return e.SendCounts()
	}
	return 0, 0
}

func (p *Padding) Pad(bytes int) int {
	if e := p.estimator.Load(); e != nil {
		return e.Pad(bytes)
	}
	return 0
}

func (e *BandwidthEstimator) WriteRTCP(packets []rtcp.Packet, _ interceptor.Attributes) error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return errors.New("bandwidth estimator closed")
	}
	now := e.now()
	for seq, packet := range e.history {
		if now.Sub(packet.sent) > e.cfg.BandwidthEstimation.FeedbackHistory {
			delete(e.history, seq)
		}
	}
	before := int(e.target)
	for _, packet := range packets {
		if rr, ok := packet.(*rtcp.ReceiverReport); ok {
			ntp := compactNTP(now)
			for _, report := range rr.Reports {
				if elapsed := int32(ntp - report.LastSenderReport - report.Delay); e.localSSRCs[report.SSRC] && report.LastSenderReport != 0 && elapsed > 0 {
					e.rtt = time.Duration(elapsed) * time.Second / compactNTPTicksPerSecond
					e.hasRTT = true
				}
			}
		}
		if remb, ok := packet.(*rtcp.ReceiverEstimatedMaximumBitrate); ok {
			limit := float64(remb.Bitrate)
			if limit > 0 && !math.IsNaN(limit) && !math.IsInf(limit, 0) {
				e.rembLimit = limit
				if !e.hasRef {
					e.target = limit
				}
			}
			continue
		}
		feedback, ok := packet.(*rtcp.TransportLayerCC)
		if !ok {
			continue
		}
		if err := e.feedback(now, feedback); err != nil {
			e.mu.Unlock()
			return err
		}
	}
	e.update(now)
	e.target = min(max(e.target, e.minimum), e.maximum)
	if e.rembLimit > 0 {
		e.target = min(e.target, e.rembLimit)
	}
	after, callback := int(e.target), e.onChange
	e.mu.Unlock()
	if after != before && callback != nil {
		callback(after)
	}
	return nil
}

func (e *BandwidthEstimator) feedback(now time.Time, fb *rtcp.TransportLayerCC) error {
	statuses := make([]uint16, 0, int(fb.PacketStatusCount))
	for _, chunk := range fb.PacketChunks {
		switch chunk := chunk.(type) {
		case *rtcp.RunLengthChunk:
			for i := 0; i < int(chunk.RunLength) && len(statuses) < int(fb.PacketStatusCount); i++ {
				statuses = append(statuses, chunk.PacketStatusSymbol)
			}
		case *rtcp.StatusVectorChunk:
			for _, status := range chunk.SymbolList {
				if len(statuses) < int(fb.PacketStatusCount) {
					statuses = append(statuses, status)
				}
			}
		default:
			return errors.New("invalid transport feedback chunk")
		}
	}
	if len(statuses) != int(fb.PacketStatusCount) {
		return errors.New("truncated transport feedback")
	}
	needed := 0
	for _, status := range statuses {
		if status == 1 || status == 2 {
			needed++
		}
	}
	if needed != len(fb.RecvDeltas) {
		return errors.New("invalid transport feedback deltas")
	}
	ref := int64(fb.ReferenceTime & 0xffffff)
	if e.hasRef {
		delta := (ref - (e.refTime & 0xffffff) + (1 << 23)) & 0xffffff
		ref = e.refTime + delta - (1 << 23)
	}
	if !e.hasRef || ref > e.refTime {
		e.refTime, e.hasRef = ref, true
	}
	arrival := ref * 64_000
	deltaIndex := 0
	var feedbackRTT time.Duration
	for i, status := range statuses {
		if status == 1 || status == 2 {
			arrival += fb.RecvDeltas[deltaIndex].Delta
			deltaIndex++
		}
		seq := fb.BaseSequenceNumber + uint16(i)
		packet, ok := e.history[seq]
		if !ok {
			continue
		}
		if e.lossStart.IsZero() {
			e.lossStart = now
		}
		if !packet.reported {
			e.lossTotal++
			packet.reported, packet.lossWindow = true, e.lossWindow
		}
		if status == 0 {
			e.history[seq] = packet
			continue
		}
		delete(e.history, seq)
		if packet.lossWindow != e.lossWindow {
			e.lossTotal++
		}
		e.lossReceived++
		if status != 1 && status != 2 {
			continue
		}
		if e.lastAck.IsZero() || arrival > e.lastAckArrival {
			e.lastAck, e.lastAckArrival = now, arrival
		}
		e.received = append(e.received, ratePoint{arrival, packet.size})
		e.addArrival(packet.sent.Sub(e.epoch).Microseconds(), arrival)
		if age := now.Sub(packet.sent); age > 0 && (feedbackRTT == 0 || age < feedbackRTT) {
			feedbackRTT = age
		}
	}
	if !e.hasRTT && feedbackRTT > 0 {
		e.rtt = max((3*e.rtt+feedbackRTT)/4, 10*time.Millisecond)
	}
	return nil
}

func windowRate(points []ratePoint, now, window int64) ([]ratePoint, float64) {
	first := 0
	for first < len(points) && points[first].at < now-window {
		first++
	}
	points = points[first:]
	if len(points) < 2 {
		return points, 0
	}
	span := now - points[0].at
	if span < 100_000 {
		return points, 0
	}
	bytes := 0
	for _, p := range points[1:] {
		bytes += p.bytes
	}
	return points, float64(bytes) * 8e6 / float64(span)
}

func (e *BandwidthEstimator) update(now time.Time) {
	if len(e.received) > 0 {
		sort.Slice(e.received, func(i, j int) bool { return e.received[i].at < e.received[j].at })
		e.received, e.throughput = windowRate(e.received, e.received[len(e.received)-1].at, e.windowUS)
	}
	e.sent, e.sentRate = windowRate(e.sent, now.Sub(e.epoch).Microseconds(), e.windowUS)
	freshLoss := false
	be := &e.cfg.BandwidthEstimation
	lossThreshold := be.Loss.DecreaseThresholdPercent / 100
	if !e.lossStart.IsZero() && now.Sub(e.lossStart) >= be.Loss.Window {
		e.loss = float64(e.lossTotal-e.lossReceived) / float64(max(e.lossTotal, 1))
		e.lossTotal, e.lossReceived = 0, 0
		e.lossWindow++
		e.lossStart = now
		freshLoss = true
	}
	if e.usage != "normal" || e.loss > lossThreshold || e.sentRate < be.AIMD.ApplicationLimitedRatio*e.target {
		e.normalSince = time.Time{}
	}

	if freshLoss && e.loss > lossThreshold {
		e.target *= 1 - be.Loss.DecreaseFactor*e.loss
		if !e.lastAck.IsZero() && now.Sub(e.lastAck) <= be.ThroughputWindow {
			e.target = max(e.target, e.throughput)
		}
		e.state, e.lastDecrease, e.lastControl = "decrease", now, now
		e.target = min(max(e.target, e.minimum), e.maximum)
		return
	}
	if e.lastControl.IsZero() {
		e.lastControl = now
	}
	delta := min(now.Sub(e.lastControl).Seconds(), 1)
	if delta < .05 || e.throughput <= 0 {
		return
	}
	e.lastControl = now
	a := &be.AIMD
	if e.throughput > 0 && e.usage == "overuse" && (e.lastDecrease.IsZero() || now.Sub(e.lastDecrease) >= max(a.MinDecreaseInterval, e.rtt)) {
		e.target = min(e.target, a.Beta*e.throughput)
		e.capacity = e.throughput
		e.state, e.lastDecrease = "decrease", now

	} else if e.usage == "normal" && e.sentRate >= a.ApplicationLimitedRatio*e.target {
		if e.normalSince.IsZero() {
			e.normalSince = now
		}
		// Chromium 149 skips the classic 2%/10% loss branch once LossBasedBweV2 is ready
		// (send_side_bandwidth_estimation.cc), so moderate loss does not hold the delay-based increase.
		// Sustained normal delivery also lets us probe beyond a stale capacity estimate
		stale := a.StaleCapacityAfter > 0 && now.Sub(e.normalSince) >= a.StaleCapacityAfter
		if e.capacity > 0 && (e.throughput > e.capacity+a.CapacityDeviations*1000*math.Sqrt(a.CapacityMinDeviation*e.capacity/1000) || stale) {
			e.capacity = 0
		}
		growth := max(e.target*(math.Pow(a.IncreasePerSecond, delta)-1), a.MinIncreaseKbps*1000)
		if e.capacity > 0 && e.target > a.NearCapacityRatio*e.capacity {
			bitsPerFrame := e.target / a.NearCapacityFrameRate
			packetBits := bitsPerFrame / math.Ceil(bitsPerFrame/float64(a.NearCapacityPacketBytes*8))
			growth = max(a.MinNearCapacityIncreaseKbps*1000, packetBits/(2*(e.rtt.Seconds()+a.ResponseTimeOffset.Seconds()))) * delta
		}
		e.target = max(e.target, min(e.target+growth, a.ThroughputLimitFactor*e.throughput+a.ThroughputLimitOffsetKbps*1000))
		e.state = "increase"
	} else {
		e.state = "hold"
	}
	e.target = min(max(e.target, e.minimum), e.maximum)
}

func (e *BandwidthEstimator) GetTargetBitrate() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return int(e.target)
}

func (e *BandwidthEstimator) OnTargetBitrateChange(f func(int)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.onChange = f
}

func (e *BandwidthEstimator) GetStats() map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	return map[string]any{"delayEstimate": e.modified, "delayThreshold": e.threshold, "usage": e.usage, "state": e.state, "delayTargetBitrate": int(e.target), "lossTargetBitrate": int(e.target), "averageLoss": e.loss, "throughput": e.throughput, "sentBitrate": e.sentRate}
}

func (e *BandwidthEstimator) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.closed {
		close(e.done)
	}
	e.closed = true
	e.onChange = nil
	return nil
}
