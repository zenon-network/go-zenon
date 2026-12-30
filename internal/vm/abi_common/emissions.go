package abi_common

import (
	"github.com/zenon-network/go-zenon-v1/internal/common"
)

// Canonical epoch timing and reward schedule constants (spec/06 §1.1, §1.3).
const (
	SecsInDay                   uint64 = 86_400
	RewardTickDurationInEpochs  uint64 = 30
	MomentumsPerEpoch           uint64 = 8_640
	UpdateMinMomentumHeightDiff uint64 = 300
	EpochUpdateGracePeriodSec   int64  = 3_600
	MaxRewardEpochsPerCall             = 50
)

// NetworkZnnRewardConfig holds the exact 11-entry Alphanet ZNN epoch emission
// schedule in smallest units (10^-8 ZNN). Ticks >= 10 stay at entry 10 forever
// (spec/06 §1.1).
var NetworkZnnRewardConfig = [11]common.Uint256{
	common.FromUint64(1_440_000_000_000), // Tick 0  (e =   0.. 29): 14,400 ZNN
	common.FromUint64(864_000_000_000),   // Tick 1  (e =  30.. 59):  8,640 ZNN
	common.FromUint64(720_000_000_000),   // Tick 2  (e =  60.. 89):  7,200 ZNN
	common.FromUint64(1_008_000_000_000), // Tick 3  (e =  90..119): 10,080 ZNN
	common.FromUint64(720_000_000_000),   // Tick 4  (e = 120..149):  7,200 ZNN
	common.FromUint64(576_000_000_000),   // Tick 5  (e = 150..179):  5,760 ZNN
	common.FromUint64(1_008_000_000_000), // Tick 6  (e = 180..209): 10,080 ZNN
	common.FromUint64(576_000_000_000),   // Tick 7  (e = 210..239):  5,760 ZNN
	common.FromUint64(432_000_000_000),   // Tick 8  (e = 240..269):  4,320 ZNN
	common.FromUint64(1_008_000_000_000), // Tick 9  (e = 270..299): 10,080 ZNN
	common.FromUint64(432_000_000_000),   // Tick >=10 (e >= 300):    4,320 ZNN
}

// NetworkQsrRewardConfig holds the exact 8-entry Alphanet QSR epoch emission
// schedule in smallest units (10^-8 QSR). Ticks >= 7 stay at entry 7 forever
// (spec/06 §1.1).
var NetworkQsrRewardConfig = [8]common.Uint256{
	common.FromUint64(2_000_000_000_000), // Tick 0 (e =   0.. 29): 20,000 QSR
	common.FromUint64(2_000_000_000_000), // Tick 1 (e =  30.. 59): 20,000 QSR
	common.FromUint64(2_000_000_000_000), // Tick 2 (e =  60.. 89): 20,000 QSR
	common.FromUint64(2_000_000_000_000), // Tick 3 (e =  90..119): 20,000 QSR
	common.FromUint64(1_500_000_000_000), // Tick 4 (e = 120..149): 15,000 QSR
	common.FromUint64(1_500_000_000_000), // Tick 5 (e = 150..179): 15,000 QSR
	common.FromUint64(1_500_000_000_000), // Tick 6 (e = 180..209): 15,000 QSR
	common.FromUint64(500_000_000_000),   // Tick >=7 (e >= 210):    5,000 QSR
}

// ZnnRewardForEpoch returns total network ZNN emission for epoch e (spec/06 §1.1).
func ZnnRewardForEpoch(epoch uint64) common.Uint256 {
	tick := epoch / RewardTickDurationInEpochs
	last := uint64(len(NetworkZnnRewardConfig) - 1)
	if tick > last {
		tick = last
	}
	return NetworkZnnRewardConfig[tick]
}

// QsrRewardForEpoch returns total network QSR emission for epoch e (spec/06 §1.1).
func QsrRewardForEpoch(epoch uint64) common.Uint256 {
	tick := epoch / RewardTickDurationInEpochs
	last := uint64(len(NetworkQsrRewardConfig) - 1)
	if tick > last {
		tick = last
	}
	return NetworkQsrRewardConfig[tick]
}

// PillarRewardPerMomentum returns (delegationPerMom, producingPerMom) for epoch e
// using exact TruncDiv toward 0 (spec/06 §1.1):
//
//	delegationPerMom = ((ZnnEpoch(e) * 24) / 100) / 8640
//	producingPerMom  = ((ZnnEpoch(e) * 50) / 100) / 8640
func PillarRewardPerMomentum(epoch uint64) (delegationPerMom, producingPerMom common.Uint256) {
	znn := ZnnRewardForEpoch(epoch)
	hundred := common.FromUint64(100)
	moms := common.FromUint64(MomentumsPerEpoch)

	delPool, _ := znn.MulDiv(common.FromUint64(24), hundred)
	delegationPerMom, _, _ = delPool.DivMod(moms)

	prodPool, _ := znn.MulDiv(common.FromUint64(50), hundred)
	producingPerMom, _, _ = prodPool.DivMod(moms)
	return delegationPerMom, producingPerMom
}

// SentinelRewardForEpoch returns (znn, qsr) allocated to SentinelContract for
// epoch e using exact TruncDiv toward 0 (13% ZNN, 25% QSR; spec/06 §1.1).
func SentinelRewardForEpoch(epoch uint64) (znn, qsr common.Uint256) {
	hundred := common.FromUint64(100)
	znn, _ = ZnnRewardForEpoch(epoch).MulDiv(common.FromUint64(13), hundred)
	qsr, _ = QsrRewardForEpoch(epoch).MulDiv(common.FromUint64(25), hundred)
	return znn, qsr
}

// LiquidityRewardForEpoch returns (znn, qsr) allocated to LiquidityContract for
// epoch e using exact TruncDiv toward 0 (13% ZNN, 25% QSR; spec/06 §1.1).
func LiquidityRewardForEpoch(epoch uint64) (znn, qsr common.Uint256) {
	hundred := common.FromUint64(100)
	znn, _ = ZnnRewardForEpoch(epoch).MulDiv(common.FromUint64(13), hundred)
	qsr, _ = QsrRewardForEpoch(epoch).MulDiv(common.FromUint64(25), hundred)
	return znn, qsr
}

// StakeQsrRewardPerEpoch returns QSR allocated to StakeContract for epoch e
// using exact TruncDiv toward 0 (50% QSR; spec/06 §1.1).
func StakeQsrRewardPerEpoch(epoch uint64) common.Uint256 {
	qsr, _ := QsrRewardForEpoch(epoch).MulDiv(common.FromUint64(50), common.FromUint64(100))
	return qsr
}
