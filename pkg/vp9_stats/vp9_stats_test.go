package vp9_stats

import (
	"fmt"
	"log"
	"math"
	"math/rand"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/rtcbench/rtcbench/pkg/tuning"
	"github.com/rtcbench/rtcbench/pkg/vp9"
)

const (
	// bitrate1080p25fps is the bitrate of a 1080p video at 25 FPS and is divisible by paySize
	bitrate1080p25fps = 3_494_400.0

	// paySize RTP payload size in bytes
	paySize = 1120
)

type testPacket struct {
	clientReadTime int64
	seqNo          uint16
	rtpTimestamp   uint32
	nBytes         int
	payloadDesc    vp9.PayloadDescriptor
}

type testBigPacket struct {
	testPacket
	payload [paySize]byte
}

func acceptFramePacket(stats *FrameStatistics, pd *vp9.PayloadDescriptor, arrival int64, seq uint16, timestamp uint32, size, index, count int) {
	pd.B, pd.E = 0, 0
	if index == 0 {
		pd.B = 1
	}
	if index == count-1 {
		pd.E = 1
	}
	stats.AcceptPacket(arrival, seq, timestamp, size, pd, pd.E != 0)
}

func withRandomPayloads(testPackets []testPacket) []testBigPacket {
	bigPackets := make([]testBigPacket, len(testPackets))
	for i := range testPackets {
		bigPackets[i] = testBigPacket{
			testPacket: testPackets[i],
			payload:    [paySize]byte{},
		}
		for j := 0; j < testPackets[i].nBytes; j++ {
			bigPackets[i].payload[j] = byte(rand.Intn(256))
		}
	}
	return bigPackets
}

func createTestPackets1080p25fps(seconds int) []testPacket {
	const (
		// tps ticks per second (written to RTP timestamp)
		tps = 90_000.0

		// fps frames per second (fps should divide tps, bps, and size for these tests)
		fps = 25.0

		// bps bits per second
		bps = bitrate1080p25fps

		// size bytes per packet
		size = float64(paySize)

		// pps packets per second
		pps = (bps / 8.0) / size

		// ppf packets per frame
		ppf = pps / fps

		// tpf ticks per frame
		tpf = tps / fps

		// tpp ticks per packet
		tpp = tpf / ppf

		// spp seconds per packet
		spp  = 1.0 / pps
		_spp = tpp / tps
	)

	if spp != _spp {
		panic("math issue, check ints vs floats")
	}

	nPackets := int(pps * float64(seconds))
	pkts := make([]testPacket, nPackets)

	// rtpTimestamp is randomized and forces rollover
	rtpTimestamp := uint32(math.MaxUint32) -
		uint32(nPackets/2) +
		uint32(rand.Intn(nPackets/4))

	frameRTPTimestamp := rtpTimestamp

	// seqNo starts at a random offset and wraps naturally via uint16
	seqNo := uint16(rand.Intn(math.MaxUint16))

	// clientReadTime ends just before current time, so all tests will have different times
	clientReadTime := time.Now().Add(time.Duration(-seconds)*time.Second - 1*time.Second)

	for i := range nPackets {
		ppf_ := ppf
		if i%int(ppf_) == 0 {
			frameRTPTimestamp = rtpTimestamp
		}

		pkts[i] = testPacket{
			clientReadTime: clientReadTime.UnixMicro(),
			seqNo:          seqNo,
			rtpTimestamp:   frameRTPTimestamp,
			nBytes:         int(size),
			payloadDesc: vp9.PayloadDescriptor{
				SID: maxLayerSpatialID,
				TID: maxLayerTemporalID,
			},
		}
		if i%int(ppf_) == 0 {
			pkts[i].payloadDesc.B = 1
		}
		if i%int(ppf_) == int(ppf_)-1 {
			pkts[i].payloadDesc.E = 1
		}
		seqNo++
		tpp_ := tpp
		rtpTimestamp += uint32(int64(tpp_))

		spp_ := spp
		readOffset := uint32(spp_ * 1_000_000)
		clientReadTime = clientReadTime.Add(time.Duration(readOffset) * time.Microsecond)
	}

	return pkts
}

func Test_createTestPackets1080p25fps_sanity(t *testing.T) {
	seconds := 3

	testVideo := createTestPackets1080p25fps(seconds)
	realVideo := withRandomPayloads(testVideo)

	if paySize%8 != 0 {
		t.Errorf("paySize %d should be divisible by 8 (alignment) for sizeof sanity check to work", paySize)
	}

	testVideoBytes := int(unsafe.Sizeof(testPacket{})) * len(testVideo)
	realVideoBytes := int(unsafe.Sizeof(testBigPacket{})) * len(realVideo)

	payloadSumA := 0
	for i := 0; i < len(realVideo); i++ {
		payloadSumA += realVideo[i].nBytes
	}
	payloadSumB := realVideoBytes - testVideoBytes
	if payloadSumA != payloadSumB {
		t.Errorf("payloadA(%d) != payloadB(%d): should be fixed size arrays", payloadSumA, payloadSumB)
	}
	payloadSum := payloadSumA
	expectedPayloadSum := seconds * (bitrate1080p25fps / 8)

	if payloadSum != expectedPayloadSum {
		log.Printf("testVideoBytes: %d, realVideoBytes: %d, payloadSum: %d",
			testVideoBytes,
			realVideoBytes,
			payloadSum)
		t.Errorf("payload sum incorrect: expected %d bytes, got %d bytes",
			expectedPayloadSum,
			payloadSum)
	}
}

func TestFrameStatistics_AcceptPacketAndTakeSample_SimpleVideos(t *testing.T) {
	// 2 seconds: set as short as possible, to see how quick we can initialize
	// 30 seconds, 5 minutes: longer video durations more real-world
	videoDurations := []int{2, 30, 5 * 60}

	for _, seconds := range videoDurations {
		stats := NewFrameStatistics(DefaultStatsBufferSize)
		var sample VideoQualitySample

		// simple "perfect" test packets
		testPackets := createTestPackets1080p25fps(seconds)

		nextSeq := uint64(0)

		checkSampleSequenceNumber := func() {
			if sample.SequenceNo != nextSeq {
				t.Fatalf("[seconds=%d] SequenceNo mismatch: got %d, want %d", seconds, sample.SequenceNo, nextSeq)
			}
			nextSeq++
		}

		checkUninitializedSample := func() {
			// All histogram buckets should be zero
			for sid := 0; sid < nSpatialLayers; sid++ {
				for tid := 0; tid < nTemporalLayers; tid++ {
					if sample.SVC.Layers[sid][tid] != 0 {
						t.Fatalf("[seconds=%d] expected zero layers during growth phase, got Layers[%d][%d]=%d",
							seconds, sid, tid, sample.SVC.Layers[sid][tid])
					}
				}
			}

			// All metrics should be zero during growth phase
			if sample.SmoothFPS != 0 {
				t.Fatalf("[seconds=%d] expected SmoothFPS=0 during growth phase, got %f",
					seconds, sample.SmoothFPS)
			}
			if sample.BufferFPS != 0 {
				t.Fatalf("[seconds=%d] expected BufferFPS=0 during growth phase, got %f",
					seconds, sample.BufferFPS)
			}
			if sample.SmoothBitrate != 0 {
				t.Fatalf("[seconds=%d] expected SmoothBitrate=0 during growth phase, got %f",
					seconds, sample.SmoothBitrate)
			}
			if sample.BufferBitrate != 0 {
				t.Fatalf("[seconds=%d] expected BufferBitrate=0 during growth phase, got %f",
					seconds, sample.BufferBitrate)
			}
		}

		wasInitialized := false

		checkInitializedSample := func() {
			wasInitialized = true

			if sample.SequenceNo < DefaultStatsBufferSize-1 {
				t.Fatalf("[seconds=%d] initialized seq no < DefaultStatsBufferSize", seconds)
			}

			if sample.EstimatedFPS != 25 {
				t.Fatalf("[seconds=%d;seq=%d] expected EstimatedFPS=25, got %v",
					seconds, sample.SequenceNo, sample.EstimatedFPS)
			}

			if sample.SVC.Layers[maxLayerSpatialID][maxLayerTemporalID] != DefaultStatsBufferSize {
				t.Fatalf("[seconds=%d;seq=%d] expected all SIDxTID's to be 2x2 got %d",
					seconds, sample.SequenceNo,
					sample.SVC.Layers[maxLayerSpatialID][maxLayerTemporalID])
			}
		}

		checkSample := func() {
			checkSampleSequenceNumber()
			if !stats.Initialized() {
				checkUninitializedSample()
				return
			}
			checkInitializedSample()
		}

		for _, pkt := range testPackets {
			stats.AcceptPacket(pkt.clientReadTime, pkt.seqNo, pkt.rtpTimestamp, pkt.nBytes, &pkt.payloadDesc, pkt.payloadDesc.E != 0)
			stats.TakeSample(&sample)
			stats.EndSample()
			checkSample()
		}

		if !wasInitialized {
			t.Fatalf("[seconds=%d] did not initialize, use a longer video time", seconds)
		}
	}
}

