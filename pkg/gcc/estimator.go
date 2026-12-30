package gcc

import (
	"cmp"
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/rtcbench/rtcbench/pkg/tuning"
	"github.com/rtcbench/rtcbench/pkg/vp9"
)

const (
	ntpUnixEpochOffsetSeconds = 2_208_988_800 // NTP starts in 1900; Unix starts in 1970.
	compactNTPFractionBits    = 16
	compactNTPTicksPerSecond  = 1 << compactNTPFractionBits

	congestionControllerMinBitrate = 5_000
	minVP9SVCBitrateKbps           = 30
	maxReorderingTimeUS            = 1_000_000
	startPhase                     = 2 * time.Second
	maxLossReportAge               = 6 * time.Second
	bweIncreaseInterval            = time.Second
	lossIncreaseFactor             = 1.08
	lossIncreaseBps                = 1_000
	retransmitWindowMs             = 500
	rtxHeaderBytes                 = 2
)

func compactNTP(now time.Time) uint32 {
	// RTCP LSR stores NTP's middle 32 bits: 16 seconds bits and 16 fractional
	// bits, wrapping every 65536 s. DLSR uses the same 1/65536 s units for a delay
	// (RFC 3550, section 6.4.1).
	seconds := uint64(now.Unix() + ntpUnixEpochOffsetSeconds)
	fraction := uint64(now.Nanosecond()) * compactNTPTicksPerSecond / uint64(time.Second)
	return uint32(seconds<<compactNTPFractionBits | fraction)
}

func compactNTPRTT(interval uint32) time.Duration {
	value := int64(interval)
	if interval > 0x8000_0000 {
		value -= 1 << 32
	}
	us := max((value*1_000_000+compactNTPTicksPerSecond/2)/compactNTPTicksPerSecond, 1_000)
	return time.Duration((us+500)/1000) * time.Millisecond
}

func vp9MinBitrate(width, height uint16) float64 {
	kbps := max(int((600*math.Sqrt(float64(width)*float64(height))-95_000)/1000), 0)
	return float64(max(kbps, minVP9SVCBitrateKbps) * 1000)
}

type sentPacket struct {
	sent    time.Duration
	size    int
	cluster int32
	acked   bool
}

type sendHistory struct {
	packets []sentPacket
	start   int
	first   int64
}

func (h *sendHistory) add(seq int64, p sentPacket, window time.Duration) {
	for h.start < len(h.packets) && p.sent-h.packets[h.start].sent > window {
		h.start++
	}
	end := h.first + int64(len(h.packets))
	if h.start == len(h.packets) || seq < end || seq-end > 1<<16 {
		h.packets, h.start, h.first = h.packets[:0], 0, seq
	} else if h.start*2 >= len(h.packets) {
		n := copy(h.packets, h.packets[h.start:])
		h.packets, h.first, h.start = h.packets[:n], h.first+int64(h.start), 0
	}
	for h.first+int64(len(h.packets)) < seq {
		h.packets = append(h.packets, sentPacket{acked: true})
	}
	h.packets = append(h.packets, p)
}

func (h *sendHistory) get(seq int64) *sentPacket {
	i := seq - h.first
	if i < int64(h.start) || i >= int64(len(h.packets)) || h.packets[i].acked {
		return nil
	}
	return &h.packets[i]
}

func (h *sendHistory) pending() int {
	n := 0
	for _, p := range h.packets[h.start:] {
		if !p.acked {
			n++
		}
	}
	return n
}

type ratePoint struct {
	at    int64
	bytes int
}

type rateWindow struct {
	points []ratePoint
	head   int
	bytes  int
}

func (w *rateWindow) trim(now, window int64) {
	for w.head < len(w.points) && w.points[w.head].at < now-window {
		w.bytes -= w.points[w.head].bytes
		w.head++
	}
	if w.head > 0 && w.head*2 >= len(w.points) {
		n := copy(w.points, w.points[w.head:])
		w.points, w.head = w.points[:n], 0
	}
}

func (w *rateWindow) add(at int64, bytes int, window int64) {
	w.trim(at, window)
	w.points = append(w.points, ratePoint{at, bytes})
	w.bytes += bytes
}

func (w *rateWindow) rate(now, window int64) float64 {
	w.trim(now, window)
	points := w.points[w.head:]
	if len(points) < 2 || now-points[0].at < 100_000 {
		return 0
	}
	return float64(w.bytes-points[0].bytes) * 8e6 / float64(now-points[0].at)
}

type packetResult struct {
	seq, sent, recv int64
	size            int
	cluster         int32
}

func compareReceiveTime(a, b packetResult) int {
	if a.recv != b.recv {
		return cmp.Compare(a.recv, b.recv)
	}
	if a.sent != b.sent {
		return cmp.Compare(a.sent, b.sent)
	}
	return cmp.Compare(a.seq, b.seq)
}

