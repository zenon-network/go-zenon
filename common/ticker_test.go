package common

import (
	"math"
	"testing"
	"time"
)

func TestToTickClampsPreStartTimes(t *testing.T) {
	start := time.Unix(1000000000, 0)
	tk := NewTicker(start, 10*time.Second)

	if got := tk.ToTick(start.Add(-5 * time.Second)); got != 0 {
		t.Fatalf("pre-start time: got tick %d, want 0", got)
	}
	if got := tk.ToTick(start); got != 0 {
		t.Fatalf("start time: got tick %d, want 0", got)
	}
	// identity for the valid domain
	if got := tk.ToTick(start.Add(25 * time.Second)); got != 2 {
		t.Fatalf("post-start time: got tick %d, want 2", got)
	}
	if got := tk.ToTick(start.Add(10 * time.Second)); got != 1 {
		t.Fatalf("tick boundary: got tick %d, want 1", got)
	}
}

func TestNewTickerRejectsSubSecondInterval(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected NewTicker to panic on a sub-second interval")
		}
	}()
	NewTicker(time.Unix(1000000000, 0), 100*time.Millisecond)
}

func TestNewTickerRejectsNonWholeSecondInterval(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected NewTicker to panic on a non-whole-second interval")
		}
	}()
	NewTicker(time.Unix(1000000000, 0), 1500*time.Millisecond)
}

func TestTicker_Beyond292YearDurationLimit(t *testing.T) {
	const largeTick = uint64(1_000_000_000) // 10s * 1e9 = ~317 years > 292.47y time.Duration limit

	for _, start := range []time.Time{
		time.Unix(1_700_000_000, 123_456_789),
		time.Unix(1_700_000_000, 123_456_789).UTC(),
	} {
		tk := NewTicker(start, 10*time.Second)
		sTime, eTime := tk.ToTime(largeTick)
		wantStartSec := start.Unix() + int64(largeTick*10)
		if sTime.Unix() != wantStartSec || sTime.Nanosecond() != start.Nanosecond() {
			t.Fatalf("ToTime(%d) start = %v, want sec=%d nsec=%d", largeTick, sTime, wantStartSec, start.Nanosecond())
		}
		if eTime.Unix() != wantStartSec+10 || eTime.Nanosecond() != start.Nanosecond() {
			t.Fatalf("ToTime(%d) end = %v, want sec=%d nsec=%d", largeTick, eTime, wantStartSec+10, start.Nanosecond())
		}
		if got := tk.ToTick(sTime); got != largeTick {
			t.Fatalf("ToTick(ToTime(%d).start) = %d, want %d", largeTick, got, largeTick)
		}
		if got := tk.ToTick(eTime.Add(-time.Second)); got != largeTick {
			t.Fatalf("ToTick(ToTime(%d).end - 1s) = %d, want %d", largeTick, got, largeTick)
		}

		maxStart, maxEnd := tk.ToTime(math.MaxUint64)
		if maxStart.Unix() != maxSafeUnixSec || maxEnd.Unix() != maxSafeUnixSec {
			t.Fatalf("ToTime(MaxUint64) = (%v, %v), want clamped maxSafeUnixSec=%d", maxStart, maxEnd, maxSafeUnixSec)
		}
		if !maxStart.After(start) || !maxEnd.After(start) {
			t.Fatalf("ToTime(MaxUint64) = (%v, %v) must compare strictly after start=%v", maxStart, maxEnd, start)
		}
		if got := tk.ToTick(maxStart); got == 0 {
			t.Fatalf("ToTick(ToTime(MaxUint64).start) = 0, want positive tick")
		}

		// Overflowing epoch tick (86400s * 2^50) must also saturate chronologically after start.
		epochTk := NewTicker(start, 24*time.Hour)
		epStart, epEnd := epochTk.ToTime(uint64(1) << 50)
		if !epStart.After(start) || !epEnd.After(start) || epochTk.ToTick(epStart) == 0 {
			t.Fatalf("epoch ToTime(1<<50) = (%v, %v) did not sort after start=%v", epStart, epEnd, start)
		}
	}
}

func TestTicker_NegativeStartNearCeiling(t *testing.T) {
	start := time.Unix(-10, 0).UTC()
	tk := NewTicker(start, time.Second)

	// Offset maxSafeUnixSec+1 from base -10 is representable (maxSafeUnixSec-9)
	// and must not prematurely saturate at maxSafeUnixSec.
	tick := uint64(maxSafeUnixSec) + 1
	sTime, eTime := tk.ToTime(tick)
	if sTime.Unix() != maxSafeUnixSec-9 {
		t.Fatalf("ToTime(%d) start = %d, want %d", tick, sTime.Unix(), maxSafeUnixSec-9)
	}
	if eTime.Unix() != maxSafeUnixSec-8 {
		t.Fatalf("ToTime(%d) end = %d, want %d", tick, eTime.Unix(), maxSafeUnixSec-8)
	}

	// Exact ceiling boundary: -10 + (maxSafeUnixSec + 10) == maxSafeUnixSec.
	exactTick := uint64(maxSafeUnixSec) + 10
	exactStart, exactEnd := tk.ToTime(exactTick)
	if exactStart.Unix() != maxSafeUnixSec || exactEnd.Unix() != maxSafeUnixSec {
		t.Fatalf("ToTime(%d) = (%d, %d), want (%d, %d)", exactTick, exactStart.Unix(), exactEnd.Unix(), maxSafeUnixSec, maxSafeUnixSec)
	}
	if !exactStart.After(start) || !exactEnd.After(start) {
		t.Fatalf("ToTime(%d) = (%v, %v) must compare strictly after start=%v", exactTick, exactStart, exactEnd, start)
	}
}