func TestFrameStatistics_CustomBufferSize(t *testing.T) {
	bufferSizes := []int{128, 256, 512}

	for _, bufSize := range bufferSizes {
		stats := NewFrameStatistics(bufSize)
		var sample VideoQualitySample

		testPackets := createTestPackets1080p25fps(10)

		initialized := false
		var lastSample VideoQualitySample
		for _, pkt := range testPackets {
			stats.AcceptPacket(pkt.clientReadTime, pkt.seqNo, pkt.rtpTimestamp, pkt.nBytes, &pkt.payloadDesc, pkt.payloadDesc.E != 0)
			stats.TakeSample(&sample)
			stats.EndSample()

			if stats.Initialized() && !initialized {
				initialized = true

				if sample.SVC.Layers[maxLayerSpatialID][maxLayerTemporalID] != bufSize {
					t.Fatalf("[bufSize=%d] expected layer count=%d, got %d",
						bufSize, bufSize, sample.SVC.Layers[maxLayerSpatialID][maxLayerTemporalID])
				}
			}
			lastSample = sample
		}

		if !initialized {
			t.Fatalf("[bufSize=%d] did not initialize", bufSize)
		}

		// After processing 10s of video, stats should be non-zero
		if lastSample.SmoothFPS <= 0 {
			t.Fatalf("[bufSize=%d] expected positive SmoothFPS, got %f", bufSize, lastSample.SmoothFPS)
		}
		if lastSample.SmoothBitrate <= 0 {
			t.Fatalf("[bufSize=%d] expected positive SmoothBitrate, got %f", bufSize, lastSample.SmoothBitrate)
		}
	}
}

func TestVideoQualitySample_String(t *testing.T) {
	sample := VideoQualitySample{
		SmoothFPS:     25,
		SmoothBitrate: 3500000,
		Nickname:      "test-viewer",
	}
	got := sample.String()

	prefix := "vp9.VideoQualitySample["
	if len(got) < len(prefix) || got[:len(prefix)] != prefix {
		t.Fatalf("String() = %q, want prefix %q", got, prefix)
	}

	// Check that the nickname is present in the output
	found := false
	for i := 0; i <= len(got)-len("test-viewer"); i++ {
		if got[i:i+len("test-viewer")] == "test-viewer" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("String() = %q, want it to contain %q", got, "test-viewer")
	}
}

func TestVideoQualitySample_Mbps(t *testing.T) {
	tests := []struct {
		smoothBitrate float32
		want          string
	}{
		{0, "0.00 Mbps"},
		{3_500_000, "3.50 Mbps"},
		{500_000, "0.50 Mbps"},
		{1_000_000, "1.00 Mbps"},
	}

	for _, tc := range tests {
		sample := VideoQualitySample{SmoothBitrate: tc.smoothBitrate}
		got := sample.Mbps()
		if got != tc.want {
			t.Fatalf("Mbps() with SmoothBitrate=%v = %q, want %q", tc.smoothBitrate, got, tc.want)
		}
	}
}

func TestFrameStatistics_EndSample_Resets(t *testing.T) {
	stats := NewFrameStatistics(DefaultStatsBufferSize)
	testPackets := createTestPackets1080p25fps(2)

	for _, pkt := range testPackets {
		stats.AcceptPacket(pkt.clientReadTime, pkt.seqNo, pkt.rtpTimestamp, pkt.nBytes, &pkt.payloadDesc, pkt.payloadDesc.E != 0)
	}

	var sample VideoQualitySample
	stats.TakeSample(&sample)

	if sample.Sample.TotalBytes <= 0 {
		t.Fatalf("expected TotalBytes > 0 after feeding packets, got %d", sample.Sample.TotalBytes)
	}

	firstSeq := sample.SequenceNo
	stats.EndSample()

	// TakeSample again after EndSample — sample data should be reset
	stats.TakeSample(&sample)

	if sample.Sample.TotalBytes != 0 {
		t.Fatalf("expected TotalBytes == 0 after EndSample, got %d", sample.Sample.TotalBytes)
	}

	if sample.SequenceNo != firstSeq+1 {
		t.Fatalf("expected SequenceNo = %d after EndSample, got %d", firstSeq+1, sample.SequenceNo)
	}
}

func TestFrameStatistics_Initialized_Boundary(t *testing.T) {
	bufferSize := 64
	stats := NewFrameStatistics(bufferSize)

	baseTime := time.Now().UnixMicro()
	var rtpTS uint32 = 1000
	var seqNo uint16 = 0

	pd := vp9.PayloadDescriptor{
		SID: maxLayerSpatialID,
		TID: maxLayerTemporalID,
	}

	// Feed 63 packets (one less than bufferSize)
	for i := 0; i < bufferSize-1; i++ {
		stats.AcceptPacket(baseTime+int64(i)*1000, seqNo, rtpTS, 100, &pd, false)
		seqNo++
		rtpTS += 3600 // increment per packet
	}

	if stats.Initialized() {
		t.Fatalf("expected Initialized() == false after %d packets (bufferSize=%d)", bufferSize-1, bufferSize)
	}

	// Feed the 64th packet
	stats.AcceptPacket(baseTime+int64(bufferSize-1)*1000, seqNo, rtpTS, 100, &pd, false)

	if !stats.Initialized() {
		t.Fatalf("expected Initialized() == true after %d packets (bufferSize=%d)", bufferSize, bufferSize)
	}
}

func TestFrameStatistics_TakeSample_BeforeInitialized(t *testing.T) {
	stats := NewFrameStatistics(DefaultStatsBufferSize)

	baseTime := time.Now().UnixMicro()
	var rtpTS uint32 = 5000
	var seqNo uint16 = 0

	pd := vp9.PayloadDescriptor{
		SID: maxLayerSpatialID,
		TID: maxLayerTemporalID,
	}

	// Feed only 10 packets (well below the 768 buffer size)
	for i := 0; i < 10; i++ {
		stats.AcceptPacket(baseTime+int64(i)*1000, seqNo, rtpTS, 200, &pd, false)
		seqNo++
		rtpTS += 3600
	}

	if stats.Initialized() {
		t.Fatalf("expected Initialized() == false after 10 packets with bufferSize=%d", DefaultStatsBufferSize)
	}

	var sample VideoQualitySample
	stats.TakeSample(&sample)

	if sample.SmoothBitrate != 0 {
		t.Fatalf("expected SmoothBitrate == 0 before initialized, got %f", sample.SmoothBitrate)
	}
	if sample.SmoothFPS != 0 {
		t.Fatalf("expected SmoothFPS == 0 before initialized, got %f", sample.SmoothFPS)
	}
	if sample.BufferBitrate != 0 {
		t.Fatalf("expected BufferBitrate == 0 before initialized, got %f", sample.BufferBitrate)
	}
	if sample.BufferFPS != 0 {
		t.Fatalf("expected BufferFPS == 0 before initialized, got %f", sample.BufferFPS)
	}
}

// TestFrameStatistics_DecoderFPS_PerfectStream verifies that with no packet loss,
// DecoderSmoothFPS equals SmoothFPS and FramesLost is zero.
func TestFrameStatistics_DecoderFPS_PerfectStream(t *testing.T) {
	stats := NewFrameStatistics(DefaultStatsBufferSize)
	testPackets := createTestPackets1080p25fps(10)

	var sample VideoQualitySample
	for _, pkt := range testPackets {
		pkt.payloadDesc.SID = 0
		stats.AcceptPacket(pkt.clientReadTime, pkt.seqNo, pkt.rtpTimestamp, pkt.nBytes, &pkt.payloadDesc, pkt.payloadDesc.E != 0)
	}

	stats.TakeSample(&sample)

	if sample.FramesLost != 0 {
		t.Fatalf("expected FramesLost=0 for perfect stream, got %d", sample.FramesLost)
	}

	if sample.FramesComplete <= 0 {
		t.Fatalf("expected FramesComplete > 0, got %d", sample.FramesComplete)
	}

	// With no loss, decoder FPS should match regular FPS
	fpsDelta := math.Abs(float64(sample.DecoderSmoothFPS - sample.SmoothFPS))
	if fpsDelta > 1.0 {
		t.Fatalf("expected DecoderSmoothFPS ≈ SmoothFPS for perfect stream, got decoder=%f smooth=%f delta=%f",
			sample.DecoderSmoothFPS, sample.SmoothFPS, fpsDelta)
	}

	if sample.EstimatedDecoderFPS != sample.EstimatedFPS {
		t.Fatalf("expected EstimatedDecoderFPS=%d == EstimatedFPS=%d for perfect stream",
			sample.EstimatedDecoderFPS, sample.EstimatedFPS)
	}
}

// TestFrameStatistics_DecoderFPS_WithLoss verifies that dropping a packet within a frame
// causes that frame to be marked as lost and reduces decoder FPS.
func TestFrameStatistics_DecoderFPS_WithLoss(t *testing.T) {
	stats := NewFrameStatistics(128) // smaller buffer for faster init
	pd := vp9.PayloadDescriptor{
		SID: 0, P: 1,
		TID: maxLayerTemporalID,
	}

	baseTime := time.Now().UnixMicro()

	const (
		ppf         = 4     // packets per frame
		fps         = 25    // frames per second
		frameTimeUS = 40000 // 1/25 second in microseconds
		pktTimeUS   = frameTimeUS / ppf
		tpf         = 3600 // RTP ticks per frame
		nFrames     = 200  // enough to fill buffer and run steady state
	)

	var seqNo uint16 = 0
	var rtpTS uint32 = 1000

	for f := 0; f < nFrames; f++ {
		dropPacket := (f%10 == 5) // drop 1 packet in every 10th frame (at frame index 5, 15, 25, ...)
		pd.I, pd.M, pd.L, pd.PictureID = 1, 1, 1, uint16(f)
		pd.P, pd.TID, pd.TL0PicIdx = 1, [4]uint8{0, 2, 1, 2}[f%4], uint8(f/4)
		if f == 0 {
			pd.P = 0
		}

		for p := 0; p < ppf; p++ {
			pktTime := baseTime + int64(f)*frameTimeUS + int64(p)*pktTimeUS

			if dropPacket && p == 2 {
				// skip this packet — simulates loss
				seqNo++
				continue
			}

			acceptFramePacket(stats, &pd, pktTime, seqNo, rtpTS, paySize, p, ppf)
			seqNo++
		}

		rtpTS += tpf
	}

	var sample VideoQualitySample
	stats.TakeSample(&sample)

	if sample.FramesLost == 0 {
		t.Fatalf("expected FramesLost > 0, got 0")
	}

	if sample.FramesComplete == 0 {
		t.Fatalf("expected FramesComplete > 0, got 0")
	}

	// FramesLost should be approximately 10% of total frames
	totalFrames := sample.FramesComplete + sample.FramesLost
	lossRate := float64(sample.FramesLost) / float64(totalFrames)
	if lossRate < 0.05 || lossRate > 0.15 {
		t.Fatalf("expected ~10%% frame loss rate, got %.1f%% (complete=%d lost=%d)",
			lossRate*100, sample.FramesComplete, sample.FramesLost)
	}

	// Decoder FPS should be lower than regular FPS
	if sample.DecoderSmoothFPS >= sample.SmoothFPS {
		t.Fatalf("expected DecoderSmoothFPS(%f) < SmoothFPS(%f) when frames are lost",
			sample.DecoderSmoothFPS, sample.SmoothFPS)
	}
}

