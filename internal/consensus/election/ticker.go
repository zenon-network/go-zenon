package election

import (
	"errors"
	"math"
	"math/bits"

	"github.com/zenon-network/go-zenon-v1/internal/common"
)

// Alphanet consensus cadence defaults (spec/04 §2.1).
const (
	DefaultBlockTimeSec     uint64 = 10
	DefaultNodeCount        int    = 30
	DefaultRandCount        int    = 15
	DefaultElectionTickSec  uint64 = 300    // 10s * 30 slots
	DefaultEpochDurationSec uint64 = 86_400 // 288 election ticks
	DefaultTicksPerEpoch    uint64 = 288
)

// Ticker sentinel errors.
var (
	ErrElectionBeforeGenesis = errors.New("election: timestamp before genesis")
	ErrInvalidTicker         = errors.New("election: invalid ticker configuration")
)

// Ticker defines the deterministic time-to-tick, slot, proof-time, and epoch
// schedule relative to GenesisTs (spec/04 §2.1).
type Ticker struct {
	GenesisTs     uint64 // T0: genesis timestamp in Unix seconds
	TickDuration  uint64 // Election tick duration in seconds (default 300)
	BlockTime     uint64 // Momentum slot spacing in seconds (default 10)
	NodeCount     int    // Producers elected per tick (default 30)
	RandCount     int    // Random producers drawn from groupB (default 15)
	EpochDuration uint64 // Epoch duration in seconds (default 86,400)
}

// NewTicker returns a Ticker anchored at genesisTs with Alphanet defaults
// (BlockTime=10s, NodeCount=30, RandCount=15, TickDuration=300s, EpochDuration=86,400s).
func NewTicker(genesisTs uint64) Ticker {
	return Ticker{
		GenesisTs:     genesisTs,
		TickDuration:  DefaultElectionTickSec,
		BlockTime:     DefaultBlockTimeSec,
		NodeCount:     DefaultNodeCount,
		RandCount:     DefaultRandCount,
		EpochDuration: DefaultEpochDurationSec,
	}
}

// NewTickerFromParams constructs a Ticker from an immutable ProtocolParams
// (defaulting to common.AlphanetParams() when params is nil).
func NewTickerFromParams(params *common.ProtocolParams) Ticker {
	if params == nil {
		params = common.AlphanetParams()
	}
	cfg := params.Config()
	var genesisTs uint64
	if cfg.GenesisTimestampSec > 0 {
		genesisTs = uint64(cfg.GenesisTimestampSec)
	}
	epochDur := cfg.EpochDurationSec
	if epochDur == 0 {
		epochDur = DefaultEpochDurationSec
	}
	return Ticker{
		GenesisTs:     genesisTs,
		TickDuration:  cfg.ElectionTickSec,
		BlockTime:     cfg.BlockTimeSec,
		NodeCount:     int(cfg.NodeCount),
		RandCount:     int(cfg.RandCount),
		EpochDuration: epochDur,
	}
}

// TicksPerEpoch returns the number of election ticks in one epoch (288 on Alphanet).
func (t Ticker) TicksPerEpoch() uint64 {
	if t.TickDuration == 0 || t.EpochDuration == 0 {
		return DefaultTicksPerEpoch
	}
	return t.EpochDuration / t.TickDuration
}

// ToTick converts Unix timestamp tsUnix into its 0-indexed election tick
// floor((tsUnix - GenesisTs) / TickDuration). Returns ErrElectionBeforeGenesis
// if tsUnix < GenesisTs.
func (t Ticker) ToTick(tsUnix uint64) (uint64, error) {
	if tsUnix < t.GenesisTs {
		return 0, ErrElectionBeforeGenesis
	}
	if t.TickDuration == 0 {
		return 0, ErrInvalidTicker
	}
	return (tsUnix - t.GenesisTs) / t.TickDuration, nil
}

// ToEpoch converts Unix timestamp tsUnix into its 0-indexed epoch
// floor((tsUnix - GenesisTs) / EpochDuration). Returns ErrElectionBeforeGenesis
// if tsUnix < GenesisTs.
func (t Ticker) ToEpoch(tsUnix uint64) (uint64, error) {
	if tsUnix < t.GenesisTs {
		return 0, ErrElectionBeforeGenesis
	}
	if t.EpochDuration == 0 {
		return 0, ErrInvalidTicker
	}
	return (tsUnix - t.GenesisTs) / t.EpochDuration, nil
}

func satMul64(a, b uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	if hi != 0 {
		return math.MaxUint64
	}
	return lo
}

func satAdd64(a, b uint64) uint64 {
	sum, carry := bits.Add64(a, b, 0)
	if carry != 0 {
		return math.MaxUint64
	}
	return sum
}

// TickStart returns the inclusive start timestamp S_tick = T0 + tick*TickDuration,
// saturating at math.MaxUint64 on uint64 overflow.
func (t Ticker) TickStart(tick uint64) uint64 {
	return satAdd64(t.GenesisTs, satMul64(tick, t.TickDuration))
}

// TickEnd returns the exclusive end timestamp E_tick = T0 + (tick+1)*TickDuration,
// saturating at math.MaxUint64 on uint64 overflow.
func (t Ticker) TickEnd(tick uint64) uint64 {
	return satAdd64(t.GenesisTs, satMul64(satAdd64(tick, 1), t.TickDuration))
}

