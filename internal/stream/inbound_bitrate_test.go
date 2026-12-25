package stream

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/logger"
)

var bitrateStart = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

// feeds the meter one sample every 5 s, adding each value to the counter first.
func sampleEvery5s(m *bitrateMeter, counter *atomic.Uint64, from time.Time, added ...uint64) time.Time {
	at := from
	for _, a := range added {
		counter.Add(a)
		m.sample(at)
		at = at.Add(5 * time.Second)
	}
	return at
}

func TestBitrateMeterNoValueUntil15s(t *testing.T) {
	var counter atomic.Uint64
	m := newBitrateMeter(&counter)
	require.Nil(t, m.bitrate())

	at := sampleEvery5s(m, &counter, bitrateStart, 0, 125000, 125000)
	require.Nil(t, m.bitrate(), "three samples span only 10 s")

	sampleEvery5s(m, &counter, at, 125000)
	require.NotNil(t, m.bitrate())
	require.Equal(t, uint64(200000), *m.bitrate())
}

func TestBitrateMeterAveragesOverTheLast30s(t *testing.T) {
	var counter atomic.Uint64
	m := newBitrateMeter(&counter)

	// 5 s intervals alternate 145 and 210 kbps, after an opening burst that must leave the window.
	sampleEvery5s(m, &counter, bitrateStart,
		0, 1000000, 90625, 131250, 90625, 131250, 90625, 131250, 90625)

	// the window holds the last 7 samples: 3 intervals of each.
	require.Equal(t, uint64(177500), *m.bitrate())
}

func TestBitrateMeterUsesMeasuredTime(t *testing.T) {
	var counter atomic.Uint64
	m := newBitrateMeter(&counter)

	at := bitrateStart
	m.sample(at)
	for _, step := range []time.Duration{4 * time.Second, 7 * time.Second, 9 * time.Second} {
		counter.Add(50000)
		at = at.Add(step)
		m.sample(at)
	}

	// 150000 bytes over 20 s.
	require.Equal(t, uint64(60000), *m.bitrate())
}

func TestBitrateMeterStartsOverWhenTheCounterGoesDown(t *testing.T) {
	var counter atomic.Uint64
	m := newBitrateMeter(&counter)
	at := sampleEvery5s(m, &counter, bitrateStart, 0, 125000, 125000, 125000)
	require.NotNil(t, m.bitrate())

	counter.Store(10)
	m.sample(at)
	require.Nil(t, m.bitrate())
}

func TestBitrateMeterZeroIsAReading(t *testing.T) {
	var counter atomic.Uint64
	m := newBitrateMeter(&counter)
	sampleEvery5s(m, &counter, bitrateStart, 0, 0, 0, 0)
	require.NotNil(t, m.bitrate())
	require.Equal(t, uint64(0), *m.bitrate())
}

func TestBitrateSamplerSamplesOnlyRegisteredMeters(t *testing.T) {
	s := &bitrateSampler{period: time.Hour}
	var a, b atomic.Uint64
	ma, mb := newBitrateMeter(&a), newBitrateMeter(&b)
	s.add(ma)
	s.add(mb)
	s.remove(mb)

	for i := range 4 {
		a.Add(125000)
		b.Add(125000)
		s.sampleAll(bitrateStart.Add(time.Duration(i) * 5 * time.Second))
	}

	require.Equal(t, uint64(200000), *ma.bitrate())
	require.Nil(t, mb.bitrate())
}

// internal/test imports this package, so its NilLogger cannot be used here.
type nilLogger struct{}

func (nilLogger) Log(logger.Level, string, ...any) {}

func TestStreamRegistersItsMeterUntilClosed(t *testing.T) {
	strm := &Stream{
		OrigDesc: &description.Session{Medias: []*description.Media{{
			Type:    description.MediaTypeVideo,
			Formats: []format.Format{&format.H264{PacketizationMode: 1}},
		}}},
		WriteQueueSize:    512,
		UDPMaxPayloadSize: 1472,
		Parent:            nilLogger{},
	}
	require.NoError(t, strm.Initialize())
	require.Nil(t, strm.InboundBitrate())

	registered := func() bool {
		inboundBitrateSampler.mutex.Lock()
		defer inboundBitrateSampler.mutex.Unlock()
		_, ok := inboundBitrateSampler.meters[strm.inboundBitrate]
		return ok
	}
	require.True(t, registered())

	strm.Close()
	require.False(t, registered())
}

func TestStreamNotInitializedReportsNothing(t *testing.T) {
	require.Nil(t, (&Stream{}).InboundBitrate())
}