func TestFrameStatistics_FrameJitter_PerfectStream(t *testing.T) {
	stats := NewFrameStatistics(128)
	pd := vp9.PayloadDescriptor{SID: 0, P: 1, TID: maxLayerTemporalID}

	baseTime := time.Now().UnixMicro()
	const (
		ppf         = 4
		frameTimeUS = int64(40000)
		tpf         = uint32(3600)
		nFrames     = 300
	)

	var seqNo uint16
	var rtpTS uint32 = 1000
	for f := 0; f < nFrames; f++ {
		for p := 0; p < ppf; p++ {
			acceptFramePacket(stats, &pd, baseTime+int64(f)*frameTimeUS+int64(p)*50, seqNo, rtpTS, paySize, p, ppf)
			seqNo++
		}
		rtpTS += tpf
	}

	var sample VideoQualitySample
	stats.TakeSample(&sample)

	if sample.FrameJitterUS > 300.0 {
		t.Fatalf("expected FrameJitterUS <= 300us for burst-delivered stream, got %f", sample.FrameJitterUS)
	}
}

func TestFrameStatistics_FrameJitter_ChromiumSemantics(t *testing.T) {
	stats := NewFrameStatistics(128)
	pd := vp9.PayloadDescriptor{SID: 0, P: 1, TID: maxLayerTemporalID}

	baseTime := time.Now().UnixMicro()
	const (
		ppf         = 4
		frameTimeUS = int64(40000)
		pktTimeUS   = frameTimeUS / ppf
		tpf         = uint32(3600)
		nFrames     = 400
	)

	var seqNo uint16
	var rtpTS uint32 = 1000
	for f := 0; f < nFrames; f++ {
		for p := 0; p < ppf; p++ {
			acceptFramePacket(stats, &pd, baseTime+int64(f)*frameTimeUS+int64(p)*pktTimeUS, seqNo, rtpTS, paySize, p, ppf)
			seqNo++
		}
		rtpTS += tpf
	}

	var sample VideoQualitySample
	stats.TakeSample(&sample)

	want := float64(frameTimeUS - pktTimeUS)
	if math.Abs(sample.FrameJitterUS-want) > 1000 || math.Mod(sample.FrameJitterUS, 1000) != 0 {
		t.Fatalf("expected Chromium-style FrameJitterUS ≈ %.0f, got %f", want, sample.FrameJitterUS)
	}

	if sample.PacketJitterUS <= 0 {
		t.Fatalf("expected PacketJitterUS > 0, got %f", sample.PacketJitterUS)
	}
}

func TestFrameStatistics_JitterFixedPointAndPacketReference(t *testing.T) {
	stats := NewFrameStatistics(128)
	pd := vp9.PayloadDescriptor{B: 1}
	trace := []struct {
		arrivalUS int64
		seq       uint16
		timestamp uint32
		frameQ4   int32
		packetUS  float64
	}{
		{1_000_000, 65533, 4294965248, 0, 0},
		{1_000_150, 65534, 4294965248, 0, 9.375},
		{1_040_006, 65535, 1552, 13, 17.7890625},
		{1_040_020, 65534, 4294965248, 13, 17.7890625},
		{1_040_333, 0, 1552, 13, 37.114746093750},
		{1_085_557, 1, 5152, 482, 361.295074462891},
		{1_086_000, 1, 5152, 482, 361.295074462891},
		{1_120_223, 2, 8752, 932, 672.089132308960},
		{6_160_223, 3, 12352, 932, 672.089132308960},
		{6_200_218, 4, 15952, 874, 630.396061539650},
		{6_240_218, 5, 469552, 874, 630.396061539650},
	}
	for i, packet := range trace {
		stats.AcceptPacket(packet.arrivalUS, packet.seq, packet.timestamp, 100, &pd, false)
		var sample VideoQualitySample
		stats.TakeSample(&sample)
		wantUS := float64((packet.frameQ4>>4)/90) * 1000
		if stats.frameJitterQ4 != packet.frameQ4 || sample.FrameJitterUS != wantUS {
			t.Fatalf("packet %d frame jitter: Q4=%d us=%f, want Q4=%d us=%f", i, stats.frameJitterQ4, sample.FrameJitterUS, packet.frameQ4, wantUS)
		}
		if math.Abs(sample.PacketJitterUS-packet.packetUS) > 1e-9 {
			t.Fatalf("packet %d packet jitter: got %.12f, want %.12f", i, sample.PacketJitterUS, packet.packetUS)
		}
	}
}

func TestFrameStatistics_FrameJitter_IgnoresOutOfOrder(t *testing.T) {
	stats := NewFrameStatistics(128)
	pd := vp9.PayloadDescriptor{SID: 0, P: 1, TID: maxLayerTemporalID}

	baseTime := time.Now().UnixMicro()
	const (
		ppf         = 4
		frameTimeUS = int64(40000)
		tpf         = uint32(3600)
	)

	var seqNo uint16
	var rtpTS uint32 = 1000
	feedFrame := func(f int) {
		for p := 0; p < ppf; p++ {
			acceptFramePacket(stats, &pd, baseTime+int64(f)*frameTimeUS+int64(p)*50, seqNo, rtpTS, paySize, p, ppf)
			seqNo++
		}
		rtpTS += tpf
	}
	for f := 0; f < 100; f++ {
		feedFrame(f)
	}
	before := stats.frameJitterQ4

	stats.AcceptPacket(baseTime+100*frameTimeUS, seqNo-uint16(30*ppf), rtpTS-30*tpf, paySize, &pd, false)
	if stats.frameJitterQ4 != before {
		t.Fatalf("out-of-order packet changed frame jitter: before=%d after=%d", before, stats.frameJitterQ4)
	}

	feedFrame(100)
	feedFrame(101)
	var sample VideoQualitySample
	stats.TakeSample(&sample)
	if sample.FrameJitterUS > 500 {
		t.Fatalf("expected jitter to stay near zero after retransmission, got %f", sample.FrameJitterUS)
	}
}

// TestFrameStatistics_FrameJitter_WithVariance verifies that frame jitter is nonzero
// when frame arrival times have variance.
func TestFrameStatistics_FrameJitter_WithVariance(t *testing.T) {
	stats := NewFrameStatistics(128)
	pd := vp9.PayloadDescriptor{
		SID: 0, P: 1,
		TID: maxLayerTemporalID,
	}

	baseTime := time.Now().UnixMicro()

	const (
		ppf         = 4
		frameTimeUS = 40000 // 25fps
		tpf         = 3600
		nFrames     = 200
	)

	var seqNo uint16 = 0
	var rtpTS uint32 = 1000
	rng := rand.New(rand.NewSource(42))

	for f := 0; f < nFrames; f++ {
		// add random jitter: ±5ms to frame start time
		jitterUS := int64(rng.Intn(10000) - 5000)
		frameStart := baseTime + int64(f)*frameTimeUS + jitterUS

		for p := 0; p < ppf; p++ {
			pktTime := frameStart + int64(p)*50
			acceptFramePacket(stats, &pd, pktTime, seqNo, rtpTS, paySize, p, ppf)
			seqNo++
		}
		rtpTS += tpf
	}

	var sample VideoQualitySample
	stats.TakeSample(&sample)

	// With ±5ms jitter, frame jitter should be significantly nonzero
	if sample.FrameJitterUS < 100.0 {
		t.Fatalf("expected FrameJitterUS > 100 with ±5ms variance, got %f", sample.FrameJitterUS)
	}

	// But shouldn't be insanely high — ±5ms jitter means max deviation ~10ms
	if sample.FrameJitterUS > 15000.0 {
		t.Fatalf("expected FrameJitterUS < 15000 with ±5ms variance, got %f", sample.FrameJitterUS)
	}
}

