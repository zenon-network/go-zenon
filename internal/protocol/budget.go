package protocol

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
)

// Per-peer request rate-limiting parameters (spec/08 §2.2, spec/09 §3.7).
const (
	// LookupRatePerSec is the steady-state lookup refill rate (8,192 lookups/s).
	LookupRatePerSec uint64 = 8_192
	// LookupBurst is the maximum lookup token bucket capacity (32,768 lookups).
	LookupBurst uint64 = 32_768
	// LookupMissPenalty is the total lookup cost of a single GetBlocks miss (8x = 1 + 7).
	LookupMissPenalty uint64 = 8
	// LookupMissExtraCost is the additional penalty charged on top of the 1-per-unique lookup.
	LookupMissExtraCost uint64 = LookupMissPenalty - 1 // 7

	// ReplyBytesRatePerSec is the steady-state outbound reply byte rate (16 MiB/s).
	ReplyBytesRatePerSec uint64 = 16 * 1024 * 1024
	// ReplyBytesBurst is the maximum outbound reply byte burst (64 MiB).
	ReplyBytesBurst uint64 = 64 * 1024 * 1024

	// DefaultMaxPaceWait is the maximum delay ProtocolManager paces an honest
	// syncing peer's temporarily rate-limited request before rejecting (P6-07).
	DefaultMaxPaceWait = 4 * time.Second
)

// ErrRequestBudgetExceeded indicates a peer exhausted its lookup or reply-byte
// token bucket beyond the bounded debt disconnect threshold.
var ErrRequestBudgetExceeded = errors.New("protocol: peer request budget exceeded")

// BudgetConfig configures a RequestBudget instance. Zero fields use spec/08 §2.2 defaults.
type BudgetConfig struct {
	LookupRatePerSec     uint64
	LookupBurst          uint64
	LookupMaxDebt        uint64 // defaults to LookupBurst when 0
	ReplyBytesRatePerSec uint64
	ReplyBytesBurst      uint64
	ReplyBytesMaxDebt    uint64 // defaults to ReplyBytesBurst when 0
	// MaxPaceWait caps how long AdmitOrPace/SettlePostWork sleeps to pace an
	// honest peer on a real wall clock (< 0 disables pacing; 0 uses DefaultMaxPaceWait
	// for RealClock and disables wall-clock sleep for deterministic mock clocks).
	MaxPaceWait time.Duration
	Clock       common.Clock
}

// BudgetSnapshot is a point-in-time read of a RequestBudget's token and debt levels.
type BudgetSnapshot struct {
	LookupTokens     int64
	LookupBurst      int64
	LookupMaxDebt    int64
	ReplyBytesTokens int64
	ReplyBytesBurst  int64
	ReplyBytesMaxDbt int64
	Exceeded         bool
}

type tokenBucket struct {
	ratePerSec int64
	burst      int64
	maxDebt    int64 // maximum negative balance tolerated before disconnect (-maxDebt)
	tokens     int64 // in [-maxDebt, burst]
	remNano    int64 // sub-token fractional accumulator (rate * dt mod 1e9)
}

func newTokenBucket(ratePerSec, burst, maxDebt uint64) tokenBucket {
	if maxDebt == 0 {
		maxDebt = burst
	}
	return tokenBucket{
		ratePerSec: int64(ratePerSec),
		burst:      int64(burst),
		maxDebt:    int64(maxDebt),
		tokens:     int64(burst),
	}
}