type throughputEstimator struct {
	cfg          tuning.Throughput
	window       []packetResult
	head         int
	discarded    int64
	hasDiscarded bool
}

func (t *throughputEstimator) outside() bool {
	w := t.window[t.head:]
	if len(w) == 0 {
		return false
	}
	if len(w) > t.cfg.MaxWindowPackets {
		return true
	}
	span := w[len(w)-1].recv - w[0].recv
	if span > t.cfg.MaxWindowDuration.Microseconds() {
		return true
	}
	return len(w) > t.cfg.WindowPackets && span > t.cfg.MinWindowDuration.Microseconds()
}

func (t *throughputEstimator) add(results []packetResult) {
	for _, p := range results {
		t.window = append(t.window, p)
		w := t.window[t.head:]
		for i := len(w) - 1; i > 0 && w[i].recv < w[i-1].recv; i-- {
			w[i], w[i-1] = w[i-1], w[i]
		}
		if w[len(w)-1].recv-p.recv > maxReorderingTimeUS {
			t.window, t.head, t.hasDiscarded = t.window[:0], 0, false
		}
	}
	for t.outside() {
		if sent := t.window[t.head].sent; !t.hasDiscarded || sent > t.discarded {
			t.discarded, t.hasDiscarded = sent, true
		}
		t.head++
	}
	if t.head > 0 && t.head*2 >= len(t.window) {
		n := copy(t.window, t.window[t.head:])
		t.window, t.head = t.window[:n], 0
	}
}

func (t *throughputEstimator) bitrate() (float64, bool) {
	w := t.window[t.head:]
	if len(w) == 0 || len(w) < min(t.cfg.RequiredPackets, t.cfg.WindowPackets) {
		return 0, false
	}
	var largestGap, secondGap int64
	for i := 1; i < len(w); i++ {
		if gap := w[i].recv - w[i-1].recv; gap > largestGap {
			secondGap, largestGap = largestGap, gap
		} else if gap > secondGap {
			secondGap = gap
		}
	}
	firstSend, lastSend := int64(math.MaxInt64), int64(math.MinInt64)
	firstRecv, lastRecv := int64(math.MaxInt64), int64(math.MinInt64)
	var recvSize, sendSize, firstRecvSize, lastSendSize int64
	sentPackets := 0
	for _, p := range w {
		if p.recv < firstRecv {
			firstRecv, firstRecvSize = p.recv, int64(p.size)
		}
		lastRecv = max(lastRecv, p.recv)
		recvSize += int64(p.size)
		if t.hasDiscarded && p.sent < t.discarded {
			continue
		}
		if p.sent > lastSend {
			lastSend, lastSendSize = p.sent, int64(p.size)
		}
		firstSend = min(firstSend, p.sent)
		sendSize += int64(p.size)
		sentPackets++
	}
	recvSize -= firstRecvSize
	sendSize -= lastSendSize
	recvRate := float64(recvSize * 8_000_000 / max(lastRecv-firstRecv-largestGap+secondGap, 1_000))
	if sentPackets < min(t.cfg.RequiredPackets, t.cfg.WindowPackets) {
		return recvRate, true
	}
	return min(float64(sendSize*8_000_000/max(lastSend-firstSend, 1_000)), recvRate), true
}

type rateBucket struct {
	ms, sum int64
	samples int
}

type rateLimiter struct {
	buckets  []rateBucket
	head     int
	first    int64
	total    int64
	samples  int
	windowMs int64
}

func newRateLimiter(windowMs int64) rateLimiter {
	return rateLimiter{first: -1, windowMs: windowMs}
}

func (r *rateLimiter) eraseOld(now int64) {
	for r.head < len(r.buckets) && r.buckets[r.head].ms < now-r.windowMs+1 {
		r.total -= r.buckets[r.head].sum
		r.samples -= r.buckets[r.head].samples
		r.head++
	}
	if r.head > 0 && r.head*2 >= len(r.buckets) {
		n := copy(r.buckets, r.buckets[r.head:])
		r.buckets, r.head = r.buckets[:n], 0
	}
}

func (r *rateLimiter) rate(now int64) (int64, bool) {
	r.eraseOld(now)
	active := int64(0)
	if r.first != -1 {
		if r.first <= now-r.windowMs {
			active = r.windowMs
		} else {
			active = now - r.first + 1
		}
	}
	if r.samples == 0 || active <= 1 || (r.samples <= 1 && active < r.windowMs) {
		return 0, false
	}
	return int64(float32(r.total)*(float32(8000)/float32(active)) + .5), true
}