func TestFrameStatistics_FrameCompleteness_SequenceGap(t *testing.T) {
	r := tuning.Default().Receiver
	r.ReorderHold = 200 * time.Millisecond
	stats := NewTunedFrameStatistics(64, r)
	pd := vp9.PayloadDescriptor{B: 1}
	stats.AcceptPacket(1000, 0, 1000, 100, &pd, false)
	pd.B, pd.E = 0, 1
	stats.AcceptPacket(1100, 1, 1000, 100, &pd, true)
	pd.P, pd.TID = 1, 2
	pd.B, pd.E = 1, 0
	stats.AcceptPacket(41000, 2, 4600, 100, &pd, false)
	pd.B, pd.E = 0, 1
	stats.AcceptPacket(41100, 4, 4600, 100, &pd, true)
	pd.B, pd.E = 1, 1
	stats.AcceptPacket(81000, 5, 8200, 100, &pd, true)
	if stats.framesComplete != 1 || stats.framesLost != 0 {
		t.Fatalf("pictures finalized before reorder deadline: complete=%d lost=%d", stats.framesComplete, stats.framesLost)
	}
	pd.B, pd.E = 1, 0
	stats.AcceptPacket(241100, 6, 11800, 100, &pd, false)
	if stats.framesComplete != 1 || stats.framesLost != 2 || len(stats.pending) != 1 {
		t.Fatalf("after reorder deadline: complete=%d lost=%d pending=%d", stats.framesComplete, stats.framesLost, len(stats.pending))
	}
}

// TestFrameStatistics_FrameJitter_IgnoresCompleteness verifies that frame jitter is computed
// for all frames regardless of whether they are complete.
func TestFrameStatistics_FrameJitter_IgnoresCompleteness(t *testing.T) {
	stats := NewFrameStatistics(128)
	pd := vp9.PayloadDescriptor{
		SID: 0, P: 1,
		TID: maxLayerTemporalID,
	}

	baseTime := time.Now().UnixMicro()

	const (
		ppf         = 4
		frameTimeUS = int64(40000)
		tpf         = uint32(3600)
		nFrames     = 150 // enough to fill 128-packet buffer and converge EWMA
	)

	var seqNo uint16 = 0
	var rtpTS uint32 = 1000

	for f := 0; f < nFrames; f++ {
		// every 5th frame has a gap (incomplete)
		dropPacket := (f%5 == 3)

		for p := 0; p < ppf; p++ {
			pktTime := baseTime + int64(f)*frameTimeUS + int64(p)*50

			if dropPacket && p == 1 {
				seqNo++ // skip
				continue
			}

			acceptFramePacket(stats, &pd, pktTime, seqNo, rtpTS, 100, p, ppf)
			seqNo++
		}
		rtpTS += tpf
	}

	// Jitter should still be computed (near zero since timing is perfect)
	var sample VideoQualitySample
	stats.TakeSample(&sample)
	if sample.FrameJitterUS < 0 {
		t.Fatalf("expected non-negative frameJitterUS, got %f", sample.FrameJitterUS)
	}

	// Even with packet loss, frames still arrive at regular intervals,
	// so jitter should be very low
	if sample.FrameJitterUS > 300.0 {
		t.Fatalf("expected low frameJitterUS for burst-delivered frames (even with loss), got %f",
			sample.FrameJitterUS)
	}

	// Verify we actually had some lost frames
	if stats.framesLost == 0 {
		t.Fatalf("expected framesLost > 0 in this test")
	}
}

// TestFrameStatistics_DecoderFPS_SampleOutput verifies that TakeSample correctly
// populates the decoder FPS and frame count fields.
func TestFrameStatistics_DecoderFPS_SampleOutput(t *testing.T) {
	stats := NewFrameStatistics(128)
	pd := vp9.PayloadDescriptor{
		SID: 0, P: 1,
		TID: maxLayerTemporalID,
	}

	baseTime := time.Now().UnixMicro()

	const (
		ppf         = 4
		frameTimeUS = int64(40000)
		pktTimeUS   = frameTimeUS / ppf
		tpf         = uint32(3600)
		nFrames     = 200
	)

	var seqNo uint16 = 0
	var rtpTS uint32 = 1000

	for f := 0; f < nFrames; f++ {
		pd.P, pd.TID = 1, maxLayerTemporalID
		if f == 0 {
			pd.P, pd.TID = 0, 0
		}
		for p := 0; p < ppf; p++ {
			pktTime := baseTime + int64(f)*frameTimeUS + int64(p)*pktTimeUS
			acceptFramePacket(stats, &pd, pktTime, seqNo, rtpTS, paySize, p, ppf)
			seqNo++
		}
		rtpTS += tpf
	}

	var sample VideoQualitySample
	stats.TakeSample(&sample)

	// Verify all new fields are populated in the sample
	if sample.DecoderSmoothFPS <= 0 {
		t.Fatalf("expected DecoderSmoothFPS > 0, got %f", sample.DecoderSmoothFPS)
	}
	if sample.DecoderBufferFPS <= 0 {
		t.Fatalf("expected DecoderBufferFPS > 0, got %f", sample.DecoderBufferFPS)
	}
	if sample.FramesComplete <= 0 {
		t.Fatalf("expected FramesComplete > 0, got %d", sample.FramesComplete)
	}
	if sample.FramesLost != 0 {
		t.Fatalf("expected FramesLost=0, got %d", sample.FramesLost)
	}

	// For a perfect stream, EstimatedDecoderFPS should be close to 25
	if sample.EstimatedDecoderFPS < 20 || sample.EstimatedDecoderFPS > 30 {
		t.Fatalf("expected EstimatedDecoderFPS ≈ 25, got %d", sample.EstimatedDecoderFPS)
	}

	// frame jitter should be present in serialized output
	s := sample.String()
	if len(s) == 0 {
		t.Fatalf("expected non-empty String() output")
	}
	// Verify JSON contains new fields
	for _, field := range []string{"dec_sm_fps", "dec_buf_fps", "est_dec_fps", "frame_jitter_us", "frames_complete", "frames_lost"} {
		if !strings.Contains(s, field) {
			t.Fatalf("expected String() to contain %q, got %s", field, s)
		}
	}
}

func TestFrameStatistics_SeqNoWrapAround(t *testing.T) {
	stats := NewFrameStatistics(64)
	pd := vp9.PayloadDescriptor{B: 1}
	stats.AcceptPacket(1000, 65534, 1000, 100, &pd, false)
	pd.B = 0
	stats.AcceptPacket(1100, 65535, 1000, 100, &pd, false)
	stats.AcceptPacket(1200, 0, 1000, 100, &pd, false)
	pd.E = 1
	stats.AcceptPacket(1300, 1, 1000, 100, &pd, true)
	if stats.framesComplete != 1 || stats.framesLost != 0 {
		t.Fatalf("sequence wraparound: complete=%d lost=%d", stats.framesComplete, stats.framesLost)
	}
}

// TestPacketJitter_SkipsOutOfOrder verifies that out-of-order packets (e.g. NACK
// retransmissions with stale RTP timestamps) do not inflate packet_jitter_us.
// The in-order stream has near-zero jitter; an OOO retransmission with an old
// timestamp must leave the EWMA unchanged.
func TestPacketJitter_SkipsOutOfOrder(t *testing.T) {
	stats := NewFrameStatistics(128)
	pd := vp9.PayloadDescriptor{SID: 0, TID: 1, P: 1}

	baseTime := time.Now().UnixMicro()
	const (
		frameTimeUS = int64(66_667) // 15fps
		tpf         = uint32(6000)  // 90kHz, 15fps
		ppf         = 7             // packets per frame
		pktTimeUS   = frameTimeUS / ppf
	)

	var seqNo uint16
	var rtpTS uint32 = 90000

	feedFrames := func(start, end int) {
		for f := start; f < end; f++ {
			for p := 0; p < ppf; p++ {
				t_ := baseTime + int64(f)*frameTimeUS + int64(p)*pktTimeUS
				acceptFramePacket(stats, &pd, t_, seqNo, rtpTS, 1200, p, ppf)
				seqNo++
			}
			rtpTS += tpf
		}
	}
	// Feed 60 in-order frames so the EWMA converges.
	feedFrames(0, 60)

	var beforeSample VideoQualitySample
	stats.TakeSample(&beforeSample)

	// Inject a NACK retransmission: same RTP timestamp as a frame from 2 seconds ago.
	retransRTPTS := rtpTS - tpf*30 // 30 frames ago
	retransArrival := baseTime + 61*frameTimeUS
	stats.AcceptPacket(retransArrival, seqNo-uint16(30*ppf), retransRTPTS, 1200, &pd, false)

	// Feed two more in-order frames so TakeSample has fresh data.
	feedFrames(60, 62)

	var afterSample VideoQualitySample
	stats.TakeSample(&afterSample)

	// The retransmission must not have spiked packet jitter.
	// Before: converged to ~10ms baseline. After: must still be < 50ms.
	if afterSample.PacketJitterUS > 50_000 {
		t.Fatalf("OOO retransmission inflated PacketJitterUS: before=%.1f after=%.1f (want < 50000)",
			beforeSample.PacketJitterUS, afterSample.PacketJitterUS)
	}
}

func BenchmarkAcceptPacket(b *testing.B) {
	for _, bufferSize := range []int{128, DefaultStatsBufferSize, 4096} {
		b.Run(fmt.Sprintf("bufferSize=%d", bufferSize), func(b *testing.B) {
			benchmarkPacketStream(b, bufferSize, false)
		})
	}
}

func BenchmarkAcceptPacket_WithLoss(b *testing.B) {
	benchmarkPacketStream(b, DefaultStatsBufferSize, true)
}

