package gcc

import (
	"encoding/binary"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

type simArrival struct {
	seq uint16
	at  time.Time
}

type simLink struct {
	mu          sync.Mutex
	capacity    float64
	delay       time.Duration
	busyUntil   time.Time
	arrivals    []simArrival
	epoch       time.Time
	wire        []wirePacket
	sentAt      []time.Time
	transportID uint8
}

func (l *simLink) write(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	size := h.MarshalSize() + len(p) + int(h.PaddingSize)
	now := time.Now()
	start := now
	if l.busyUntil.After(start) {
		start = l.busyUntil
	}
	l.busyUntil = start.Add(time.Duration(float64(size*8) / l.capacity * float64(time.Second)))
	if raw := h.GetExtension(l.transportID); len(raw) == 2 {
		l.arrivals = append(l.arrivals, simArrival{binary.BigEndian.Uint16(raw), l.busyUntil.Add(l.delay)})
	}
	l.wire = append(l.wire, wirePacket{h.Clone(), append([]byte(nil), p...)})
	l.sentAt = append(l.sentAt, now)
	return size, nil
}

func (l *simLink) feedback(now time.Time) *rtcp.TransportLayerCC {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for n < len(l.arrivals) && !l.arrivals[n].at.After(now) {
		n++
	}
	if n == 0 {
		return nil
	}
	due := l.arrivals[:n]
	ref := due[0].at.Sub(l.epoch).Microseconds() / 64_000
	fb := &rtcp.TransportLayerCC{BaseSequenceNumber: due[0].seq, PacketStatusCount: uint16(n), ReferenceTime: uint32(ref),
		PacketChunks: []rtcp.PacketStatusChunk{&rtcp.RunLengthChunk{PacketStatusSymbol: rtcp.TypeTCCPacketReceivedSmallDelta, RunLength: uint16(n)}}}
	last := ref * 64_000
	for _, a := range due {
		at := a.at.Sub(l.epoch).Microseconds() / 250 * 250
		fb.RecvDeltas = append(fb.RecvDeltas, &rtcp.RecvDelta{Type: rtcp.TypeTCCPacketReceivedSmallDelta, Delta: at - last})
		last = at
	}
	l.arrivals = append(l.arrivals[:0], l.arrivals[n:]...)
	return fb
}

func runProbingLink(t *testing.T, capacity float64, duration time.Duration) (*BandwidthEstimator, *ProbeLog, *simLink) {
	t.Helper()
	e, err := NewBandwidthEstimator(300_000, 1_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	log := &ProbeLog{}
	e.LogProbes(log)
	link := &simLink{capacity: capacity, delay: 20 * time.Millisecond, epoch: time.Now(), transportID: 5}
	writer := e.AddStream(rtxInfo(), interceptor.RTPWriterFunc(link.write))
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(33 * time.Millisecond)
		defer ticker.Stop()
		for seq := uint16(1); ; seq++ {
			if _, err := writer.Write(&rtp.Header{Version: 2, SSRC: 1, PayloadType: 96, SequenceNumber: seq, Timestamp: uint32(seq) * 3000}, make([]byte, 1100), nil); err != nil {
				return
			}
			select {
			case <-ticker.C:
			case <-done:
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case now := <-ticker.C:
				if fb := link.feedback(now); fb != nil {
					if err := e.WriteRTCP([]rtcp.Packet{fb}, nil); err != nil {
						return
					}
				}
			case <-done:
				return
			}
		}
	}()
	time.Sleep(duration)
	close(done)
	wg.Wait()
	e.Close()
	synctest.Wait()
	return e, log, link
}

func TestProbingStartsWithChromiumsInitialClusters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, log, link := runProbingLink(t, 50_000_000, 100*time.Millisecond)
		if len(log.Clusters) < 2 || log.Clusters[0].RateBps != 900_000 || log.Clusters[1].RateBps != 1_800_000 || !log.Clusters[0].At.Equal(start) {
			t.Fatalf("initial clusters %+v", log.Clusters)
		}
		if !link.sentAt[0].Equal(start) || link.wire[0].header.SSRC != 1 {
			t.Fatal("first packet is not the media packet that starts probing")
		}
		for _, c := range log.Clusters[:2] {
			var ticks []ProbeTick
			bytes := 0
			for _, tick := range log.Ticks {
				if tick.ID == c.ID {
					ticks = append(ticks, tick)
					bytes += tick.Bytes
				}
			}
			if len(ticks) < 5 || bytes < c.MinBytes {
				t.Fatalf("cluster %d: %d probes, %d bytes", c.ID, len(ticks), bytes)
			}
			sent := 0
			for _, tick := range ticks[:len(ticks)-1] {
				sent += tick.Bytes
			}
			elapsed := ticks[len(ticks)-1].At.Sub(ticks[0].At)
			if rate := float64(sent*8) / elapsed.Seconds(); rate < 0.9*c.RateBps || rate > 1.1*c.RateBps {
				t.Fatalf("cluster %d sent at %.0f bps over %v", c.ID, rate, elapsed)
			}
		}
		padding := 0
		for _, p := range log.Packets {
			if p.ID == 1 && p.Padding {
				padding++
			}
		}
		if padding < 4 {
			t.Fatalf("900 kbps cluster has %d padding packets", padding)
		}
	})
}