func (b *tokenBucket) refill(elapsed time.Duration) {
	if elapsed <= 0 || b.ratePerSec <= 0 {
		return
	}
	if b.tokens >= b.burst {
		b.tokens = b.burst
		b.remNano = 0
		return
	}

	const nsPerSec = int64(time.Second)
	secs := int64(elapsed / time.Second)
	remNs := int64(elapsed % time.Second)

	// Guard against overflow for very large elapsed durations.
	if secs > 0 {
		if secs > (b.burst-b.tokens)/b.ratePerSec+1 {
			b.tokens = b.burst
			b.remNano = 0
			return
		}
		b.tokens += secs * b.ratePerSec
	}

	// Fractional second contribution using integer arithmetic without float drift.
	// ratePerSec <= 64 MiB/s (~6.7e7) and remNs < 1e9, so product < 6.7e16 < MaxInt64.
	if remNs > 0 {
		acc := b.remNano + remNs*b.ratePerSec
		whole := acc / nsPerSec
		b.remNano = acc % nsPerSec
		b.tokens += whole
	}

	if b.tokens >= b.burst {
		b.tokens = b.burst
		b.remNano = 0
	}
}

// charge deducts cost tokens and reports whether the bucket remained within its
// bounded debt floor (-maxDebt). When exceeded, tokens are clamped at -maxDebt
// so debt remains strictly bounded (spec/09 §3.7).
func (b *tokenBucket) charge(cost uint64) bool {
	if cost == 0 {
		return true
	}
	// Avoid int64 overflow on hostile cost values.
	if cost > uint64(b.burst)+uint64(b.maxDebt) {
		b.tokens = -b.maxDebt
		return false
	}
	next := b.tokens - int64(cost)
	if next < -b.maxDebt {
		b.tokens = -b.maxDebt
		return false
	}
	b.tokens = next
	return true
}

// waitNeeded computes how long the caller must wait for b to have at least
// targetTokens available (used by P6-07 pacing). Returns (0, false) if cost
// alone exceeds burst (single unaffordable request).
func (b *tokenBucket) waitNeeded(cost uint64) (time.Duration, bool) {
	if cost > uint64(b.burst) {
		return 0, false
	}
	if b.tokens >= int64(cost) {
		return 0, true
	}
	if b.ratePerSec <= 0 {
		return 0, false
	}
	deficit := int64(cost) - b.tokens
	// Ceiling division: ceil(deficit * 1e9 / ratePerSec) without overflow.
	secs := deficit / b.ratePerSec
	rem := deficit % b.ratePerSec
	remNs := (rem*int64(time.Second) + b.ratePerSec - 1) / b.ratePerSec
	return time.Duration(secs)*time.Second + time.Duration(remNs), true
}

// RequestBudget enforces Zenon's dual per-peer token buckets (spec/08 §2.2,
// spec/09 §3.7):
//   - Lookup bucket: 8,192 lookups/s, 32,768 burst, 8x miss penalty.
//   - Reply bytes bucket: 16 MiB/s, 64 MiB burst.
//
// Both buckets enforce bounded debt (-maxDebt) and return
// ErrRequestBudgetExceeded when a burst drives either bucket past its floor.
type RequestBudget struct {
	mu          sync.Mutex
	clock       common.Clock
	maxPaceWait time.Duration
	last        time.Time
	lookups     tokenBucket
	replyB      tokenBucket
	exceeded    bool
}

// NewRequestBudget constructs a RequestBudget with defaults from spec/08 §2.2
// for any zero configuration field.
func NewRequestBudget(cfg BudgetConfig) *RequestBudget {
	if cfg.LookupRatePerSec == 0 {
		cfg.LookupRatePerSec = LookupRatePerSec
	}
	if cfg.LookupBurst == 0 {
		cfg.LookupBurst = LookupBurst
	}
	if cfg.LookupMaxDebt == 0 {
		cfg.LookupMaxDebt = cfg.LookupBurst
	}
	if cfg.ReplyBytesRatePerSec == 0 {
		cfg.ReplyBytesRatePerSec = ReplyBytesRatePerSec
	}
	if cfg.ReplyBytesBurst == 0 {
		cfg.ReplyBytesBurst = ReplyBytesBurst
	}
	if cfg.ReplyBytesMaxDebt == 0 {
		cfg.ReplyBytesMaxDebt = cfg.ReplyBytesBurst
	}
	clk := cfg.Clock
	if clk == nil {
		clk = common.RealClock{}
	}
	paceWait := cfg.MaxPaceWait
	if paceWait < 0 {
		paceWait = 0
	} else if paceWait == 0 {
		if _, isReal := clk.(common.RealClock); isReal {
			paceWait = DefaultMaxPaceWait
		}
	}
	return &RequestBudget{
		clock:       clk,
		maxPaceWait: paceWait,
		last:        clk.Now(),
		lookups:     newTokenBucket(cfg.LookupRatePerSec, cfg.LookupBurst, cfg.LookupMaxDebt),
		replyB:      newTokenBucket(cfg.ReplyBytesRatePerSec, cfg.ReplyBytesBurst, cfg.ReplyBytesMaxDebt),
	}
}

