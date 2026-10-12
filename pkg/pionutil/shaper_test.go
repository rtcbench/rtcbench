package pionutil

import (
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestPacketSchedulerVariesJitter(t *testing.T) {
	profile := &ImpairmentProfile{
		Name:         "jittery",
		BaseLatency:  20 * time.Millisecond,
		JitterStddev: 8 * time.Millisecond,
		Seed:         7,
	}

	delivered := make(chan time.Time, 8)
	scheduler := newPacketScheduler(profile, "test/downlink", func([]byte) {
		delivered <- time.Now()
	})
	defer scheduler.Close()

	delays := make([]time.Duration, 8)
	for i := range delays {
		started := time.Now()
		scheduler.Enqueue([]byte("ping"))
		select {
		case at := <-delivered:
			delays[i] = at.Sub(started)
		case <-time.After(250 * time.Millisecond):
			t.Fatal("timed out waiting for scheduled packet")
		}
	}

	minDelay := delays[0]
	maxDelay := delays[0]
	for _, delay := range delays[1:] {
		if delay < minDelay {
			minDelay = delay
		}
		if delay > maxDelay {
			maxDelay = delay
		}
	}
	if maxDelay-minDelay < 10*time.Millisecond {
		t.Fatalf("delay spread = %s, want at least 10ms", maxDelay-minDelay)
	}
}

func TestPacketSchedulerTokenBucketAndQueueLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		delivered := make(chan byte, 32)
		scheduler := newPacketScheduler(&ImpairmentProfile{BandwidthBps: 800_000}, "bucket", func(data []byte) {
			delivered <- data[0]
		})
		defer scheduler.Close()
		for i := 0; i < 20; i++ {
			packet := make([]byte, 1500)
			packet[0] = byte(i)
			scheduler.Enqueue(packet)
		}
		synctest.Wait()
		if len(delivered) != 10 {
			t.Fatalf("initial burst delivered %d packets, want 10", len(delivered))
		}
		time.Sleep(50 * time.Millisecond)
		synctest.Wait()
		if len(delivered) != 13 {
			t.Fatalf("50ms queue delivered %d packets, want 13", len(delivered))
		}
		for i := 0; i < 13; i++ {
			got := <-delivered
			if got != byte(i) {
				t.Fatalf("packet %d = %d", i, got)
			}
		}
		time.Sleep(time.Second)
		for i := 0; i < 11; i++ {
			scheduler.Enqueue(make([]byte, 1500))
		}
		synctest.Wait()
		if len(delivered) != 10 {
			t.Fatalf("refilled burst delivered %d packets, want 10", len(delivered))
		}
	})
}

func TestPacketLargerThanBurstStillMakesProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		delivered := make(chan struct{}, 1)
		s := newPacketScheduler(&ImpairmentProfile{BandwidthBps: 800_000, BurstBytes: 1000}, "small-burst", func([]byte) { delivered <- struct{}{} })
		defer s.Close()
		s.Enqueue(make([]byte, 1500))
		synctest.Wait()
		time.Sleep(5 * time.Millisecond)
		synctest.Wait()
		if len(delivered) != 1 {
			t.Fatal("normal MTU packet was discarded by a smaller burst")
		}
	})
}

func TestPacketSchedulerDynamicBandwidth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		profile := &ImpairmentProfile{BandwidthBps: 10_000_000, BurstBytes: 1500}
		var delivered atomic.Int32
		scheduler := newPacketScheduler(profile, "dynamic", func([]byte) { delivered.Add(1) })
		defer scheduler.Close()
		for i := 0; i < 30; i++ {
			scheduler.Enqueue(make([]byte, 1500))
		}
		synctest.Wait()
		if got := delivered.Load(); got != 1 {
			t.Fatalf("initial burst = %d", got)
		}
		profile.BandwidthBps = 2_000_000
		scheduler.UpdateProfile(profile)
		time.Sleep(6 * time.Millisecond)
		synctest.Wait()
		if got := delivered.Load(); got != 2 {
			t.Fatalf("2Mbps delivery = %d, want 2", got)
		}
		profile.BandwidthBps = 10_000_000
		scheduler.UpdateProfile(profile)
		profile.BandwidthBps = 1
		time.Sleep(9 * time.Millisecond)
		synctest.Wait()
		if got := delivered.Load(); got != 9 {
			t.Fatalf("recovery delivered %d, want 9 with queue overflow dropped", got)
		}
	})
}