func (r *rateLimiter) update(count, now int64) {
	recent := r.head < len(r.buckets) && r.buckets[len(r.buckets)-1].ms > now-r.windowMs*3/2
	r.eraseOld(now)
	if r.first == -1 || (r.samples == 0 && !recent) {
		r.first = now
	}
	if r.head == len(r.buckets) || now != r.buckets[len(r.buckets)-1].ms {
		if r.head < len(r.buckets) && now < r.buckets[len(r.buckets)-1].ms {
			now = r.buckets[len(r.buckets)-1].ms
		}
		r.buckets = append(r.buckets, rateBucket{ms: now})
	}
	last := &r.buckets[len(r.buckets)-1]
	last.sum += count
	last.samples++
	r.total += count
	r.samples++
}

func (r *rateLimiter) tryUse(bytes int, now int64, maxBps float64) bool {
	if current, ok := r.rate(now); ok && float64(current+int64(bytes)*8*1000/r.windowMs) > maxBps {
		return false
	}
	r.update(int64(bytes), now)
	return true
}

type lossReport struct {
	highest uint32
	lost    int32
}

type bitrateAt struct {
	at   time.Time
	rate float64
}

type BandwidthEstimator struct {
	repairGate      chan struct{}
	repairIdle      chan struct{}
	repairsQueued   int
	paceTime        time.Time
	paceDebt        float64
	done            chan struct{}
	nextTransport   int64
	localSSRCs      map[uint32]bool
	mu              sync.Mutex
	now             func() time.Time
	epoch           time.Time
	history         sendHistory
	closed          bool
	onChange        func(int)
	reported        int
	refTime         int64
	hasRef          bool
	statuses        []uint16
	results         []packetResult
	transportFed    bool
	lastDelayUpdate time.Time
	delayEstimator
	aimd                                       aimdRateControl
	throughput                                 throughputEstimator
	acked                                      float64
	hasAcked                                   bool
	sent                                       rateWindow
	sentRate                                   float64
	normalSince                                time.Time
	target, lossTarget                         float64
	delayLimit, receiverLimit                  float64
	minimum, configuredMinimum, encoderMinimum float64
	maximum                                    float64
	rtt                                        time.Duration
	hasRTT                                     bool
	lossReports                                map[uint32]lossReport
	lossFraction                               int
	lostSince, expectedSince                   int64
	firstLossReport, lastLossReport            time.Time
	lastLossDecrease                           time.Time
	decreasedSinceFraction                     bool
	lossBased                                  *lossBasedBweV2
	lossBasedState                             lossBasedState
	lossResults                                []lossPacketResult
	alr                                        alrDetector
	minHistory                                 []bitrateAt
	retransmissions                            rateLimiter
	pad                                        func(bytes int, cluster int32) int
	padding                                    *Padding
	repaired                                   int
	mediaBytes, repairBytes                    int64
	cfg                                        tuning.WebRTC
	probes                                     probing
}

type paddingKey struct{}

func NewBandwidthEstimator(initial, maximum int) (*BandwidthEstimator, error) {
	return NewTunedBandwidthEstimator(nil, initial, maximum)
}

func NewTunedBandwidthEstimator(t *tuning.WebRTC, initial, maximum int) (*BandwidthEstimator, error) {
	cfg := *tuning.OrDefault(t)
	be := &cfg.BandwidthEstimation
	configured := float64(be.MinBitrateKbps * 1000)
	minimum := max(configured, congestionControllerMinBitrate)
	if float64(maximum) < minimum || initial <= 0 {
		return nil, errors.New("invalid bandwidth estimator bounds")
	}
	now := time.Now()
	start := max(minimum, min(float64(initial), float64(maximum)))
	e := &BandwidthEstimator{
		now:               time.Now,
		epoch:             now,
		done:              make(chan struct{}),
		repairGate:        make(chan struct{}, 1),
		delayEstimator:    newDelayEstimator(*be),
		target:            start,
		reported:          int(start),
		lossTarget:        start,
		delayLimit:        math.Inf(1),
		receiverLimit:     math.Inf(1),
		minimum:           minimum,
		configuredMinimum: configured,
		maximum:           float64(maximum),
		lossReports:       make(map[uint32]lossReport),
		retransmissions:   newRateLimiter(retransmitWindowMs),
		cfg:               cfg,
		lossBased:         newLossBasedBweV2(lossBasedConfigFrom(be.LossBased)),
		lossBasedState:    lossBasedDelayBasedEstimate,
	}
	e.lossBased.setMinMaxBitrate(int64(minimum), int64(maximum))
	e.alr.setEstimatedBitrate(start)
	e.aimd = newAIMDRateControl(&e.cfg.BandwidthEstimation.AIMD, start, minimum, be.InitialRTT)
	e.throughput.cfg = be.Throughput
	e.initProbing(start, now)
	return e, nil
}