// SlotStart returns the exact on-grid start timestamp S_tick + slotIdx*BlockTime,
// saturating at math.MaxUint64 on uint64 overflow. Returns 0 if slotIdx < 0.
func (t Ticker) SlotStart(tick uint64, slotIdx int) uint64 {
	if slotIdx < 0 {
		return 0
	}
	return satAdd64(t.TickStart(tick), satMul64(uint64(slotIdx), t.BlockTime))
}

// SlotBounds returns the half-open slot window [start, end) for slotIdx within tick:
// start = S_tick + slotIdx*BlockTime, end = start + BlockTime (saturating at math.MaxUint64).
// Returns (0, 0) if slotIdx < 0.
func (t Ticker) SlotBounds(tick uint64, slotIdx int) (start, end uint64) {
	if slotIdx < 0 {
		return 0, 0
	}
	start = satAdd64(t.TickStart(tick), satMul64(uint64(slotIdx), t.BlockTime))
	return start, satAdd64(start, t.BlockTime)
}

// GenProofTime returns the canonical proof-block timestamp cutoff for tick
// (spec/04 §2.1), saturating at math.MaxUint64 on uint64 overflow:
//   - tick == 0 || tick == 1: GenesisTs + 1
//   - tick >= 2:              GenesisTs + (tick - 1) * TickDuration
func (t Ticker) GenProofTime(tick uint64) uint64 {
	if tick == 0 || tick == 1 {
		return satAdd64(t.GenesisTs, 1)
	}
	return satAdd64(t.GenesisTs, satMul64(tick-1, t.TickDuration))
}

// EpochToTicks returns the half-open range of election ticks [startTick, endTick)
// belonging to epoch (288 ticks per epoch on Alphanet: [epoch*288, (epoch+1)*288)),
// saturating at math.MaxUint64 on uint64 overflow.
func (t Ticker) EpochToTicks(epoch uint64) (startTick, endTick uint64) {
	tpe := t.TicksPerEpoch()
	startTick = satMul64(epoch, tpe)
	endTick = satMul64(satAdd64(epoch, 1), tpe)
	return startTick, endTick
}

func (t Ticker) epochDuration() uint64 {
	if t.EpochDuration == 0 {
		return DefaultEpochDurationSec
	}
	return t.EpochDuration
}

// ToEpochClamped converts Unix timestamp tsUnix into its 0-indexed epoch,
// clamping pre-genesis timestamps (tsUnix <= GenesisTs) to 0. If EpochDuration
// is 0, DefaultEpochDurationSec (86,400) is used.
func (t Ticker) ToEpochClamped(tsUnix uint64) uint64 {
	if tsUnix <= t.GenesisTs {
		return 0
	}
	return (tsUnix - t.GenesisTs) / t.epochDuration()
}

// EpochStart returns the inclusive start timestamp T0 + epoch*EpochDuration,
// saturating at math.MaxUint64 on uint64 overflow.
func (t Ticker) EpochStart(epoch uint64) uint64 {
	return satAdd64(t.GenesisTs, satMul64(epoch, t.epochDuration()))
}

// EpochEnd returns the exclusive end timestamp T0 + (epoch+1)*EpochDuration,
// saturating at math.MaxUint64 on uint64 overflow.
func (t Ticker) EpochEnd(epoch uint64) uint64 {
	return satAdd64(t.GenesisTs, satMul64(satAdd64(epoch, 1), t.epochDuration()))
}

// EpochBounds returns the half-open Unix timestamp interval [start, end) for
// epoch, saturating at math.MaxUint64 on uint64 overflow.
func (t Ticker) EpochBounds(epoch uint64) (start, end uint64) {
	return t.EpochStart(epoch), t.EpochEnd(epoch)
}

func clampUint64ToInt64(v uint64) int64 {
	if v > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v)
}

// EpochBoundsInt64 returns the half-open Unix timestamp interval [start, end)
// for epoch as int64, clamping saturated values above math.MaxInt64 to
// math.MaxInt64 rather than wrapping negative.
func (t Ticker) EpochBoundsInt64(epoch uint64) (start, end int64) {
	s, e := t.EpochBounds(epoch)
	return clampUint64ToInt64(s), clampUint64ToInt64(e)
}

// IsEpochDue reports whether nowUnix >= GenesisTs + (epoch+1)*EpochDuration + graceSec
// using exact overflow-free uint64 arithmetic (returning false if the threshold
// exceeds math.MaxUint64).
func (t Ticker) IsEpochDue(epoch, graceSec, nowUnix uint64) bool {
	next, c0 := bits.Add64(epoch, 1, 0)
	if c0 != 0 {
		return false
	}
	hi, prod := bits.Mul64(next, t.epochDuration())
	if hi != 0 {
		return false
	}
	end, c1 := bits.Add64(t.GenesisTs, prod, 0)
	if c1 != 0 {
		return false
	}
	cutoff, c2 := bits.Add64(end, graceSec, 0)
	if c2 != 0 {
		return false
	}
	return nowUnix >= cutoff
}
