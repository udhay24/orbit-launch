package stream

import (
	"sync"
	"sync/atomic"
	"time"
)

const (
	bitrateSamplePeriod = 5 * time.Second

	// with one sample every 5 s, the oldest and newest kept samples are 30 s apart,
	// which evens out keyframe bursts (30 s readings of live cameras varied ±3-9%).
	bitrateWindowSamples = 7

	// no value until the samples span 15 s: a single 5 s interval swung ±20-40%.
	bitrateMinSamples = 4
)

type bitrateSample struct {
	at    time.Time
	bytes uint64
}

// bitrateMeter turns a received-bytes counter into bits per second over the last 30 s.
type bitrateMeter struct {
	counter *atomic.Uint64

	// written by the sampler only.
	ring  [bitrateWindowSamples]bitrateSample
	count int
	next  int

	bps atomic.Int64 // -1 while there are too few samples
}

func newBitrateMeter(counter *atomic.Uint64) *bitrateMeter {
	m := &bitrateMeter{counter: counter}
	m.bps.Store(-1)
	return m
}

func (m *bitrateMeter) sample(now time.Time) {
	cur := bitrateSample{at: now, bytes: m.counter.Load()}

	if m.count > 0 {
		last := m.ring[(m.next+bitrateWindowSamples-1)%bitrateWindowSamples]
		if cur.bytes < last.bytes {
			m.count = 0
			m.next = 0
		}
	}

	m.ring[m.next] = cur
	m.next = (m.next + 1) % bitrateWindowSamples
	if m.count < bitrateWindowSamples {
		m.count++
	}

	if m.count < bitrateMinSamples {
		m.bps.Store(-1)
		return
	}

	oldest := m.ring[(m.next-m.count+bitrateWindowSamples)%bitrateWindowSamples]
	elapsed := cur.at.Sub(oldest.at).Seconds()
	if elapsed <= 0 {
		return
	}
	m.bps.Store(int64(float64(cur.bytes-oldest.bytes) * 8 / elapsed))
}

func (m *bitrateMeter) bitrate() *uint64 {
	v := m.bps.Load()
	if v < 0 {
		return nil
	}
	ret := uint64(v)
	return &ret
}

// bitrateSampler samples every stream's meter on one shared timer,
// so streams don't each need a goroutine or a timer.
type bitrateSampler struct {
	period time.Duration

	mutex   sync.Mutex
	meters  map[*bitrateMeter]struct{}
	started bool
}

var inboundBitrateSampler = &bitrateSampler{period: bitrateSamplePeriod}

func (s *bitrateSampler) add(m *bitrateMeter) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	if s.meters == nil {
		s.meters = make(map[*bitrateMeter]struct{})
	}
	s.meters[m] = struct{}{}

	if !s.started {
		s.started = true
		go s.run()
	}
}

func (s *bitrateSampler) remove(m *bitrateMeter) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	delete(s.meters, m)
}

func (s *bitrateSampler) run() {
	ticker := time.NewTicker(s.period)
	defer ticker.Stop()

	for range ticker.C {
		s.sampleAll(time.Now())
	}
}

func (s *bitrateSampler) sampleAll(now time.Time) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	for m := range s.meters {
		m.sample(now)
	}
}
