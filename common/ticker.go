package common

import (
	"math"
	"math/bits"
	"time"

	"github.com/pkg/errors"
)

// Ticker converts time units into ticks.
// End time of a thick is exclusive.
type Ticker interface {
	// ToTime returns [startTime, endTime) for tick
	ToTime(tick uint64) (time.Time, time.Time)
	ToTick(t time.Time) uint64
	TickMultiplier(bigger Ticker) (uint64, error)
}

type ticker struct {
	startTime time.Time
	interval  time.Duration
}

const (
	maxDurationSeconds = uint64(math.MaxInt64 / int64(time.Second))
	// Go's time.Time adds unixToInternal (62135596800 seconds, 1969 years) to
	// Unix seconds in its signed int64 wall/ext representation; clamping at
	// maxSafeUnixSec keeps capped times representable and strictly after start.
	maxSafeUnixSec = math.MaxInt64 - 62135596800
)

func unixInBaseLocation(base time.Time, sec int64) time.Time {
	res := time.Unix(sec, int64(base.Nanosecond()))
	if loc := base.Location(); loc != time.Local {
		res = res.In(loc)
	}
	return res
}

func addTickOffset(base time.Time, intervalSec, ticks uint64) time.Time {
	hi, lo := bits.Mul64(intervalSec, ticks)
	if hi == 0 && lo <= maxDurationSeconds {
		return base.Add(time.Duration(lo) * time.Second)
	}
	baseSec := base.Unix()
	var sec int64
	if hi != 0 || lo > uint64(maxSafeUnixSec) {
		sec = maxSafeUnixSec
	} else if delta := int64(lo); baseSec >= maxSafeUnixSec || (baseSec > 0 && delta > maxSafeUnixSec-baseSec) {
		sec = maxSafeUnixSec
	} else {
		sec = baseSec + delta
	}
	return unixInBaseLocation(base, sec)
}

func (t ticker) ToTime(tick uint64) (time.Time, time.Time) {
	intervalSec := uint64(t.interval / time.Second)
	sTime := addTickOffset(t.startTime, intervalSec, tick)
	var eTime time.Time
	if tick == math.MaxUint64 {
		eTime = unixInBaseLocation(t.startTime, maxSafeUnixSec)
	} else {
		eTime = addTickOffset(t.startTime, intervalSec, tick+1)
	}
	return sTime, eTime
}

func (t ticker) ToTick(tm time.Time) uint64 {
	// times at or before startTime belong to tick 0; without this clamp a
	// negative difference converts to a huge uint64 tick number
	if !tm.After(t.startTime) {
		return 0
	}
	secDiff := uint64(tm.Unix() - t.startTime.Unix())
	if tm.Nanosecond() < t.startTime.Nanosecond() {
		secDiff--
	}
	intervalSec := uint64(t.interval / time.Second)
	return secDiff / intervalSec
}

func (t ticker) TickMultiplier(bigger Ticker) (uint64, error) {
	cStart, cEnd := t.ToTime(0)
	bStart, bEnd := bigger.ToTime(0)
	if !cStart.Equal(bStart) {
		return 0, errors.Errorf("ticker error - start time is different - can't convert ticks")
	}

	cDuration := cEnd.Unix() - cStart.Unix()
	bDuration := bEnd.Unix() - bStart.Unix()

	if cDuration > bDuration {
		return 0, errors.Errorf("ticker error - callee has bigger thick duration than argument")
	}

	if bDuration%cDuration != 0 {
		return 0, errors.Errorf("ticker error - can't convert - small duration(s) %v - big duration(s) %v", cDuration, bDuration)
	}

	return uint64(bDuration / cDuration), nil
}

// NewTicker returns a Ticker whose tick 0 starts at startTime and whose
// ticks are interval long. The interval must be a whole number of
// seconds, at least one, for ToTick to divide correctly.
func NewTicker(startTime time.Time, interval time.Duration) Ticker {
	// ToTick works in whole seconds, so any interval that is not a whole
	// number of seconds misbuckets ticks (and a sub-second one divides by
	// zero). Callers pass compile-time consensus constants, so this is a
	// programming error rather than a runtime condition.
	if interval < time.Second || interval%time.Second != 0 {
		panic("ticker interval must be a whole number of seconds")
	}
	return &ticker{startTime: startTime, interval: interval}
}