func benchmarkPacketStream(b *testing.B, bufferSize int, withLoss bool) {
	const packetsPerFrame = 14
	stats := NewFrameStatistics(bufferSize)
	stats.SetOnFrameLost(func(int64) {})
	var index uint64
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		frame, slot := index/packetsPerFrame, index%packetsPerFrame
		if withLoss && frame%5 == 3 && slot == 7 {
			index++
			slot++
		}
		desc := vp9.PayloadDescriptor{
			L:         1,
			TL0PicIdx: uint8(frame),
		}
		if slot == 0 {
			desc.B = 1
		}
		if slot == packetsPerFrame-1 {
			desc.E = 1
		}
		if frame%60 != 0 {
			desc.P = 1
		}
		arrival := int64(1_000_000 + frame*33_333 + slot*100)
		sequence := uint16(frame*packetsPerFrame + slot)
		timestamp := uint32(90_000 + frame*3_000)
		stats.AcceptPacket(arrival, sequence, timestamp, 1200, &desc, desc.E != 0)
		index++
	}
	b.StopTimer()
	if !withLoss && stats.framesComplete != int64(index/packetsPerFrame) {
		b.Fatalf("completed %d frames, want %d", stats.framesComplete, index/packetsPerFrame)
	}
}

func ExampleVideoQualitySample_Mbps() {
	sample := VideoQualitySample{SmoothBitrate: 3_500_000}
	fmt.Println(sample.Mbps())
	// Output: 3.50 Mbps
}

func TestFrameStatistics_FrameResolution(t *testing.T) {
	stats := NewFrameStatistics(64)
	baseTime := time.Now().UnixMicro()
	const (
		frameTimeUS = int64(400000)
		tpf         = uint32(3600)
	)

	var seqNo uint16
	var rtpTS uint32 = 1000

	ss := vp9.PayloadDescriptor{SID: 0, TID: 0, SSPresent: 1, SSResolutionPresent: 1, SSNumLayers: 3}
	ss.SSWidths = [vp9.MaxSSLayers]uint16{480, 960, 1920}
	ss.SSHeights = [vp9.MaxSSLayers]uint16{270, 540, 1080}

	feedFrame := func(f int, descs []vp9.PayloadDescriptor) {
		for i := range descs {
			descs[i].B, descs[i].E = 1, 1
			stats.AcceptPacket(baseTime+int64(f)*frameTimeUS+int64(i)*50, seqNo, rtpTS, 100, &descs[i], i == len(descs)-1)
			seqNo++
		}
		rtpTS += tpf
	}

	s0 := vp9.PayloadDescriptor{SID: 0, P: 1, B: 1, E: 1}
	s1 := vp9.PayloadDescriptor{SID: 1}
	s2 := vp9.PayloadDescriptor{SID: 2}

	var sample VideoQualitySample

	stats.TakeSample(&sample)
	if sample.FrameWidth != 0 || sample.FrameHeight != 0 {
		t.Fatalf("expected unknown resolution before first frame, got %dx%d", sample.FrameWidth, sample.FrameHeight)
	}

	feedFrame(0, []vp9.PayloadDescriptor{ss, s1, s2})
	feedFrame(1, []vp9.PayloadDescriptor{s0, s1, s2})
	stats.TakeSample(&sample)
	if sample.FrameWidth != 1920 || sample.FrameHeight != 1080 || sample.FrameSID != 2 {
		t.Fatalf("3-layer frame: got %dx%d sid=%d, want 1920x1080 sid=2", sample.FrameWidth, sample.FrameHeight, sample.FrameSID)
	}

	feedFrame(2, []vp9.PayloadDescriptor{s0, s1})
	feedFrame(3, []vp9.PayloadDescriptor{s0, s1})
	stats.TakeSample(&sample)
	if sample.FrameWidth != 960 || sample.FrameHeight != 540 || sample.FrameSID != 1 {
		t.Fatalf("2-layer frame: got %dx%d sid=%d, want 960x540 sid=1", sample.FrameWidth, sample.FrameHeight, sample.FrameSID)
	}

	feedFrame(4, []vp9.PayloadDescriptor{s0})
	feedFrame(5, []vp9.PayloadDescriptor{s0})
	stats.TakeSample(&sample)
	if sample.FrameWidth != 480 || sample.FrameHeight != 270 || sample.FrameSID != 0 {
		t.Fatalf("1-layer frame: got %dx%d sid=%d, want 480x270 sid=0", sample.FrameWidth, sample.FrameHeight, sample.FrameSID)
	}

	stats.AcceptPacket(baseTime+6*frameTimeUS, seqNo, rtpTS, 100, &s0, false)
	seqNo += 2
	stats.AcceptPacket(baseTime+6*frameTimeUS+100, seqNo, rtpTS, 100, &s2, false)
	seqNo++
	rtpTS += tpf
	feedFrame(7, []vp9.PayloadDescriptor{s0})
	stats.TakeSample(&sample)
	if sample.FrameWidth != 480 || sample.FrameHeight != 270 {
		t.Fatalf("incomplete frame changed resolution: got %dx%d, want 480x270", sample.FrameWidth, sample.FrameHeight)
	}

	ss720 := ss
	ss720.SSWidths = [vp9.MaxSSLayers]uint16{320, 640, 1280}
	ss720.SSHeights = [vp9.MaxSSLayers]uint16{180, 360, 720}
	feedFrame(8, []vp9.PayloadDescriptor{ss720, s1, s2})
	feedFrame(9, []vp9.PayloadDescriptor{s0, s1, s2})
	stats.TakeSample(&sample)
	if sample.FrameWidth != 1280 || sample.FrameHeight != 720 {
		t.Fatalf("after SS change: got %dx%d, want 1280x720", sample.FrameWidth, sample.FrameHeight)
	}
}

func TestFrameStatistics_IntervalStats(t *testing.T) {
	stats := NewFrameStatistics(DefaultStatsBufferSize)
	pd := vp9.PayloadDescriptor{SID: 0, P: 1, TID: maxLayerTemporalID}

	baseTime := time.Now().UnixMicro()
	const (
		ppf         = 2
		frameTimeUS = int64(40000)
		tpf         = uint32(3600)
		nBytes      = 1000
	)

	var seqNo uint16
	var rtpTS uint32 = 1000
	var sample VideoQualitySample

	for f := 0; f < 25; f++ {
		pd.P, pd.TID = 1, maxLayerTemporalID
		if f == 0 {
			pd.P, pd.TID = 0, 0
		}
		for p := 0; p < ppf; p++ {
			acceptFramePacket(stats, &pd, baseTime+int64(f)*frameTimeUS+int64(p)*100, seqNo, rtpTS, nBytes, p, ppf)
			seqNo++
		}
		rtpTS += tpf
	}
	stats.TakeSample(&sample)
	if sample.IntervalBitrate != 0 || sample.IntervalFPS != 0 || sample.IntervalStartUS != 0 || sample.IntervalEndUS != 0 {
		t.Fatalf("interval must not be published before 1 s elapsed, got br=%f fps=%f", sample.IntervalBitrate, sample.IntervalFPS)
	}

	pd.B, pd.E = 1, 0
	stats.AcceptPacket(baseTime+25*frameTimeUS, seqNo, rtpTS, nBytes, &pd, false)
	seqNo++
	stats.TakeSample(&sample)
	wantBR := float32(51 * nBytes * 8)
	if math.Abs(float64(sample.IntervalBitrate-wantBR)) > 1 {
		t.Fatalf("IntervalBitrate: got %f, want %f", sample.IntervalBitrate, wantBR)
	}
	if sample.IntervalFPS != 25 {
		t.Fatalf("IntervalFPS: got %f, want 25", sample.IntervalFPS)
	}
	if sample.IntervalStartUS != baseTime || sample.IntervalEndUS != baseTime+1_000_000 {
		t.Fatalf("interval times: got %d..%d, want %d..%d", sample.IntervalStartUS, sample.IntervalEndUS, baseTime, baseTime+1_000_000)
	}
	if sample.SmoothBitrate != 0 {
		t.Fatalf("ring buffer stats must still be zero before initialization, got %f", sample.SmoothBitrate)
	}
}

func TestFrameStatistics_SampleCountsWarmupBytes(t *testing.T) {
	stats := NewFrameStatistics(8)
	pd := vp9.PayloadDescriptor{}
	var sample VideoQualitySample
	var total int64
	for i := 0; i < 9; i++ {
		nBytes := 100 + i
		total += int64(nBytes)
		stats.AcceptPacket(1000+int64(i)*100, uint16(i), 9000, nBytes, &pd, false)
		stats.TakeSample(&sample)
		if sample.Sample.TotalBytes != total {
			t.Fatalf("packet %d: TotalBytes = %d, want %d", i, sample.Sample.TotalBytes, total)
		}
		if sample.Sample.FirstPacketClientReadTime != 1000 || sample.Sample.LastPacketClientReadTime != 1000+int64(i)*100 {
			t.Fatalf("packet %d: wrong sample times: %+v", i, sample.Sample)
		}
	}
	stats.EndSample()
	stats.AcceptPacket(2000, 9, 9000, 150, &pd, false)
	stats.TakeSample(&sample)
	if sample.Sample.TotalBytes != 150 || sample.Sample.FirstPacketClientReadTime != 2000 || sample.Sample.LastPacketClientReadTime != 2000 {
		t.Fatalf("sample did not reset after warm-up: %+v", sample.Sample)
	}
}