func (rb *RequestBudget) refillLocked() {
	now := rb.clock.Now()
	if now.After(rb.last) {
		elapsed := now.Sub(rb.last)
		rb.lookups.refill(elapsed)
		rb.replyB.refill(elapsed)
		rb.last = now
	}
}

// Charge deducts lookupCost from the lookup bucket and replyBytes from the
// reply-bytes bucket. Returns ErrRequestBudgetExceeded if either bucket crosses
// its bounded debt threshold (triggering peer disconnect).
func (rb *RequestBudget) Charge(lookupCost, replyBytes uint64) error {
	rb.mu.Lock()
	defer rb.mu.Unlock()

	rb.refillLocked()
	okL := rb.lookups.charge(lookupCost)
	okB := rb.replyB.charge(replyBytes)
	if !okL || !okB {
		rb.exceeded = true
		return ErrRequestBudgetExceeded
	}
	return nil
}

// ChargeGetBlockHashes charges the exact spec/08 §2.1 cost for a
// GetBlockHashesMsg (0x13) or GetBlockHashesFromNumberMsg (0x18) request:
// (1 + amount) lookups and (returnedLen * 33) reply bytes.
func (rb *RequestBudget) ChargeGetBlockHashes(amount, returnedLen uint64) error {
	if amount > MaxHashFetch {
		amount = MaxHashFetch
	}
	return rb.Charge(1+amount, returnedLen*HashRLPByteCost)
}

// ChargeGetBlocks charges the exact spec/08 §2.1 cost for a GetBlocksMsg (0x15)
// request: (1 + uniqueCount + 7*missCount) lookups (8x total per miss) and
// replyBytes reply bytes.
func (rb *RequestBudget) ChargeGetBlocks(uniqueCount, missCount, replyBytes uint64) error {
	cost := 1 + uniqueCount + LookupMissExtraCost*missCount
	return rb.Charge(cost, replyBytes)
}

// AdmitOrPace performs pre-work admission for an inbound P2P query (P6-07):
//   - Rejects immediately (before doing DB reads) if a single charge exceeds burst
//     or if required pacing wait exceeds MaxPaceWait and would cross -maxDebt.
//   - When temporarily depleted on a real wall clock (or explicit MaxPaceWait > 0)
//     and wait <= MaxPaceWait, paces/sleeps until tokens refill instead of falsely
//     disconnecting and quarantining an honest syncing peer!
func (rb *RequestBudget) AdmitOrPace(ctx context.Context, lookupCost, estReplyBytes uint64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if rb.maxPaceWait <= 0 {
		return rb.Charge(lookupCost, estReplyBytes)
	}

	rb.mu.Lock()
	rb.refillLocked()

	waitL, okL := rb.lookups.waitNeeded(lookupCost)
	waitB, okB := rb.replyB.waitNeeded(estReplyBytes)
	if !okL || !okB {
		_ = rb.lookups.charge(lookupCost)
		_ = rb.replyB.charge(estReplyBytes)
		rb.exceeded = true
		rb.mu.Unlock()
		return ErrRequestBudgetExceeded
	}

	wait := waitL
	if waitB > wait {
		wait = waitB
	}
	if wait > 0 {
		if wait > rb.maxPaceWait {
			ok1 := rb.lookups.charge(lookupCost)
			ok2 := rb.replyB.charge(estReplyBytes)
			if !ok1 || !ok2 {
				rb.exceeded = true
				rb.mu.Unlock()
				return ErrRequestBudgetExceeded
			}
			rb.mu.Unlock()
			return nil
		}
		rb.mu.Unlock()

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}

		rb.mu.Lock()
		rb.refillLocked()
	}

	ok1 := rb.lookups.charge(lookupCost)
	ok2 := rb.replyB.charge(estReplyBytes)
	if !ok1 || !ok2 {
		rb.exceeded = true
		rb.mu.Unlock()
		return ErrRequestBudgetExceeded
	}
	rb.mu.Unlock()
	return nil
}