func TestPacketSchedulerQueueLimitExcludesPropagation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var delivered atomic.Int32
		scheduler := newPacketScheduler(&ImpairmentProfile{BandwidthBps: 800_000, BurstBytes: 1000, QueueLatency: 10 * time.Millisecond, BaseLatency: 100 * time.Millisecond}, "delay", func([]byte) { delivered.Add(1) })
		defer scheduler.Close()
		for i := 0; i < 3; i++ {
			scheduler.Enqueue(make([]byte, 1000))
		}
		time.Sleep(110 * time.Millisecond)
		synctest.Wait()
		if got := delivered.Load(); got != 2 {
			t.Fatalf("delivered %d, want burst plus 10ms queue", got)
		}
	})
}

func TestPacketSchedulerRetainsLossAndRateScaledBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var delivered atomic.Int32
		scheduler := newPacketScheduler(&ImpairmentProfile{BandwidthBps: 100_000_000, LossPercent: 100, Seed: 1}, "loss", func([]byte) { delivered.Add(1) })
		defer scheduler.Close()
		for i := 0; i < 100; i++ {
			scheduler.Enqueue(make([]byte, 1250))
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if got := delivered.Load(); got != 0 {
			t.Fatalf("100 percent loss delivered %d packets", got)
		}
		scheduler.UpdateProfile(&ImpairmentProfile{BandwidthBps: 100_000_000})
		for i := 0; i < 101; i++ {
			scheduler.Enqueue(make([]byte, 1250))
		}
		synctest.Wait()
		if got := delivered.Load(); got != 100 {
			t.Fatalf("rate-scaled burst delivered %d, want 100", got)
		}
	})
}

func TestImpairmentRouterUpdateProfile(t *testing.T) {
	profile := &ImpairmentProfile{Name: "cap", BandwidthBps: 10_000_000}
	proxy := &impairmentProxy{profiles: make(map[string]*ImpairmentProfile)}
	proxy.registerProfile("203.0.113.10", profile)
	router := &ImpairmentRouter{proxy: proxy}
	endpoint := &proxyEndpoint{vnetClientAddr: &net.UDPAddr{IP: net.ParseIP("203.0.113.10")}}
	endpoint.uplink = newPacketScheduler(profile, "up", func([]byte) {})
	endpoint.downlink = newPacketScheduler(profile, "down", func([]byte) {})
	defer endpoint.uplink.Close()
	defer endpoint.downlink.Close()
	forwarder := &proxyPortForwarder{}
	forwarder.endpoints.Store("client", endpoint)
	proxy.listeners.Store(1234, forwarder)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			endpoint.uplink.Enqueue(make([]byte, 1200))
			endpoint.downlink.Enqueue(make([]byte, 1200))
		}
	}()
	for i := 0; i < 100; i++ {
		if err := router.UpdateProfile("cap", &ImpairmentProfile{BandwidthBps: 2_000_000}); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	for _, scheduler := range []*packetScheduler{endpoint.uplink, endpoint.downlink} {
		scheduler.mu.Lock()
		bandwidth := scheduler.profile.BandwidthBps
		scheduler.mu.Unlock()
		if bandwidth != 2_000_000 {
			t.Fatalf("endpoint bandwidth = %d", bandwidth)
		}
	}
	if got := proxy.profileForAddr(endpoint.vnetClientAddr); got.BandwidthBps != 2_000_000 || got.Name != "cap" {
		t.Fatalf("future endpoint profile = %+v", got)
	}
	if err := router.UpdateProfile("missing", profile); err == nil {
		t.Fatal("unknown profile accepted")
	}
}

func TestTransmitDuration(t *testing.T) {
	got := transmitDuration(1500, 1_000_000)
	want := 12 * time.Millisecond
	if got != want {
		t.Fatalf("transmitDuration() = %s, want %s", got, want)
	}
}
