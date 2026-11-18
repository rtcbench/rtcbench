package gcc

import (
	"encoding/binary"
	"errors"
	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/rtcbench/rtcbench/pkg/tuning"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestQueuedRepairsGoAheadOfMediaAndCloseCancelsBoth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _ := NewBandwidthEstimator(100_000, 1_000_000)
		writes := make(chan uint32, 8)
		writer := e.AddStream(&interceptor.StreamInfo{SSRC: 1, SSRCRetransmission: 2}, interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
			writes <- h.SSRC
			return len(p), nil
		}))
		for seq := 0; seq < 3; seq++ {
			if _, err := writer.Write(&rtp.Header{SSRC: 1, SequenceNumber: uint16(seq)}, make([]byte, 21000), nil); err != nil {
				t.Fatal(err)
			}
		}
		results := make(chan error, 3)
		for seq := range 3 {
			go func() {
				payload := make([]byte, 1000)
				payload[1] = byte(seq)
				_, err := writer.Write(&rtp.Header{SSRC: 2}, payload, nil)
				results <- err
			}()
		}
		synctest.Wait()
		if len(writes) != 3 {
			t.Fatal("repairs bypassed media debt")
		}
		before := time.Now()
		if _, err := writer.Write(&rtp.Header{SSRC: 1, SequenceNumber: 3}, make([]byte, 100), nil); err != nil {
			t.Fatal(err)
		}
		if time.Now() == before || len(writes) != 7 {
			t.Fatal("media went ahead of queued retransmissions")
		}
		for range 3 {
			<-writes
		}
		for i := range 4 {
			if ssrc := <-writes; (i < 3) != (ssrc == 2) {
				t.Fatalf("write %d on SSRC %d: retransmissions must leave before the next media packet", i, ssrc)
			}
		}
		for range 3 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		if _, err := writer.Write(&rtp.Header{SSRC: 1, SequenceNumber: 4}, make([]byte, 21000), nil); err != nil {
			t.Fatal(err)
		}
		<-writes
		for seq := range 3 {
			go func() {
				payload := make([]byte, 1000)
				payload[1] = byte(3 + seq)
				_, err := writer.Write(&rtp.Header{SSRC: 2}, payload, nil)
				results <- err
			}()
		}
		synctest.Wait()
		media := make(chan error, 1)
		go func() {
			_, err := writer.Write(&rtp.Header{SSRC: 1, SequenceNumber: 5}, make([]byte, 100), nil)
			media <- err
		}()
		synctest.Wait()
		before = time.Now()
		if err := e.Close(); err != nil {
			t.Fatal(err)
		}
		if err := e.Close(); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if <-media == nil {
			t.Fatal("close allowed media waiting behind a retransmission")
		}
		for range 3 {
			if <-results == nil {
				t.Fatal("close allowed a pending repair")
			}
		}
		if time.Now() != before || len(writes) != 0 {
			t.Fatal("close did not cancel the waits immediately")
		}
	})
}

func TestRetransmissionRateLimiterCapsRepairsAtTheTarget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := tuning.Default()
		w.Pacing.Factor = 100
		e, _ := NewTunedBandwidthEstimator(&w, 100_000, 1_000_000)
		defer e.Close()
		var repairs []uint16
		var sentAt []time.Duration
		start := time.Now()
		writer := e.AddStream(&interceptor.StreamInfo{SSRC: 1, SSRCRetransmission: 2}, interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
			if h.SSRC == 2 {
				repairs = append(repairs, binary.BigEndian.Uint16(p))
				sentAt = append(sentAt, time.Since(start))
			}
			return h.MarshalSize() + len(p), nil
		}))
		repair := func(original uint16) {
			t.Helper()
			payload := make([]byte, 2+1250-12)
			binary.BigEndian.PutUint16(payload, original)
			if _, err := writer.Write(&rtp.Header{Version: 2, SSRC: 2}, payload, nil); err != nil {
				t.Fatal(err)
			}
		}
		for original := range uint16(3) {
			repair(original)
		}
		time.Sleep(time.Millisecond)
		repair(3)
		time.Sleep(599 * time.Millisecond)
		for original := uint16(4); original < 10; original++ {
			repair(original)
			time.Sleep(time.Millisecond)
		}
		if want := []uint16{0, 1, 2, 4, 5}; !slices.Equal(repairs, want) {
			t.Fatalf("retransmissions %v, want %v", repairs, want)
		}
		repairs, sentAt = nil, nil
		time.Sleep(time.Second)
		start = time.Now()
		for original := uint16(100); original < 140; original++ {
			repair(original)
			time.Sleep(50 * time.Millisecond)
		}
		if len(repairs) < 15 || len(repairs) > 21 {
			t.Fatalf("%d of 40 retransmissions over 2 s at a 100 kbps target", len(repairs))
		}
		for i := range sentAt {
			count := 0
			for j := i; j < len(sentAt) && sentAt[j]-sentAt[i] < 500*time.Millisecond; j++ {
				count++
			}
			if count*1250*8*2 > 100_000+1250*8*2 {
				t.Fatalf("%d retransmissions within 500 ms from %v", count, sentAt[i])
			}
		}
	})
}

func TestConcurrentRepairsRespectSharedWireBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _ := NewBandwidthEstimator(100_000, 1_000_000)
		defer e.Close()
		writes := make(chan time.Time, 40)
		writer := e.AddStream(&interceptor.StreamInfo{SSRC: 1, SSRCRetransmission: 2}, interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
			if h.SSRC == 2 {
				writes <- time.Now()
			}
			return len(p), nil
		}))
		for seq := 0; seq < 30; seq++ {
			if _, err := writer.Write(&rtp.Header{SSRC: 1, SequenceNumber: uint16(seq)}, make([]byte, 2100), nil); err != nil {
				t.Fatal(err)
			}
		}
		start := time.Now()
		var done sync.WaitGroup
		for seq := range 30 {
			done.Add(1)
			go func() {
				defer done.Done()
				payload := make([]byte, 1000)
				payload[1] = byte(seq)
				if _, err := writer.Write(&rtp.Header{SSRC: 2, SequenceNumber: uint16(seq)}, payload, nil); err != nil {
					t.Error(err)
				}
			}()
		}
		done.Wait()
		if len(writes) != 30 {
			t.Fatalf("repairs=%d", len(writes))
		}
		first := <-writes
		last := first
		for len(writes) > 0 {
			at := <-writes
			if at.Before(last) {
				t.Fatal("repair writes reordered")
			}
			last = at
		}
		if first.Sub(start) < 500*time.Millisecond {
			t.Fatal("repair ignored prior media debt")
		}
		minimum := time.Duration(float64(28*1012*8)*float64(time.Second)/110_000) - 40*time.Millisecond
		if last.Sub(first) < minimum {
			t.Fatalf("concurrent repairs escaped pacing: span=%v minimum=%v", last.Sub(first), minimum)
		}
	})
}

func TestSameSSRCRepairUsesOriginalPacketIdentity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _ := NewBandwidthEstimator(100_000, 1_000_000)
		defer e.Close()
		writes := make(chan time.Time, 8)
		writer := e.AddStream(&interceptor.StreamInfo{SSRC: 1}, interceptor.RTPWriterFunc(func(_ *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
			writes <- time.Now()
			return len(p), nil
		}))
		header := &rtp.Header{Version: 2, SSRC: 1, SequenceNumber: 42, Timestamp: 90000}
		header.SetExtension(3, []byte{0, 1})
		if _, err := writer.Write(header, make([]byte, 63000), nil); err != nil {
			t.Fatal(err)
		}
		start := <-writes
		if _, err := writer.Write(header, make([]byte, 63000), nil); err != nil {
			t.Fatal(err)
		}
		if (<-writes).Sub(start) != 500*time.Millisecond {
			t.Fatal("same-SSRC repair bypassed shared pacing")
		}
		header.Timestamp++
		before := time.Now()
		if _, err := writer.Write(header, make([]byte, 1000), nil); err != nil {
			t.Fatal(err)
		}
		if <-writes != before {
			t.Fatal("new timestamp was mistaken for a retransmission")
		}
	})
}

func TestPacedRepairGetsTransportSequenceAtSendTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _ := NewTunedBandwidthEstimator(withoutProbing(), 1_000_000, 2_000_000)
		defer e.Close()
		sequences := make(chan uint16, 3)
		writer := e.AddStream(&interceptor.StreamInfo{SSRC: 1, SSRCRetransmission: 2, RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{ID: 3, URI: "http://www.ietf.org/id/draft-holmer-rmcat-transport-wide-cc-extensions-01"}}}, interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
			raw := h.GetExtension(3)
			sequences <- uint16(raw[0])<<8 | uint16(raw[1])
			return len(p), nil
		}))
		start := time.Now()
		original := &rtp.Header{Version: 2, SSRC: 1, SequenceNumber: 42}
		if _, err := writer.Write(original, make([]byte, 63000), nil); err != nil {
			t.Fatal(err)
		}
		if len(original.GetExtension(3)) != 0 {
			t.Fatal("transport extension changed caller's header")
		}
		done := make(chan error, 1)
		go func() { _, err := writer.Write(&rtp.Header{Version: 2, SSRC: 2}, make([]byte, 1000), nil); done <- err }()
		synctest.Wait()
		if _, err := writer.Write(&rtp.Header{Version: 2, SSRC: 1, SequenceNumber: 43}, make([]byte, 1000), nil); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		for want := uint16(0); want < 3; want++ {
			if got := <-sequences; got != want {
				t.Fatalf("wire transport order: got%d want%d", got, want)
			}
		}
		e.mu.Lock()
		sent := e.epoch.Add(e.history.get(2).sent)
		e.mu.Unlock()
		if sent.Sub(start) < 200*time.Millisecond {
			t.Fatal("transport history predates repair pacing")
		}
	})
}