func (e *BandwidthEstimator) measuredRTT() time.Duration {
	if e.hasRTT {
		return e.rtt
	}
	return 0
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
	stream := paddingStream{ssrc: info.SSRCRetransmission, payloadType: info.PayloadTypeRetransmission}
	for _, ext := range info.RTPHeaderExtensions {
		switch ext.URI {
		case sdp.TransportCCURI:
			if extID == 0 {
				extID = uint8(ext.ID)
				stream.transportID = extID
			}
		case sdp.SDESMidURI:
			stream.midID = uint8(ext.ID)
		case sdp.SDESRTPStreamIDURI:
			stream.ridID = uint8(ext.ID)
		case sdp.SDESRepairRTPStreamIDURI:
			stream.rridID = uint8(ext.ID)
		}
	}
	vp9Stream := strings.EqualFold(info.MimeType, "video/VP9")
	ticksPerMs := int64(info.ClockRate / 1000)
	if ticksPerMs == 0 {
		ticksPerMs = 90
	}
	var large recentPacket
	padsWithRTX := info.SSRCRetransmission != 0 && extID != 0
	var lastMediaTimestamp uint32
	var lastMediaTime time.Time
	var write interceptor.RTPWriterFunc
	write = func(header *rtp.Header, payload []byte, attrs interceptor.Attributes) (int, error) {
		// Set the transport-wide sequence number on a copy, since the caller may
		// reuse its header. Extension payloads are shared until Write returns.
		h := sendHeaders.Get().(*sendHeader)
		defer sendHeaders.Put(h)
		h.extensions = append(h.extensions[:0], header.Extensions...)
		h.header = *header
		h.header.Extensions = h.extensions
		header = &h.header
		if extID != 0 {
			h.transportCC = [2]byte{}
			if err := header.SetExtension(extID, h.transportCC[:]); err != nil {
				return 0, err
			}
		}
		padding := attrs[paddingKey{}] != nil
		cluster, _ := attrs[paddingKey{}].(int32)
		rtx := info.SSRCRetransmission != 0 && header.SSRC == info.SSRCRetransmission
		encoderMinimum := 0.0
		if vp9Stream && !padding && !rtx && header.SSRC == info.SSRC && len(payload) > 0 && payload[0]&0x02 != 0 {
			var desc vp9.PayloadDescriptor
			if vp9.ParseVP9PayloadDescriptor(payload, &desc) == nil && desc.SSResolutionPresent != 0 {
				encoderMinimum = vp9MinBitrate(desc.SSWidths[0], desc.SSHeights[0])
			}
		}
		e.mu.Lock()
		if encoderMinimum > 0 && encoderMinimum != e.encoderMinimum {
			e.setEncoderMinimum(encoderMinimum)
		}
		originalSequence := header.SequenceNumber
		if rtx && len(payload) >= rtxHeaderBytes {
			originalSequence = binary.BigEndian.Uint16(payload[:rtxHeaderBytes])
		}
		original := mediaHistory[int(originalSequence)%len(mediaHistory)]
		knownOriginal := original.valid && original.sequence == originalSequence && original.timestamp == header.Timestamp
		repair := !padding && (rtx || (header.SSRC == info.SSRC && knownOriginal))
		size := header.MarshalSize() + len(payload) + int(header.PaddingSize)
		if repair {
			if knownOriginal && (original.pending || (!original.lastRepair.IsZero() && e.now().Sub(original.lastRepair) < e.measuredRTT()+e.cfg.Retransmission.ResendRTTMargin)) {
				e.mu.Unlock()
				return header.MarshalSize() + len(payload), nil
			}
			originalSize := size
			if rtx && len(payload) >= rtxHeaderBytes {
				originalSize -= rtxHeaderBytes
			}
			if !e.retransmissions.tryUse(originalSize, e.now().Sub(e.epoch).Milliseconds(), e.target) {
				e.mu.Unlock()
				return header.MarshalSize() + len(payload), nil
			}
			if knownOriginal {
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
			if e.repairsQueued == 0 {
				e.repairIdle = make(chan struct{})
			}
			e.repairsQueued++
			defer func() {
				e.mu.Lock()
				if e.repairsQueued--; e.repairsQueued == 0 {
					close(e.repairIdle)
				}
				e.mu.Unlock()
			}()
			e.mu.Unlock()
			select {
			case e.repairGate <- struct{}{}:
				defer func() { <-e.repairGate }()
			case <-e.done:
				return 0, errors.New("bandwidth estimator closed")
			}
			e.mu.Lock()
		} else if cluster == 0 {
			for e.repairsQueued > 0 && !e.closed {
				idle := e.repairIdle
				e.mu.Unlock()
				select {
				case <-idle:
				case <-e.done:
					return 0, errors.New("bandwidth estimator closed")
				}
				e.mu.Lock()
			}
		}
		if e.closed {
			e.mu.Unlock()
			return 0, errors.New("bandwidth estimator closed")
		}
		var now time.Time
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
		if extID != 0 {
			var err error
			if cluster, now, err = e.probeHold(cluster, size, now); err != nil {
				e.mu.Unlock()
				return 0, err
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
		media := !repair && !padding && !header.Padding
		if padding && rtx && len(payload) == 0 && !lastMediaTime.IsZero() {
			header.Timestamp = lastMediaTimestamp + uint32((now.Sub(lastMediaTime).Microseconds()+500)/1000*ticksPerMs)
		} else if media && header.SSRC == info.SSRC {
			lastMediaTimestamp, lastMediaTime = header.Timestamp, now
		}
		seq := int64(-1)
		if raw := header.GetExtension(extID); extID != 0 && len(raw) == 2 {
			seq = e.nextTransport
			e.nextTransport++
			binary.BigEndian.PutUint16(raw, uint16(seq))
			e.history.add(seq, sentPacket{sent: now.Sub(e.epoch), size: size, cluster: cluster}, e.cfg.BandwidthEstimation.FeedbackHistory)
		}
		e.mu.Unlock()
		n, err := writer.Write(header, payload, attrs)
		e.mu.Lock()
		defer e.mu.Unlock()
		if err != nil || n == 0 {
			if p := e.history.get(seq); p != nil {
				p.acked = true
			}
			return n, err
		}
		if media {
			mediaHistory[int(header.SequenceNumber)%len(mediaHistory)] = mediaPacket{sequence: header.SequenceNumber, timestamp: header.Timestamp, valid: true}
			// Chromium's kRecentLargePacket: replace when not 100 bytes smaller, or older than 2^13 packets.
			// Only padding reads it, and only a stream with RTX pads.
			if padsWithRTX {
				replace := !large.valid || len(payload)+100 > len(large.payload)
				if !replace {
					d := header.SequenceNumber - (large.sequenceNumber + 1<<13)
					replace = d != 0 && d < 0x8000
				}
				if replace {
					large.set(header, payload)
				}
			}
		}
		if extID != 0 {
			sentAt := e.now()
			e.sent.add(sentAt.Sub(e.epoch).Microseconds(), size, e.cfg.BandwidthEstimation.AIMD.ApplicationLimitedWindow.Microseconds())
			e.alrSent(sentAt, size, cluster, padding)
		}
		if repair {
			e.repaired += size
			e.repairBytes += int64(size)
		} else if media {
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
	if padsWithRTX {
		e.mu.Lock()
		e.pad = func(bytes int, cluster int32) int {
			e.mu.Lock()
			if !large.valid {
				e.mu.Unlock()
				return 0
			}
			packets := paddingPackets(large.packet(), stream, bytes, e.cfg.Padding)
			e.mu.Unlock()
			sent := 0
			for _, p := range packets {
				if n, err := write(&p.Header, p.Payload, interceptor.Attributes{paddingKey{}: cluster}); err != nil || n == 0 {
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

type sendHeader struct {
	header      rtp.Header
	extensions  []rtp.Extension
	transportCC [2]byte
}

var sendHeaders = sync.Pool{New: func() any { return new(sendHeader) }}

// recentPacket is Chromium's kRecentLargePacket: the last large media packet,
// stored as its marshaled header and payload in reused buffers.
type recentPacket struct {
	valid           bool
	sequenceNumber  uint16
	header, payload []byte
	paddingSize     byte
	payloadOffset   int
}

func (r *recentPacket) set(h *rtp.Header, payload []byte) {
	n := h.MarshalSize()
	r.header = slices.Grow(r.header[:0], n)[:n]
	if _, err := h.MarshalTo(r.header); err != nil {
		r.valid = false
		return
	}
	r.valid, r.sequenceNumber, r.paddingSize, r.payloadOffset = true, h.SequenceNumber, h.PaddingSize, h.PayloadOffset
	r.payload = append(r.payload[:0], payload...)
}

// packet unmarshals the stored header and payload.
func (r *recentPacket) packet() *rtp.Packet {
	p := &rtp.Packet{Payload: r.payload}
	if _, err := p.Header.Unmarshal(r.header); err != nil {
		return &rtp.Packet{}
	}
	p.Header.PaddingSize, p.Header.PayloadOffset = r.paddingSize, r.payloadOffset
	return p
}

type paddingStream struct {
	ssrc                              uint32
	payloadType                       uint8
	transportID, midID, ridID, rridID uint8
}

// paddingPackets follows Chromium's RTPSender::GeneratePadding for video with RTX: copies of the most
// recent large media packet while at least 50 bytes are wanted and the overshoot stays within 3x,
// then full 255-byte padding-only packets (rtp_sender.cc kMaxPaddingLength)
func paddingPackets(large *rtp.Packet, s paddingStream, target int, t tuning.Padding) []*rtp.Packet {
	var packets []*rtp.Packet
	left := target
	overshoot := int((t.MaxPaddingSizeFactor-1)*float64(target) + .5)
	for left >= t.MinPayloadPaddingBytes && len(large.Payload)+rtxHeaderBytes <= overshoot+left {
		header := large.Header.Clone()
		header.SSRC, header.PayloadType = s.ssrc, s.payloadType
		payload := make([]byte, rtxHeaderBytes+len(large.Payload))
		binary.BigEndian.PutUint16(payload, large.SequenceNumber)
		copy(payload[rtxHeaderBytes:], large.Payload)
		packets = append(packets, &rtp.Packet{Header: header, Payload: payload})
		left -= min(left, len(payload))
	}
	for left > 0 {
		header := rtp.Header{Version: 2, Padding: true, PaddingSize: byte(t.PaddingPacketBytes), SSRC: s.ssrc, PayloadType: s.payloadType, Timestamp: large.Timestamp}
		if s.transportID != 0 {
			_ = header.SetExtension(s.transportID, []byte{0, 0})
		}
		if mid := large.Header.GetExtension(s.midID); s.midID != 0 && len(mid) > 0 {
			_ = header.SetExtension(s.midID, mid)
		}
		if rid := large.Header.GetExtension(s.ridID); s.ridID != 0 && s.rridID != 0 && len(rid) > 0 {
			_ = header.SetExtension(s.rridID, rid)
		}
		packets = append(packets, &rtp.Packet{Header: header})
		left -= min(left, t.PaddingPacketBytes)
	}
	return packets
}

// Pad sends about bytes of padding now on the RTX SSRC, as Chromium's
// RTPSender::GeneratePadding would, less the retransmissions and probe padding sent
// since the last call, and returns the bytes of all of them.
func (e *BandwidthEstimator) Pad(bytes int) int {
	e.mu.Lock()
	pad, repaired := e.pad, e.repaired+e.probes.padded
	e.repaired, e.probes.padded = 0, 0
	e.mu.Unlock()
	// Retransmissions spend the padding budget too (pacing_controller.cc UpdatePaddingBudgetWithSentData).
	if pad == nil || bytes <= repaired {
		return repaired
	}
	return repaired + pad(bytes-repaired, 0)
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
	estimator    atomic.Pointer[BandwidthEstimator]
	maxAllocated atomic.Int64
}

func (p *Padding) set(e *BandwidthEstimator) {
	p.estimator.Store(e)
	if bps := p.maxAllocated.Load(); bps > 0 {
		e.SetMaxAllocatedBitrate(int(bps))
	}
}

func (p *Padding) SetMaxAllocatedBitrate(bps int) {
	p.maxAllocated.Store(int64(bps))
	if e := p.estimator.Load(); e != nil {
		e.SetMaxAllocatedBitrate(bps)
	}
}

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
	ntp := compactNTP(now)
	var lostDelta, packetsDelta int64
	var rtt time.Duration
	var remb float64
	reported, measured, limited := false, false, false
	reportBlocks := func(reports []rtcp.ReceptionReport) {
		for _, r := range reports {
			if !e.localSSRCs[r.SSRC] {
				continue
			}
			reported = true
			lost := int32(r.TotalLost<<8) >> 8
			if last, ok := e.lossReports[r.SSRC]; ok {
				packetsDelta += int64(r.LastSequenceNumber) - int64(last.highest)
				lostDelta += int64(lost) - int64(last.lost)
			}
			e.lossReports[r.SSRC] = lossReport{r.LastSequenceNumber, lost}
			if r.LastSenderReport != 0 {
				rtt, measured = compactNTPRTT(ntp-r.LastSenderReport-r.Delay), true
			}
		}
	}
	for _, packet := range packets {
		switch p := packet.(type) {
		case *rtcp.ReceiverReport:
			reportBlocks(p.Reports)
		case *rtcp.SenderReport:
			reportBlocks(p.Reports)
		case *rtcp.ReceiverEstimatedMaximumBitrate:
			if v := float64(p.Bitrate); v >= 0 && !math.IsInf(v, 0) {
				remb, limited = v, true
			}
		}
	}
	if limited {
		e.receiverLimit = remb
		if remb == 0 {
			e.receiverLimit = math.Inf(1)
		}
		e.applyTargetLimits()
	}
	if reported && packetsDelta != 0 && packetsDelta-lostDelta >= 1 {
		e.updatePacketsLost(lostDelta, packetsDelta, now)
	}
	if measured {
		e.rtt, e.hasRTT, e.aimd.rtt = rtt, true, rtt
	}
	for _, packet := range packets {
		if feedback, ok := packet.(*rtcp.TransportLayerCC); ok {
			if err := e.feedback(now, feedback); err != nil {
				e.mu.Unlock()
				return err
			}
		}
	}
	e.updateEstimate(now)
	e.processProbing(now)
	after, callback := int(e.target), e.onChange
	changed := after != e.reported
	e.reported = after
	e.mu.Unlock()
	if changed && callback != nil {
		callback(after)
	}
	return nil
}

func (e *BandwidthEstimator) feedback(now time.Time, fb *rtcp.TransportLayerCC) error {
	statuses := e.statuses[:0]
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
	e.statuses = statuses
	if len(statuses) != int(fb.PacketStatusCount) {
		return errors.New("truncated transport feedback")
	}
	needed := 0
	for _, status := range statuses {
		if status == rtcp.TypeTCCPacketReceivedSmallDelta || status == rtcp.TypeTCCPacketReceivedLargeDelta {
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
	base := ref * 64_000
	var sinceBase int64
	deltaIndex := 0
	last := e.nextTransport - 1
	results := e.results[:0]
	lossResults := e.lossResults[:0]
	for i, status := range statuses {
		received := status == rtcp.TypeTCCPacketReceivedSmallDelta || status == rtcp.TypeTCCPacketReceivedLargeDelta
		if received {
			sinceBase += fb.RecvDeltas[deltaIndex].Delta
			deltaIndex++
		}
		seq := last + int64(int16(fb.BaseSequenceNumber+uint16(i)-uint16(last)))
		packet := e.history.get(seq)
		if packet == nil {
			continue
		}
		lossResults = append(lossResults, lossPacketResult{sequence: seq, size: int64(packet.size), sendTime: packet.sent.Milliseconds() * 1000, received: received})
		if !received {
			continue
		}
		packet.acked = true
		results = append(results, packetResult{seq: seq, sent: packet.sent.Milliseconds() * 1000, recv: base + sinceBase/1000*1000, size: packet.size, cluster: packet.cluster})
	}
	e.results, e.lossResults = results, lossResults
	if len(results) == 0 {
		e.updateLossBased(now)
		return nil
	}
	e.transportFed = true
	slices.SortFunc(results, compareReceiveTime)
	e.probeFeedbackStart(now)
	e.throughput.add(results)
	e.acked, e.hasAcked = e.throughput.bitrate()
	e.probes.result = e.probeResult(results)
	usage, recovered := e.usage, false
	if e.lastDelayUpdate.IsZero() || now.Sub(e.lastDelayUpdate) > e.cfg.BandwidthEstimation.InterArrival.StreamTimeout {
		e.delayEstimator = newDelayEstimator(e.cfg.BandwidthEstimation)
	}
	e.lastDelayUpdate = now
	system := now.Sub(e.epoch).Microseconds()
	for _, r := range results {
		e.addArrival(r.sent, r.recv, system)
		recovered = recovered || usage == "underuse" && e.usage == "normal"
		usage = e.usage
	}
	recovered = recovered && e.usage != "overuse" && e.probes.result == 0
	e.updateDelayBased(now)
	e.probes.result = 0
	e.updateLossBased(now)
	e.probeAfterFeedback(now, recovered)
	return nil
}

func (e *BandwidthEstimator) updateDelayBased(now time.Time) {
	if e.usage == "overuse" {
		switch {
		case e.hasAcked && e.aimd.timeToReduceFurther(now, e.acked):
			e.updateAIMD(now)
		case !e.hasAcked && e.aimd.timeToReduceFurther(now, e.aimd.rate/2-1):
			e.aimd.setEstimate(e.aimd.rate/2, now)
		default:
			return
		}
	} else if e.probes.result > 0 {
		e.aimd.setEstimate(e.probes.result, now)
		e.delayLimit = math.Inf(1)
		e.updateTargetBitrate(e.aimd.rate)
		e.minHistory = e.minHistory[:0]
	} else {
		e.updateAIMD(now)
	}
	e.delayLimit = e.aimd.rate
	e.applyTargetLimits()
}

func (e *BandwidthEstimator) updateAIMD(now time.Time) {
	be := &e.cfg.BandwidthEstimation
	a := &be.AIMD
	e.sentRate = e.sent.rate(now.Sub(e.epoch).Microseconds(), a.ApplicationLimitedWindow.Microseconds())
	applicationLimited := a.ApplicationLimitedRatio > 0 && e.sentRate < a.ApplicationLimitedRatio*e.target
	if e.usage != "normal" || float64(e.lossFraction)/256 > be.Loss.DecreaseThresholdPercent/100 || applicationLimited {
		e.normalSince = time.Time{}
	} else if e.normalSince.IsZero() {
		e.normalSince = now
	}
	// Sustained normal delivery also lets us probe beyond a stale capacity estimate
	stale := a.StaleCapacityAfter > 0 && !e.normalSince.IsZero() && now.Sub(e.normalSince) >= a.StaleCapacityAfter
	e.aimd.update(e.usage, e.acked, e.hasAcked, now, applicationLimited, stale)
}

func (e *BandwidthEstimator) updatePacketsLost(lost, packets int64, now time.Time) {
	if e.firstLossReport.IsZero() {
		e.firstLossReport = now
	}
	expected := e.expectedSince + packets
	if expected < int64(e.cfg.BandwidthEstimation.Loss.MinPackets) {
		e.expectedSince, e.lostSince = expected, e.lostSince+lost
		return
	}
	e.decreasedSinceFraction = false
	e.lossFraction = int(min(max(e.lostSince+lost, 0)<<8/expected, 255))
	e.lostSince, e.expectedSince = 0, 0
	e.lastLossReport = now
	e.updateEstimate(now)
}

func (e *BandwidthEstimator) updateEstimate(now time.Time) {
	l := &e.cfg.BandwidthEstimation.Loss
	if e.lossFraction == 0 && (e.firstLossReport.IsZero() || now.Sub(e.firstLossReport) < startPhase) && !e.lossBased.readyToUseInStartPhase() {
		next := e.lossTarget
		if !math.IsInf(e.receiverLimit, 1) {
			next = max(e.receiverLimit, next)
		}
		if !math.IsInf(e.delayLimit, 1) {
			next = max(e.delayLimit, next)
		}
		if next != e.lossTarget {
			e.minHistory = append(e.minHistory[:0], bitrateAt{now, e.lossTarget})
			e.updateTargetBitrate(next)
			return
		}
	}
	for len(e.minHistory) > 0 && now.Sub(e.minHistory[0].at)+time.Millisecond > bweIncreaseInterval {
		e.minHistory = e.minHistory[1:]
	}
	for len(e.minHistory) > 0 && e.lossTarget <= e.minHistory[len(e.minHistory)-1].rate {
		e.minHistory = e.minHistory[:len(e.minHistory)-1]
	}
	e.minHistory = append(e.minHistory, bitrateAt{now, e.lossTarget})
	if e.lossBased.ready() {
		result := e.lossBased.lossBasedResult()
		e.lossBasedState = result.state
		e.updateTargetBitrate(float64(result.bandwidthEstimate))
		return
	}
	if !e.lastLossReport.IsZero() && now.Sub(e.lastLossReport) < maxLossReportAge {
		loss := float64(e.lossFraction) / 256
		if loss <= l.IncreaseThresholdPercent/100 {
			e.updateTargetBitrate(math.Floor(e.minHistory[0].rate*lossIncreaseFactor+.5) + lossIncreaseBps)
			return
		}
		if loss > l.DecreaseThresholdPercent/100 && !e.decreasedSinceFraction && (e.lastLossDecrease.IsZero() || now.Sub(e.lastLossDecrease) >= l.DecreaseInterval+e.measuredRTT()) {
			e.lastLossDecrease, e.decreasedSinceFraction = now, true
			e.updateTargetBitrate(math.Floor(e.lossTarget * (1 - l.DecreaseFactor*float64(e.lossFraction)/256)))
			return
		}
	}
	e.applyTargetLimits()
}

func (e *BandwidthEstimator) updateTargetBitrate(rate float64) {
	e.lossTarget = max(min(rate, e.delayLimit, e.maximum), e.minimum)
	e.target = max(e.minimum, min(e.lossTarget, e.receiverLimit))
	e.alr.setEstimatedBitrate(e.target)
}

func (e *BandwidthEstimator) applyTargetLimits() {
	e.updateTargetBitrate(e.lossTarget)
}

func (e *BandwidthEstimator) setEncoderMinimum(rate float64) {
	e.encoderMinimum = rate
	e.minimum = max(e.configuredMinimum, congestionControllerMinBitrate, rate)
	e.aimd.minimum = e.minimum
	e.aimd.rate = max(e.aimd.rate, e.minimum)
	e.lossBased.setMinMaxBitrate(int64(e.minimum), int64(e.maximum))
	e.target = max(e.minimum, min(e.lossTarget, e.receiverLimit))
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
	return map[string]any{"delayEstimate": e.modified, "delayThreshold": e.threshold, "usage": e.usage, "state": e.aimd.state, "delayTargetBitrate": int(e.aimd.rate), "lossTargetBitrate": int(e.lossTarget), "averageLoss": float64(e.lossFraction) / 256, "lossBasedState": e.lossBasedState.String(), "throughput": e.acked, "sentBitrate": e.sentRate}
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