func TestFrameStatistics_PictureAssemblyAudit(t *testing.T) {
	cases := []struct {
		name     string
		order    []int
		complete int64
		lost     int64
	}{
		{"ordered", []int{0, 1, 2, 3}, 300, 0},
		{"first missing", []int{1, 2, 3}, 0, 300},
		{"last missing", []int{0, 1, 2}, 0, 300},
		{"reordered", []int{0, 2, 1, 3}, 300, 0},
		{"duplicate", []int{0, 1, 1, 2, 3}, 300, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := tuning.Default().Receiver
			r.ReorderHold, r.MaxPendingPictures = 200*time.Millisecond, 32
			stats := NewTunedFrameStatistics(32, r)
			for f := 0; f < 300; f++ {
				for arrival, packet := range tc.order {
					pd := vp9.PayloadDescriptor{P: 1}
					if f == 0 {
						pd.P = 0
					}
					if packet == 0 {
						pd.B = 1
					}
					if packet == 3 {
						pd.E = 1
					}
					stats.AcceptPacket(1000+int64(f)*40000+int64(arrival)*50, uint16(f*4+packet), uint32(1000+f*3600), 100, &pd, packet == 3)
				}
			}
			pd := vp9.PayloadDescriptor{P: 1, B: 1}
			stats.AcceptPacket(1000+300*40000+200000, 1200, 1000+300*3600, 100, &pd, false)
			if stats.framesComplete != tc.complete || stats.framesLost != tc.lost {
				t.Fatalf("complete=%d lost=%d, want complete=%d lost=%d", stats.framesComplete, stats.framesLost, tc.complete, tc.lost)
			}
			if len(stats.frameComplete) > stats.bufferSize || len(stats.pending) > 32 {
				t.Fatalf("unbounded tracking: finalized=%d pending=%d", len(stats.frameComplete), len(stats.pending))
			}
			var before, after VideoQualitySample
			stats.TakeSample(&before)
			stats.AcceptPacket(1000+301*40000+200000, 1, 1000, 100, &pd, false)
			stats.TakeSample(&after)
			if after.Sample.TotalBytes != before.Sample.TotalBytes+100 || after.Sample.LastPacketClientReadTime != 1000+301*40000+200000 {
				t.Fatalf("late finalized packet was not counted: before=%+v after=%+v", before.Sample, after.Sample)
			}
			after.Sample = before.Sample
			if before.String() != after.String() {
				t.Fatalf("late finalized packet changed stats: before=%s after=%s", before.String(), after.String())
			}
		})
	}
}

func TestFrameStatistics_BaseLossBreaksChain(t *testing.T) {
	stats := NewFrameStatistics(64)
	pd := vp9.PayloadDescriptor{B: 1, E: 1}
	stats.AcceptPacket(1000, 0, 1000, 100, &pd, true)
	pd = vp9.PayloadDescriptor{P: 1, B: 1}
	stats.AcceptPacket(41000, 1, 4600, 100, &pd, false)
	pd.B, pd.E = 0, 1
	stats.AcceptPacket(41100, 3, 4600, 100, &pd, true)
	pd = vp9.PayloadDescriptor{P: 1, TID: 2, B: 1, E: 1}
	stats.AcceptPacket(81000, 4, 8200, 100, &pd, true)
	stats.AcceptPacket(241100, 5, 11800, 100, &pd, true)
	stats.Tick(10_241_100)
	if stats.framesComplete != 1 || stats.framesLost != 0 || len(stats.pending) != 3 {
		t.Fatalf("dependent pictures decoded or dropped while the base waits: complete=%d lost=%d pending=%d", stats.framesComplete, stats.framesLost, len(stats.pending))
	}
	pd.P, pd.TID = 0, 0
	stats.AcceptPacket(281000, 6, 15400, 100, &pd, true)
	pd.P = 1
	stats.AcceptPacket(321000, 7, 19000, 100, &pd, true)
	if stats.framesComplete != 3 || stats.framesLost != 3 {
		t.Fatalf("key picture did not repair chain: complete=%d lost=%d", stats.framesComplete, stats.framesLost)
	}
}

func TestFrameStatistics_KeyframeRequestDelay(t *testing.T) {
	for _, startupRequest := range []bool{false, true} {
		t.Run(fmt.Sprintf("startup_request=%t", startupRequest), func(t *testing.T) {
			stats := NewFrameStatistics(32)
			var requests []int64
			stats.SetOnFrameLost(func(now int64) { requests = append(requests, now) })
			pd := vp9.PayloadDescriptor{P: 1, B: 1, E: 1}
			initialRequests := 0
			if startupRequest {
				stats.AcceptPacket(1000, 0, 1000, 100, &pd, true)
				initialRequests = 1
			}
			pd.P = 0
			stats.AcceptPacket(41000, 1, 4600, 100, &pd, true)
			pd.P, pd.E = 1, 0
			stats.AcceptPacket(81000, 2, 8200, 100, &pd, false)
			pd.E = 1
			stats.AcceptPacket(281000, 3, 11800, 100, &pd, true)
			stats.AcceptPacket(3040999, 4, 15400, 100, &pd, true)
			if len(requests) != initialRequests {
				t.Fatalf("request before 3 s after decoding: %v", requests)
			}
			stats.AcceptPacket(3041000, 5, 19000, 100, &pd, true)
			if len(requests) != initialRequests+1 || requests[initialRequests] != 3041000000 {
				t.Fatalf("request was not delayed: %v", requests)
			}
			stats.AcceptPacket(3241000, 6, 22600, 100, &pd, true)
			stats.AcceptPacket(6040999, 7, 26200, 100, &pd, true)
			if len(requests) != initialRequests+1 {
				t.Fatalf("request repeated before the stall wait: %v", requests)
			}
			stats.AcceptPacket(6041000, 8, 29800, 100, &pd, true)
			if len(requests) != initialRequests+2 || requests[initialRequests+1] != 6041000000 {
				t.Fatalf("request did not repeat after 3 s: %v", requests)
			}
			pd.P = 0
			stats.AcceptPacket(6241000, 9, 33400, 100, &pd, true)
			pd.P = 1
			stats.AcceptPacket(9240999, 10, 37000, 100, &pd, true)
			if len(requests) != initialRequests+2 || stats.framesComplete != 3 {
				t.Fatalf("request after key picture recovery: complete=%d requests=%v", stats.framesComplete, requests)
			}
		})
	}
}
func TestFrameStatistics_DecodableSpatialLayers(t *testing.T) {
	ss := vp9.PayloadDescriptor{SSNumLayers: 3, SSResolutionPresent: 1,
		SSWidths: [vp9.MaxSSLayers]uint16{480, 960, 1920}, SSHeights: [vp9.MaxSSLayers]uint16{270, 540, 1080}}
	type layer struct {
		sid, packets          int
		predicted, interLayer bool
	}
	for _, tc := range []struct {
		name     string
		flexible bool
		second   []layer
		wantSID  int
	}{
		{"missing top layer", false, []layer{{0, 1, true, false}, {1, 1, true, true}, {2, 0, true, true}}, -1},
		{"upper layer only", false, []layer{{1, 1, true, false}}, 1},
		{"unreferenced lower layer lost", false, []layer{{0, 1, true, false}, {1, 0, true, false}, {2, 1, true, false}}, 2},
		{"flexible upper layer only", true, []layer{{2, 1, true, false}}, 2},
		{"flexible missing top layer", true, []layer{{0, 1, true, false}, {1, 0, true, true}}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stats := NewFrameStatistics(8)
			var seq uint16
			send := func(picture int, l layer, last bool) {
				pd := ss
				pd.SSResolutionPresent = 0
				if picture == 0 && l.sid == 0 {
					pd = ss
				}
				pd.L, pd.SID, pd.TL0PicIdx = 1, uint8(l.sid), uint8(picture)
				if tc.flexible {
					pd.I, pd.M, pd.F, pd.PictureID = 1, 1, 1, uint16(picture)
				}
				if l.predicted {
					pd.P = 1
					if tc.flexible {
						pd.NumRefs, pd.PDiff[0] = 1, 1
					}
				}
				if l.interLayer {
					pd.DBit = 1
				}
				pd.B = 1
				pd.E = 0
				if l.packets > 0 {
					pd.E = 1
				}
				stats.AcceptPacket(int64(1000+picture*40000+l.sid*100), seq, uint32(1000+picture*3600), 100, &pd, last && l.packets > 0)
				seq++
				if l.packets == 0 {
					seq++
				}
			}
			for sid := 0; sid < 3; sid++ {
				send(0, layer{sid, 1, false, false}, sid == 2)
			}
			for i, l := range tc.second {
				send(1, l, i == len(tc.second)-1)
			}
			if tc.wantSID < 0 {
				if stats.framesComplete != 1 || stats.framesLost != 0 || len(stats.pending) != 1 {
					t.Fatalf("picture without its marked top layer was finalized: complete=%d lost=%d pending=%d", stats.framesComplete, stats.framesLost, len(stats.pending))
				}
				return
			}
			var sample VideoQualitySample
			stats.TakeSample(&sample)
			if sample.FramesComplete != 2 || sample.FramesLost != 0 || int(sample.FrameSID) != tc.wantSID || sample.FrameWidth != ss.SSWidths[tc.wantSID] || sample.FrameHeight != ss.SSHeights[tc.wantSID] {
				t.Fatalf("decodable layers: %+v", sample)
			}
		})
	}
}
func TestFrameStatistics_SpatialReferenceContinuity(t *testing.T) {
	stats := NewFrameStatistics(64)
	var seq uint16
	var tl0 uint8
	feed := func(prediction string, missingSID int) {
		arrival, timestamp := int64(tl0)*250_000+1000, uint32(tl0)*22_500+1000
		for sid, kind := range prediction {
			pd := vp9.PayloadDescriptor{L: 1, B: 1, SID: uint8(sid), TL0PicIdx: tl0,
				SSResolutionPresent: 1, SSNumLayers: 3,
				SSWidths: [vp9.MaxSSLayers]uint16{480, 960, 1920}, SSHeights: [vp9.MaxSSLayers]uint16{270, 540, 1080}}
			if kind == 'P' {
				pd.P = 1
			}
			stats.AcceptPacket(arrival, seq, timestamp, 100, &pd, false)
			seq++
			if sid == missingSID {
				seq++
			}
			pd.B, pd.E = 0, 1
			stats.AcceptPacket(arrival+100, seq, timestamp, 100, &pd, sid == len(prediction)-1)
			seq++
		}
		tl0++
	}
	for i, step := range []struct {
		prediction string
		missingSID int
		wantSID    int
	}{
		{"KKK", -1, 2},
		{"PPP", 1, 2},
		{"PPP", -1, -1},
		{"K", -1, 0},
		{"PPP", -1, -1},
		{"PKK", -1, -1},
		{"KKK", 1, 2},
		{"PPP", -1, -1},
		{"K", -1, 0},
		{"KKK", -1, 2},
		{"PPP", -1, 2},
	} {
		complete := stats.framesComplete
		feed(step.prediction, step.missingSID)
		timestamp := uint32(tl0-1)*22_500 + 1000
		decodable, finalized := stats.frameComplete[timestamp]
		if !finalized || decodable != (step.wantSID >= 0) || (step.wantSID >= 0 && (int(stats.lastFrameSID) != step.wantSID || stats.framesComplete != complete+1)) {
			t.Fatalf("step %d %s: finalized=%v decodable=%v SID=%d readiness=%b, want SID %d", i, step.prediction, finalized, decodable, stats.lastFrameSID, stats.tl0Ready, step.wantSID)
		}
	}
}
func TestFrameStatistics_TL0ReferenceContinuity(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		tid, nextTL0, layerInfo, flexible uint8
		wantComplete                      int64
	}{
		{"wrap", 0, 0, 1, 0, 2},
		{"lost_base_picture", 0, 1, 1, 0, 1},
		{"enhancement_after_lost_base", 2, 0, 1, 0, 1},
		{"same_base_enhancement", 2, 255, 1, 0, 2},
		{"no_layer_indices", 0, 1, 0, 0, 2},
		{"flexible_mode", 0, 1, 1, 1, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stats := NewFrameStatistics(8)
			pd := vp9.PayloadDescriptor{I: tc.flexible, B: 1, E: 1, L: tc.layerInfo, F: tc.flexible, TL0PicIdx: 255}
			stats.AcceptPacket(1000, 0, 1000, 100, &pd, true)
			pd.P, pd.TID, pd.TL0PicIdx = 1, tc.tid, tc.nextTL0
			pd.PictureID, pd.NumRefs, pd.PDiff = 1, 1, [3]uint8{1}
			stats.AcceptPacket(41000, 1, 4600, 100, &pd, true)
			if stats.framesComplete != tc.wantComplete || stats.framesLost != 0 {
				t.Fatalf("complete=%d lost=%d readiness=%b", stats.framesComplete, stats.framesLost, stats.tl0Ready)
			}
			pd.P, pd.TID, pd.TL0PicIdx = 0, 0, tc.nextTL0+1
			pd.PictureID, pd.NumRefs, pd.PDiff = 2, 0, [3]uint8{}
			stats.AcceptPacket(81000, 2, 8200, 100, &pd, true)
			if stats.framesComplete != tc.wantComplete+1 || stats.framesLost != 2-tc.wantComplete || len(stats.pending) != 0 {
				t.Fatalf("complete base key did not recover reference continuity: complete=%d lost=%d", stats.framesComplete, stats.framesLost)
			}
		})
	}
}
func TestFrameStatistics_MissingEnhancementBeginPreservesBaseReference(t *testing.T) {
	for _, firstLayerInfo := range []uint8{0, 1} {
		t.Run(fmt.Sprintf("first_layer_info=%d", firstLayerInfo), func(t *testing.T) {
			stats := NewFrameStatistics(8)
			pd := vp9.PayloadDescriptor{L: 1, B: 1, E: 1, TL0PicIdx: 7}
			stats.AcceptPacket(1000, 0, 1000, 100, &pd, true)
			pd.P, pd.B, pd.E, pd.L, pd.TID = 1, 0, 0, firstLayerInfo, 2*firstLayerInfo
			stats.AcceptPacket(41000, 1, 4600, 100, &pd, false)
			pd.L, pd.TID, pd.E = 1, 2, 1
			stats.AcceptPacket(41100, 2, 4600, 100, &pd, true)
			pd.B, pd.TID, pd.TL0PicIdx = 1, 0, 8
			stats.AcceptPacket(241100, 3, 8200, 100, &pd, true)
			if stats.framesComplete != 2 || stats.framesLost != 1 {
				t.Fatalf("enhancement loss broke base reference: complete=%d lost=%d readiness=%v", stats.framesComplete, stats.framesLost, stats.tl0Ready)
			}
		})
	}
}