func TestPendingRepairsCoalesceAndRetryWithFreshRTXSequence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _ := NewBandwidthEstimator(100_000, 1_000_000)
		defer e.Close()
		repairs := make(chan uint16, 8)
		writer := e.AddStream(&interceptor.StreamInfo{SSRC: 1, SSRCRetransmission: 2}, interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
			if h.SSRC == 2 {
				repairs <- h.SequenceNumber
			}
			return len(p), nil
		}))
		if _, err := writer.Write(&rtp.Header{SSRC: 1, SequenceNumber: 7, Timestamp: 90000}, make([]byte, 63000), nil); err != nil {
			t.Fatal(err)
		}
		header := &rtp.Header{SSRC: 2, SequenceNumber: 65000, Timestamp: 90000}
		var done sync.WaitGroup
		for range 5 {
			done.Add(1)
			go func() {
				defer done.Done()
				if _, err := writer.Write(header, []byte{0, 7, 1}, nil); err != nil {
					t.Error(err)
				}
			}()
		}
		done.Wait()
		if len(repairs) != 1 || <-repairs != 65000 {
			t.Fatal("queued duplicate repairs were transmitted")
		}
		if _, err := writer.Write(header, []byte{0, 7, 1}, nil); err != nil {
			t.Fatal(err)
		}
		if len(repairs) != 0 {
			t.Fatal("repair retried while the previous transmission was still in flight")
		}
		time.Sleep(e.measuredRTT() + 5*time.Millisecond)
		if _, err := writer.Write(header, []byte{0, 7, 1}, nil); err != nil {
			t.Fatal(err)
		}
		if len(repairs) != 1 || <-repairs != 65001 {
			t.Fatal("later retry was suppressed or reused RTX sequence")
		}
		if header.SequenceNumber != 65000 {
			t.Fatal("repair changed cached header")
		}
	})
}

func TestReceiverReportRTTIncludesCompactTimestampWrap(t *testing.T) {
	e, _ := NewBandwidthEstimator(1_000_000, 2_000_000)
	defer e.Close()
	now := time.Date(1900, time.January, 1, 18, 12, 16, 0, time.UTC)
	e.now = func() time.Time { return now }
	e.AddStream(&interceptor.StreamInfo{SSRC: 1}, nil)
	rr := func(r rtcp.ReceptionReport) {
		t.Helper()
		if err := e.WriteRTCP([]rtcp.Packet{&rtcp.ReceiverReport{Reports: []rtcp.ReceptionReport{r}}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	rr(rtcp.ReceptionReport{SSRC: 1, LastSenderReport: 0xffff4000, Delay: 32768})
	if e.rtt != 250*time.Millisecond || !e.hasRTT || e.aimd.rtt != 250*time.Millisecond {
		t.Fatalf("wrapped compact NTP RTT=%v", e.rtt)
	}
	for _, ignored := range []rtcp.ReceptionReport{{SSRC: 1, Delay: 1}, {SSRC: 2, LastSenderReport: 0xffff4000, Delay: 1}} {
		rr(ignored)
		if e.rtt != 250*time.Millisecond {
			t.Fatal("report without LSR or for another SSRC replaced the RTT")
		}
	}
	for _, negative := range []rtcp.ReceptionReport{{SSRC: 1, LastSenderReport: 1}, {SSRC: 1, LastSenderReport: 0xffff4000, Delay: 65536}} {
		rr(negative)
		if e.rtt != time.Millisecond {
			t.Fatalf("negative interval: RTT=%v, want 1 ms", e.rtt)
		}
	}
	rr(rtcp.ReceptionReport{SSRC: 1, LastSenderReport: 0xffff4000, Delay: 49152 - 99})
	if e.rtt != 2*time.Millisecond {
		t.Fatalf("RTT not rounded to whole milliseconds: %v", e.rtt)
	}
	e.remember(0, now.Add(-time.Millisecond), 100)
	if err := e.WriteRTCP([]rtcp.Packet{received(0, 250)}, nil); err != nil {
		t.Fatal(err)
	}
	if e.rtt != 2*time.Millisecond {
		t.Fatal("TWCC feedback age replaced RTCP round-trip time")
	}
}

func TestFailedRepairDoesNotDelayRetry(t *testing.T) {
	e, _ := NewBandwidthEstimator(1_000_000, 2_000_000)
	defer e.Close()
	repairs := 0
	failed := errors.New("wire write failed")
	writer := e.AddStream(&interceptor.StreamInfo{SSRC: 1, SSRCRetransmission: 2}, interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
		if h.SSRC == 2 {
			repairs++
			if repairs == 1 {
				return 0, failed
			}
		}
		return len(p), nil
	}))
	if _, err := writer.Write(&rtp.Header{SSRC: 1, SequenceNumber: 7}, []byte{1}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(&rtp.Header{SSRC: 2}, []byte{0, 7, 1}, nil); !errors.Is(err, failed) {
		t.Fatalf("missing wire error: %v", err)
	}
	if _, err := writer.Write(&rtp.Header{SSRC: 2}, []byte{0, 7, 1}, nil); err != nil {
		t.Fatal(err)
	}
	if repairs != 2 {
		t.Fatal("failed wire write suppressed immediate repair retry")
	}
}