func TestProbesRaiseTheEstimateToTheProbingLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, log, _ := runProbingLink(t, 50_000_000, time.Second)
		var rates []float64
		for _, c := range log.Clusters {
			rates = append(rates, c.RateBps)
		}
		if len(rates) != 4 || rates[2] < 3_200_000 || rates[2] > 4_000_000 || rates[3] != 5_000_000 {
			t.Fatalf("clusters %v, want 0.9 and 1.8 Mbps, 2 x the 1.8 Mbps result, then the 5 Mbps limit", rates)
		}
		if target := e.GetTargetBitrate(); target < 4_500_000 {
			t.Fatalf("target %d after the probes", target)
		}
	})
}

func TestProbeFindsTheBottleneck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, log, _ := runProbingLink(t, 1_000_000, time.Second)
		if len(log.Clusters) != 2 {
			t.Fatalf("%d clusters on a 1 Mbps link", len(log.Clusters))
		}
		if target := e.GetTargetBitrate(); target < 800_000 || target > 1_050_000 {
			t.Fatalf("target %d on a 1 Mbps link", target)
		}
	})
}

func TestProbingOffKeepsTheStartRate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, err := NewTunedBandwidthEstimator(withoutProbing(), 300_000, 1_000_000_000)
		if err != nil {
			t.Fatal(err)
		}
		defer e.Close()
		link := &simLink{capacity: 50_000_000, epoch: time.Now(), transportID: 5}
		writer := e.AddStream(rtxInfo(), interceptor.RTPWriterFunc(link.write))
		writeMedia(t, writer, 1, 1200)
		time.Sleep(100 * time.Millisecond)
		if len(link.wire) != 1 || e.probes.wake != nil {
			t.Fatalf("%d packets sent with probing off", len(link.wire))
		}
	})
}

func TestPaddingForwardsTheMaxAllocatedBitrate(t *testing.T) {
	var padding Padding
	padding.SetMaxAllocatedBitrate(4_503_000)
	e, err := NewBandwidthEstimator(300_000, 1_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.PadThrough(&padding)
	e.AddStream(rtxInfo(), interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) { return len(p), nil }))
	for _, want := range []float64{4_503_000, 2_084_000} {
		e.mu.Lock()
		got, maximum := e.probes.controller.maxTotalAllocated, e.probes.controller.maximum
		e.mu.Unlock()
		if got != want || maximum != 5_000_000 {
			t.Fatalf("max allocated %.0f, want %.0f; probing maximum %.0f", got, want, maximum)
		}
		padding.SetMaxAllocatedBitrate(2_084_000)
	}
}