func TestFrameStatistics_ReorderedBeginPreservesLayerMetadata(t *testing.T) {
	stats := NewFrameStatistics(8)
	pd := vp9.PayloadDescriptor{L: 1, B: 1, E: 1, TL0PicIdx: 7}
	stats.AcceptPacket(1000, 0, 1000, 100, &pd, true)
	pd.P, pd.B, pd.TID = 1, 0, 2
	stats.AcceptPacket(41000, 2, 4600, 100, &pd, true)
	pd.L, pd.B, pd.E, pd.TID = 0, 1, 0, 0
	stats.AcceptPacket(41100, 1, 4600, 100, &pd, false)
	pd.L, pd.E, pd.TL0PicIdx = 1, 1, 8
	stats.AcceptPacket(81000, 3, 8200, 100, &pd, true)
	if stats.framesComplete != 3 || stats.framesLost != 0 {
		t.Fatalf("reordered B overwrote layer metadata: complete=%d lost=%d", stats.framesComplete, stats.framesLost)
	}
}

func TestFrameStatistics_PendingPictureLimit(t *testing.T) {
	for _, maxPending := range []int{32, tuning.Default().Receiver.MaxPendingPictures} {
		r := tuning.Default().Receiver
		r.MaxPendingPictures = maxPending
		stats := NewTunedFrameStatistics(8, r)
		pd := vp9.PayloadDescriptor{P: 1, B: 1}
		pictures := maxPending + 68
		for i := 0; i < pictures; i++ {
			stats.AcceptPacket(1000+int64(i), uint16(i), uint32(i*3600), 100, &pd, false)
			if len(stats.pending) > maxPending || len(stats.frameComplete) > stats.bufferSize {
				t.Fatalf("unbounded tracking: pending=%d finalized=%d", len(stats.pending), len(stats.frameComplete))
			}
		}
		if stats.framesLost != 68 {
			t.Fatalf("picture eviction at %d: lost=%d, want 68", maxPending, stats.framesLost)
		}
	}
}
func TestFrameStatistics_ReorderedPictureCompletesBeforeDeadline(t *testing.T) {
	stats := NewFrameStatistics(8)
	pd := vp9.PayloadDescriptor{B: 1}
	stats.AcceptPacket(1000, 0, 1000, 100, &pd, false)
	pd.B, pd.E = 0, 1
	stats.AcceptPacket(1100, 2, 1000, 100, &pd, true)
	pd.P = 1
	pd.B, pd.E = 1, 1
	stats.AcceptPacket(41000, 3, 4600, 100, &pd, true)
	if stats.framesComplete != 0 || stats.framesLost != 0 {
		t.Fatalf("newer picture bypassed pending base picture: complete=%d lost=%d", stats.framesComplete, stats.framesLost)
	}
	before := stats.frameJitterQ4
	pd.B, pd.E = 0, 0
	stats.AcceptPacket(42000, 1, 1000, 100, &pd, false)
	if stats.framesComplete != 2 || stats.framesLost != 0 || stats.frameJitterQ4 != before {
		t.Fatalf("reordered picture was not recovered: complete=%d lost=%d jitter_q4=%d", stats.framesComplete, stats.framesLost, stats.frameJitterQ4)
	}
}

func TestFrameStatistics_CountsLateAndDuplicateBytes(t *testing.T) {
	stats := NewFrameStatistics(2)
	pd := vp9.PayloadDescriptor{B: 1, E: 1}
	stats.AcceptPacket(1000, 0, 1000, 100, &pd, true)
	pd.P, pd.E = 1, 0
	stats.AcceptPacket(101000, 1, 10000, 200, &pd, false)
	stats.AcceptPacket(201000, 1, 10000, 200, &pd, false)
	pd.B, pd.E = 0, 1
	stats.AcceptPacket(301000, 2, 10000, 300, &pd, true)
	var before, after VideoQualitySample
	stats.TakeSample(&before)
	if before.Sample.TotalBytes != 800 || before.FramesComplete != 2 {
		t.Fatalf("pending duplicate accounting: %+v", before)
	}
	stats.EndSample()
	stats.AcceptPacket(501000, 0, 1000, 1000, &pd, true)
	stats.AcceptPacket(1001000, 2, 10000, 1200, &pd, true)
	stats.TakeSample(&after)
	if after.Sample.TotalBytes != 2200 || after.Sample.FirstPacketClientReadTime != 501000 || after.Sample.LastPacketClientReadTime != 1001000 {
		t.Fatalf("late packet sample accounting: %+v", after.Sample)
	}
	if after.IntervalBitrate != 24000 || after.IntervalFPS != 2 || after.IntervalStartUS != 1000 || after.IntervalEndUS != 1001000 {
		t.Fatalf("late packet interval accounting: %+v", after)
	}
	before.SequenceNo++
	before.Sample = after.Sample
	before.IntervalBitrate, before.IntervalFPS = after.IntervalBitrate, after.IntervalFPS
	before.IntervalStartUS, before.IntervalEndUS = after.IntervalStartUS, after.IntervalEndUS
	if before.String() != after.String() {
		t.Fatalf("late packet changed picture, jitter, or ring stats: before=%s after=%s", before.String(), after.String())
	}
	pd.SID = maxLayerSpatialID + 1
	stats.AcceptPacket(2001000, 3, 10000, 500, &pd, true)
	stats.TakeSample(&before)
	if before.Sample.TotalBytes != 2700 || before.Sample.LastPacketClientReadTime != 2001000 || before.IntervalBitrate != 4000 || before.IntervalFPS != 0 || before.IntervalStartUS != 1001000 || before.IntervalEndUS != 2001000 {
		t.Fatalf("invalid packet bytes were not counted: %+v", before)
	}
	before.Sample = after.Sample
	before.IntervalBitrate, before.IntervalFPS = after.IntervalBitrate, after.IntervalFPS
	before.IntervalStartUS, before.IntervalEndUS = after.IntervalStartUS, after.IntervalEndUS
	if before.String() != after.String() {
		t.Fatalf("invalid packet changed picture, jitter, or ring stats: before=%s after=%s", after.String(), before.String())
	}
}

