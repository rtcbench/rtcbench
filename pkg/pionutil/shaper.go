package pionutil

import (
	"hash/fnv"
	"math/rand"
	"sync"
	"time"
)

type packetScheduler struct {
	deliver   func([]byte)
	profile   ImpairmentProfile
	rng       *rand.Rand
	queue     []scheduledPacket
	nextSend  time.Time
	tokens    float64
	refilled  time.Time
	wake      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
	mu        sync.Mutex
	closed    bool
}

type scheduledPacket struct {
	sendAt   time.Time
	shapedAt time.Time
	delay    time.Duration
	data     []byte
}

func newPacketScheduler(profile *ImpairmentProfile, salt string, deliver func([]byte)) *packetScheduler {
	if profile == nil {
		return nil
	}

	scheduler := &packetScheduler{
		deliver:  deliver,
		profile:  *profile,
		tokens:   float64(profileBurstBytes(profile)),
		refilled: time.Now(),
		rng:      newProfileRNG(profile.Seed, salt),
		wake:     make(chan struct{}, 1),
		done:     make(chan struct{}),
	}
	scheduler.wg.Add(1)
	go scheduler.run()

	return scheduler
}

func (s *packetScheduler) Enqueue(payload []byte) {
	if s == nil || len(payload) == 0 {
		return
	}

	s.mu.Lock()
	if s.closed || s.shouldDropLocked() {
		s.mu.Unlock()
		return
	}

	now := time.Now()
	shapedAt, ok := s.reserveLocked(now, len(payload))
	if !ok {
		s.mu.Unlock()
		return
	}
	delay := s.sampleDelayLocked()
	sendAt := shapedAt.Add(delay)
	if sendAt.Before(s.nextSend) {
		sendAt = s.nextSend
	}
	s.nextSend = sendAt
	wasEmpty := len(s.queue) == 0
	s.queue = append(s.queue, scheduledPacket{
		sendAt:   sendAt,
		shapedAt: shapedAt,
		delay:    delay,
		data:     append([]byte(nil), payload...),
	})
	s.mu.Unlock()

	if wasEmpty {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

func (s *packetScheduler) UpdateProfile(profile *ImpairmentProfile) {
	if s == nil || profile == nil {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	now := time.Now()
	s.refillLocked(now)
	for _, packet := range s.queue {
		if packet.shapedAt.After(now) {
			s.tokens += float64(len(packet.data))
		}
	}
	if s.profile.BandwidthBps <= 0 {
		s.tokens = float64(profileBurstBytes(profile))
	}
	s.profile = *profile
	s.tokens = min(s.tokens, float64(profileBurstBytes(profile)))
	s.refilled = now
	s.nextSend = time.Time{}
	queue := s.queue[:0]
	for _, packet := range s.queue {
		if packet.shapedAt.After(now) {
			shapedAt, ok := s.reserveLocked(now, len(packet.data))
			if !ok {
				continue
			}
			packet.shapedAt = shapedAt
			packet.sendAt = shapedAt.Add(packet.delay)
		}
		if packet.sendAt.Before(s.nextSend) {
			packet.sendAt = s.nextSend
		}
		s.nextSend = packet.sendAt
		queue = append(queue, packet)
	}
	s.queue = queue
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *packetScheduler) Close() {
	if s == nil {
		return
	}

	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.queue = nil
		s.nextSend = time.Time{}
		s.mu.Unlock()
		close(s.done)
		s.wg.Wait()
	})
}

func (s *packetScheduler) run() {
	defer s.wg.Done()

	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}

	for {
		s.mu.Lock()
		if len(s.queue) == 0 {
			s.mu.Unlock()
			select {
			case <-s.wake:
				continue
			case <-s.done:
				return
			}
		}

		next := s.queue[0].sendAt
		s.mu.Unlock()

		wait := time.Until(next)
		if wait > 0 {
			timer.Reset(wait)
			select {
			case <-timer.C:
			case <-s.wake:
				timer.Stop()
				continue
			case <-s.done:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				return
			}
		}

		s.mu.Lock()
		if len(s.queue) == 0 {
			s.mu.Unlock()
			continue
		}
		if time.Until(s.queue[0].sendAt) > 0 {
			s.mu.Unlock()
			continue
		}

		packet := s.queue[0]
		s.queue = s.queue[1:]
		if len(s.queue) == 0 {
			s.nextSend = time.Time{}
		}
		s.mu.Unlock()

		s.deliver(packet.data)
	}
}

func (s *packetScheduler) shouldDropLocked() bool {
	return s.profile.LossPercent > 0 && s.rng.Intn(100) < s.profile.LossPercent
}

func (s *packetScheduler) refillLocked(now time.Time) {
	if now.After(s.refilled) {
		s.tokens = min(float64(profileBurstBytes(&s.profile)), s.tokens+now.Sub(s.refilled).Seconds()*float64(s.profile.BandwidthBps)/8)
		s.refilled = now
	}
}

func (s *packetScheduler) reserveLocked(now time.Time, size int) (time.Time, bool) {
	if s.profile.BandwidthBps <= 0 {
		return now, true
	}
	s.refillLocked(now)
	if size > profileBurstBytes(&s.profile) {
		return time.Time{}, false
	}
	tokens := s.tokens - float64(size)
	wait := time.Duration(0)
	if tokens < 0 {
		wait = time.Duration(-tokens * 8 * float64(time.Second) / float64(s.profile.BandwidthBps))
	}
	queueLatency := s.profile.QueueLatency
	if queueLatency == 0 {
		queueLatency = 50 * time.Millisecond
	}
	if wait > queueLatency {
		return time.Time{}, false
	}
	s.tokens = tokens
	return now.Add(wait), true
}

func profileBurstBytes(profile *ImpairmentProfile) int {
	if profile.BurstBytes > 0 {
		return profile.BurstBytes
	}
	return max(15_000, profile.BandwidthBps/8/100)
}

func (s *packetScheduler) sampleDelayLocked() time.Duration {
	delay := s.profile.BaseLatency
	if s.profile.JitterStddev > 0 {
		delay += time.Duration(s.rng.NormFloat64() * float64(s.profile.JitterStddev))
	}
	if delay < 0 {
		return 0
	}
	return delay
}

func transmitDuration(sizeBytes int, bandwidthBps int) time.Duration {
	if sizeBytes <= 0 || bandwidthBps <= 0 {
		return 0
	}
	bits := int64(sizeBytes) * 8
	return time.Duration(bits*int64(time.Second)+int64(bandwidthBps)-1) / time.Duration(bandwidthBps)
}

func newProfileRNG(seed int64, salt string) *rand.Rand {
	if seed == 0 {
		return rand.New(rand.NewSource(time.Now().UnixNano())) //nolint:gosec
	}

	hasher := fnv.New64a()
	_, _ = hasher.Write([]byte(salt))
	return rand.New(rand.NewSource(seed ^ int64(hasher.Sum64()))) //nolint:gosec
}