// SettlePostWork charges actual post-query miss penalties and reply bytes (P6-07).
// Miss penalties (extraLookups > 0) are charged directly without per-call pacing
// sleep so the full 8x lookup debt is recorded immediately (under production
// MaxPaceWait > 0, subsequent AdmitOrPace calls pace sustained miss-spam down
// cleanly to ~1/8th rate while still rejecting immediate floods/bursts that
// exceed burst+maxDebt with ErrRequestBudgetExceeded + quarantine; under
// MaxPaceWait == 0, every charge enforces the hard debt cap immediately). Pure
// reply-byte bursts from honest peers pace up to MaxPaceWait instead of
// disconnecting.
func (rb *RequestBudget) SettlePostWork(ctx context.Context, extraLookups, replyBytes uint64) error {
	if extraLookups == 0 && replyBytes == 0 {
		return nil
	}
	if extraLookups > 0 || rb.maxPaceWait <= 0 {
		return rb.Charge(extraLookups, replyBytes)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	rb.mu.Lock()
	rb.refillLocked()
	// If replyBytes fits within current tokens or bounded debt without crossing
	// -maxDebt, charge immediately (next request's AdmitOrPace will pace smoothly).
	if replyBytes <= uint64(rb.replyB.burst)+uint64(rb.replyB.maxDebt) &&
		rb.replyB.tokens-int64(replyBytes) >= -rb.replyB.maxDebt {
		_ = rb.replyB.charge(replyBytes)
		rb.mu.Unlock()
		return nil
	}
	waitB, okB := rb.replyB.waitNeeded(replyBytes)
	if !okB || waitB > rb.maxPaceWait {
		_ = rb.replyB.charge(replyBytes)
		rb.exceeded = true
		rb.mu.Unlock()
		return ErrRequestBudgetExceeded
	}
	rb.mu.Unlock()

	timer := time.NewTimer(waitB)
	select {
	case <-ctx.Done():
		timer.Stop()
		return ctx.Err()
	case <-timer.C:
	}

	rb.mu.Lock()
	rb.refillLocked()
	if !rb.replyB.charge(replyBytes) {
		rb.exceeded = true
		rb.mu.Unlock()
		return ErrRequestBudgetExceeded
	}
	rb.mu.Unlock()
	return nil
}

// Snapshot returns the current token and debt balances after refilling to now.
func (rb *RequestBudget) Snapshot() BudgetSnapshot {
	rb.mu.Lock()
	defer rb.mu.Unlock()
	rb.refillLocked()
	return BudgetSnapshot{
		LookupTokens:     rb.lookups.tokens,
		LookupBurst:      rb.lookups.burst,
		LookupMaxDebt:    rb.lookups.maxDebt,
		ReplyBytesTokens: rb.replyB.tokens,
		ReplyBytesBurst:  rb.replyB.burst,
		ReplyBytesMaxDbt: rb.replyB.maxDebt,
		Exceeded:         rb.exceeded,
	}
}