func TestFrameStatistics_IntervalTimesSurviveSamplePublishing(t *testing.T) {
	stats := NewFrameStatistics(8)
	pd := vp9.PayloadDescriptor{B: 1, E: 1}
	stats.AcceptPacket(1000, 0, 1000, 100, &pd, true)
	stats.EndSample()
	pd.P = 1
	stats.AcceptPacket(1001000, 1, 91000, 200, &pd, true)
	var sample VideoQualitySample
	stats.TakeSample(&sample)
	if sample.IntervalBitrate != 2400 || sample.IntervalFPS != 2 || sample.IntervalStartUS != 1000 || sample.IntervalEndUS != 1001000 {
		t.Fatalf("closing complete picture was not included: %+v", sample)
	}
	stats.EndSample()
	stats.AcceptPacket(1501000, 2, 136000, 300, &pd, true)
	stats.TakeSample(&sample)
	if sample.IntervalBitrate != 2400 || sample.IntervalFPS != 2 || sample.IntervalStartUS != 1000 || sample.IntervalEndUS != 1001000 {
		t.Fatalf("publishing sample changed completed interval: %+v", sample)
	}
	stats.EndSample()
	stats.AcceptPacket(2201000, 3, 199000, 400, &pd, true)
	stats.TakeSample(&sample)
	if math.Abs(float64(sample.IntervalBitrate)-5600/1.2) > 0.01 || math.Abs(float64(sample.IntervalFPS)-2/1.2) > 0.0001 || sample.IntervalStartUS != 1001000 || sample.IntervalEndUS != 2201000 {
		t.Fatalf("next interval did not preserve precise bounds: %+v", sample)
	}
	if sample.Sample.TotalBytes != 400 || sample.Sample.FirstPacketClientReadTime != 2201000 || sample.Sample.LastPacketClientReadTime != 2201000 {
		t.Fatalf("independent sample window: %+v", sample.Sample)
	}
}

func TestFrameStatistics_JoiningMidGOPWaitsForKeyPicture(t *testing.T) {
	stats := NewFrameStatistics(2)
	var requests []int64
	stats.SetOnFrameLost(func(now int64) { requests = append(requests, now) })
	pd := vp9.PayloadDescriptor{P: 1, B: 1, SSNumLayers: 1, SSResolutionPresent: 1,
		SSWidths: [vp9.MaxSSLayers]uint16{480}, SSHeights: [vp9.MaxSSLayers]uint16{270}}
	stats.AcceptPacket(1000, 0, 1000, 100, &pd, false)
	if len(requests) != 0 || stats.hasAssembledFrame {
		t.Fatalf("first incomplete packet triggered startup request: %v", requests)
	}
	pd.B, pd.E = 0, 1
	stats.AcceptPacket(1100, 1, 1000, 100, &pd, true)
	if len(requests) != 1 || requests[0] != 1100000 {
		t.Fatalf("first assembled non-key frame did not request a key picture immediately: %v", requests)
	}
	pd.B = 1
	stats.AcceptPacket(200999, 2, 19000, 100, &pd, true)
	if len(requests) != 1 {
		t.Fatalf("startup timer fired before 200 ms after the first packet: %v", requests)
	}
	stats.AcceptPacket(201000, 3, 22600, 100, &pd, true)
	if len(requests) != 2 || requests[1] != 201000000 {
		t.Fatalf("startup timer did not fire 200 ms after the first packet: %v", requests)
	}
	var sample VideoQualitySample
	stats.TakeSample(&sample)
	if sample.FramesComplete != 0 || sample.FramesLost != 3 || sample.DecoderBufferFPS != 0 || sample.DecoderSmoothFPS != 0 || sample.IntervalFPS != 0 || sample.FrameWidth != 0 || sample.FrameHeight != 0 {
		t.Fatalf("dependent pictures decoded before a key picture: sample=%+v requests=%v", sample, requests)
	}
	pd.P, pd.E = 0, 0
	stats.AcceptPacket(241100, 4, 26200, 100, &pd, false)
	pd.B, pd.E = 0, 1
	stats.AcceptPacket(241200, 5, 26200, 100, &pd, true)
	pd.P, pd.B = 1, 1
	stats.AcceptPacket(501100, 6, 49600, 100, &pd, true)
	stats.TakeSample(&sample)
	if sample.FramesComplete != 2 || sample.FramesLost != 3 || sample.FrameWidth != 480 || sample.FrameHeight != 270 || len(requests) != 2 {
		t.Fatalf("complete key picture did not start decoding: sample=%+v requests=%v", sample, requests)
	}
}
func TestFrameStatistics_StartupKeyframeRequestTimeout(t *testing.T) {
	stats := NewFrameStatistics(32)
	var requests []int64
	stats.SetOnFrameLost(func(now int64) { requests = append(requests, now) })
	pd := vp9.PayloadDescriptor{P: 1, B: 1}
	for i := 0; i < 33; i++ {
		stats.AcceptPacket(1000+int64(i)*1000, uint16(i), uint32(1000+i*3600), 100, &pd, false)
	}
	if len(requests) != 0 || stats.hasAssembledFrame || stats.framesLost != 0 || len(stats.pending) != 33 {
		t.Fatalf("incomplete pictures triggered a startup request: requests=%v lost=%d pending=%d", requests, stats.framesLost, len(stats.pending))
	}
	pd.B = 0
	stats.AcceptPacket(200999, 33, 116200, 100, &pd, false)
	if len(requests) != 0 {
		t.Fatalf("startup timeout requested before 200 ms: %v", requests)
	}
	stats.AcceptPacket(201000, 34, 116200, 100, &pd, false)
	stats.AcceptPacket(400999, 35, 116200, 100, &pd, false)
	if len(requests) != 1 || requests[0] != 201000000 {
		t.Fatalf("startup timeout was not delayed or throttled: %v", requests)
	}
	stats.AcceptPacket(401000, 36, 116200, 100, &pd, false)
	if len(requests) != 2 || requests[1] != 401000000 {
		t.Fatalf("startup timeout did not repeat after 200 ms: %v", requests)
	}
}

func TestFrameStatistics_StartupKeyframeRequestAtZero(t *testing.T) {
	stats := NewFrameStatistics(2)
	var requests []int64
	stats.SetOnFrameLost(func(now int64) { requests = append(requests, now) })
	pd := vp9.PayloadDescriptor{P: 1, B: 1, E: 1}
	stats.AcceptPacket(0, 0, 1000, 100, &pd, true)
	stats.AcceptPacket(199999, 1, 19000, 100, &pd, true)
	if len(requests) != 1 || requests[0] != 0 {
		t.Fatalf("startup request at zero was not throttled: %v", requests)
	}
	stats.AcceptPacket(200000, 2, 22600, 100, &pd, true)
	if len(requests) != 2 || requests[1] != 200000000 {
		t.Fatalf("startup request at zero did not repeat after 200 ms: %v", requests)
	}
}

func TestFrameStatistics_StartupKeyframeRequestOnFirstAssembledFrame(t *testing.T) {
	for _, tc := range []struct {
		marker bool
		key    bool
	}{{false, false}, {true, false}, {false, true}, {true, true}} {
		t.Run(fmt.Sprintf("marker=%t/key=%t", tc.marker, tc.key), func(t *testing.T) {
			stats := NewFrameStatistics(8)
			var requests []int64
			stats.SetOnFrameLost(func(now int64) { requests = append(requests, now) })
			pd := vp9.PayloadDescriptor{P: 1, E: 1}
			stats.AcceptPacket(1000, 0, 1000, 100, &pd, true)
			pd.B = 1
			if tc.key {
				pd.P = 0
			}
			stats.AcceptPacket(41000, 1, 4600, 100, &pd, tc.marker)
			pd.P = 1
			stats.AcceptPacket(42000, 2, 8200, 100, &pd, true)
			if tc.key && len(requests) != 0 {
				t.Fatalf("assembled key frame triggered an immediate startup request: %v", requests)
			}
			if !tc.key && (len(requests) != 1 || requests[0] != 41000000) {
				t.Fatalf("first assembled delta frame did not request once at once: %v", requests)
			}
			if tc.key && tc.marker {
				if stats.framesComplete != 2 || stats.framesLost != 1 || len(stats.pending) != 0 {
					t.Fatalf("decodable key did not drop the incomplete picture: complete=%d lost=%d pending=%v", stats.framesComplete, stats.framesLost, stats.pendingOrder)
				}
				return
			}
			if stats.framesComplete != 0 || stats.framesLost != 0 || stats.pendingOrder[0] != 1000 {
				t.Fatalf("undecodable pictures changed finalization: complete=%d lost=%d pending=%v", stats.framesComplete, stats.framesLost, stats.pendingOrder)
			}
		})
	}
}
