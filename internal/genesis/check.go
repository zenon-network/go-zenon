package genesis

import (
	"errors"
	"fmt"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// PillarStakeAmount is the exact ZNN stake required per Pillar (15,000 ZNN = 15,000 * 10^8).
const PillarStakeAmount uint64 = 15_000 * 100_000_000

// CheckGenesis sentinel errors.
var (
	ErrNilGenesisConfig        = errors.New("genesis: nil config")
	ErrMissingSporkAddress     = errors.New("genesis: missing spork address")
	ErrMissingSwapConfig       = errors.New("genesis: missing swap config")
	ErrMissingTokenConfig      = errors.New("genesis: missing token config")
	ErrMissingPillarConfig     = errors.New("genesis: missing pillar config")
	ErrMissingPlasmaConfig     = errors.New("genesis: missing plasma config")
	ErrMissingGenesisBlocks    = errors.New("genesis: missing genesis blocks")
	ErrInvalidContractBalance  = errors.New("genesis: unexpected token standard on embedded contract")
	ErrInvalidChainIdentifier  = errors.New("genesis: chain identifier must be non-zero")
	ErrInvalidGenesisTimestamp = errors.New("genesis: timestamp must be non-negative")
	ErrNilGenesisBlock         = errors.New("genesis: nil genesis block config")
	ErrDuplicateGenesisAddress = errors.New("genesis: duplicate genesis block address")
	ErrSupplyOverflow          = errors.New("genesis: balance supply sum overflows uint256")
	ErrInvalidFusion           = errors.New("genesis: invalid fusion entry")
	ErrDuplicateFusionID       = errors.New("genesis: duplicate fusion id")
	ErrInvalidFusionAmount     = errors.New("genesis: fusion amount must be >= 10 QSR and a multiple of 1 QSR")
	ErrInvalidPlasmaVariables  = errors.New("genesis: invalid PlasmaConfig.Variables")
	ErrPlasmaBalanceMismatch   = errors.New("genesis: PlasmaContract QSR balance does not equal sum of fusions")
	ErrInvalidPillar           = errors.New("genesis: invalid pillar entry")
	ErrDuplicatePillarName     = errors.New("genesis: duplicate pillar name")
	ErrDuplicatePillarProducer = errors.New("genesis: duplicate pillar producing address")
	ErrInvalidPillarAmount     = errors.New("genesis: pillar stake amount must equal 15,000 ZNN")
	ErrInvalidPillarPercentage = errors.New("genesis: pillar reward percentage exceeds 100")
	ErrInvalidDelegation       = errors.New("genesis: invalid delegation entry")
	ErrDuplicateDelegation     = errors.New("genesis: duplicate delegation backer")
	ErrUnknownDelegationPillar = errors.New("genesis: delegation references unknown pillar")
	ErrInvalidLegacyPillar     = errors.New("genesis: invalid legacy pillar entry")
	ErrDuplicateLegacyPillar   = errors.New("genesis: duplicate legacy pillar keyIdHash")
	ErrPillarBalanceMismatch   = errors.New("genesis: PillarContract ZNN balance does not equal sum of pillars")
	ErrSwapBalanceNonZero      = errors.New("genesis: SwapContract ZNN and QSR balances must both be zero")
	ErrInvalidSwapEntry        = errors.New("genesis: invalid swap entry")
	ErrDuplicateSwapEntry      = errors.New("genesis: duplicate swap entry keyIdHash")
	ErrInvalidSpork            = errors.New("genesis: invalid spork entry")
	ErrDuplicateSporkID        = errors.New("genesis: duplicate spork id")
	ErrInvalidToken            = errors.New("genesis: invalid token entry")
	ErrDuplicateTokenStandard  = errors.New("genesis: duplicate token standard")
	ErrTokenSupplyExceedsMax   = errors.New("genesis: token totalSupply exceeds maxSupply")
	ErrTokenSupplyMismatch     = errors.New("genesis: token totalSupply does not equal sum of genesis balances")
	ErrUndeclaredTokenStandard = errors.New("genesis: genesis block carries balance for undeclared token standard")
)

// CheckGenesis validates all spec/04 §3.3 supply, uniqueness, and conservation invariants on cfg.
func CheckGenesis(cfg *GenesisConfig) error {
	if cfg == nil {
		return ErrNilGenesisConfig
	}
	if cfg.SporkAddress == nil {
		return ErrMissingSporkAddress
	}
	if cfg.GenesisBlocks == nil {
		return ErrMissingGenesisBlocks
	}
	if cfg.TokenConfig == nil {
		return ErrMissingTokenConfig
	}
	if cfg.PillarConfig == nil {
		return ErrMissingPillarConfig
	}
	if cfg.PlasmaConfig == nil {
		return ErrMissingPlasmaConfig
	}
	if cfg.SwapConfig == nil {
		return ErrMissingSwapConfig
	}

	// 1. Validate GenesisBlocks uniqueness and accumulate distributed supply per ZTS.
	blocksByAddr := make(map[types.Address]*GenesisBlockConfig, len(cfg.GenesisBlocks))
	distributed := make(map[types.ZenonTokenStandard]common.Uint256)
	seenZTSInBlocks := make(map[types.ZenonTokenStandard]bool)

	for i, blk := range cfg.GenesisBlocks {
		if blk == nil {
			return fmt.Errorf("%w at index %d", ErrNilGenesisBlock, i)
		}
		if _, dup := blocksByAddr[blk.Address]; dup {
			return fmt.Errorf("%w: %s", ErrDuplicateGenesisAddress, blk.Address)
		}
		blocksByAddr[blk.Address] = blk

		for zts, amt := range blk.BalanceList {
			if zts == types.ZeroTokenStandard {
				return fmt.Errorf("%w: zero token standard on %s", ErrUndeclaredTokenStandard, blk.Address)
			}
			seenZTSInBlocks[zts] = true
			sum, overflow := distributed[zts].Add(amt)
			if overflow {
				return fmt.Errorf("%w: %s", ErrSupplyOverflow, zts)
			}
			distributed[zts] = sum
		}
	}

	balanceOf := func(addr types.Address, zts types.ZenonTokenStandard) common.Uint256 {
		blk := blocksByAddr[addr]
		if blk == nil {
			return common.ZeroUint256()
		}
		return blk.BalanceList[zts]
	}

	// 2. Validate PlasmaConfig fusions and PlasmaContract QSR balance conservation.
	minFusion := common.FromUint64(pow.FuseMinAmount)
	unitFusion := common.FromUint64(pow.CostPerFusionUnit)
	totalFusedQsr := common.ZeroUint256()

	if cfg.PlasmaConfig != nil {
		for i, f := range cfg.PlasmaConfig.Fusions {
			if f == nil {
				return fmt.Errorf("%w: nil at index %d", ErrInvalidFusion, i)
			}
			if f.Owner == types.ZeroAddress || f.Beneficiary == types.ZeroAddress {
				return fmt.Errorf("%w: zero owner or beneficiary at index %d", ErrInvalidFusion, i)
			}

			if f.Amount.Cmp(minFusion) < 0 {
				return fmt.Errorf("%w: fusion %s has %s", ErrInvalidFusionAmount, f.Id, f.Amount)
			}
			_, rem, _ := f.Amount.DivMod(unitFusion)
			if !rem.IsZero() {
				return fmt.Errorf("%w: fusion %s has non-unit amount %s", ErrInvalidFusionAmount, f.Id, f.Amount)
			}
			var overflow bool
			totalFusedQsr, overflow = totalFusedQsr.Add(f.Amount)
			if overflow {
				return fmt.Errorf("%w: fusions", ErrSupplyOverflow)
			}
		}
		if cfg.PlasmaConfig.Variables != nil {
			if cfg.ChainIdentifier == common.AlphanetParams().ChainIdentifier() {
				return fmt.Errorf("%w: PlasmaConfig.Variables is forbidden on Alphanet (chainIdentifier=%d)",
					ErrInvalidPlasmaVariables, cfg.ChainIdentifier)
			}
			if err := cfg.PlasmaConfig.Variables.ToPowVariables().Validate(); err != nil {
				return fmt.Errorf("%w: %v", ErrInvalidPlasmaVariables, err)
			}
		}
	}

	plasmaQsr := balanceOf(types.PlasmaContract, types.QsrTokenStandard)
	if plasmaQsr.Cmp(totalFusedQsr) != 0 {
		return fmt.Errorf("%w: contract=%s fusions=%s", ErrPlasmaBalanceMismatch, plasmaQsr, totalFusedQsr)
	}
	if blk := blocksByAddr[types.PlasmaContract]; blk != nil {
		for zts := range blk.BalanceList {
			if zts != types.QsrTokenStandard {
				return fmt.Errorf("%w: PlasmaContract holds %s", ErrInvalidContractBalance, zts)
			}
		}
	}

	// 3. Validate PillarConfig pillars, delegations, legacy pillars, and PillarContract ZNN conservation.
	wantPillarStake := common.FromUint64(PillarStakeAmount)
	totalPillarZnn := common.ZeroUint256()

	if cfg.PillarConfig != nil {
		seenProducers := make(map[types.Address]struct{}, len(cfg.PillarConfig.Pillars))

		for i, p := range cfg.PillarConfig.Pillars {
			if p == nil {
				return fmt.Errorf("%w: nil at index %d", ErrInvalidPillar, i)
			}
			if p.Name == "" {
				return fmt.Errorf("%w: empty name at index %d", ErrInvalidPillar, i)
			}

			if p.BlockProducingAddress == types.ZeroAddress ||
				p.RewardWithdrawAddress == types.ZeroAddress ||
				p.StakeAddress == types.ZeroAddress {
				return fmt.Errorf("%w: zero address on pillar %q", ErrInvalidPillar, p.Name)
			}
			if _, dup := seenProducers[p.BlockProducingAddress]; dup {
				return fmt.Errorf("%w: %s", ErrDuplicatePillarProducer, p.BlockProducingAddress)
			}
			seenProducers[p.BlockProducingAddress] = struct{}{}

			if p.Amount.Cmp(wantPillarStake) != 0 {
				return fmt.Errorf("%w: pillar %q has %s", ErrInvalidPillarAmount, p.Name, p.Amount)
			}
			var overflow bool
			totalPillarZnn, overflow = totalPillarZnn.Add(p.Amount)
			if overflow {
				return fmt.Errorf("%w: pillars", ErrSupplyOverflow)
			}
		}

		seenBackers := make(map[types.Address]struct{}, len(cfg.PillarConfig.Delegations))
		for i, d := range cfg.PillarConfig.Delegations {
			if d == nil || d.Backer == types.ZeroAddress || d.Name == "" {
				return fmt.Errorf("%w at index %d", ErrInvalidDelegation, i)
			}
			if _, dup := seenBackers[d.Backer]; dup {
				return fmt.Errorf("%w: %s", ErrDuplicateDelegation, d.Backer)
			}
			seenBackers[d.Backer] = struct{}{}
		}

		seenLegacy := make(map[types.Hash]struct{}, len(cfg.PillarConfig.LegacyPillars))
		for i, lp := range cfg.PillarConfig.LegacyPillars {
			if lp == nil || lp.PillarCount == 0 {
				return fmt.Errorf("%w at index %d", ErrInvalidLegacyPillar, i)
			}
			if _, dup := seenLegacy[lp.KeyIdHash]; dup {
				return fmt.Errorf("%w: %s", ErrDuplicateLegacyPillar, lp.KeyIdHash)
			}
			seenLegacy[lp.KeyIdHash] = struct{}{}
		}
	}

	pillarZnn := balanceOf(types.PillarContract, types.ZnnTokenStandard)
	if pillarZnn.Cmp(totalPillarZnn) != 0 {
		return fmt.Errorf("%w: contract=%s pillars=%s", ErrPillarBalanceMismatch, pillarZnn, totalPillarZnn)
	}
	if blk := blocksByAddr[types.PillarContract]; blk != nil {
		for zts := range blk.BalanceList {
			if zts != types.ZnnTokenStandard {
				return fmt.Errorf("%w: PillarContract holds %s", ErrInvalidContractBalance, zts)
			}
		}
	}

	// 4. Validate SwapContract ZNN & QSR balances are both 0 (and no other ZTS), and SwapConfig entries are unique.
	if swapZnn := balanceOf(types.SwapContract, types.ZnnTokenStandard); !swapZnn.IsZero() {
		return fmt.Errorf("%w: ZNN=%s", ErrSwapBalanceNonZero, swapZnn)
	}
	if swapQsr := balanceOf(types.SwapContract, types.QsrTokenStandard); !swapQsr.IsZero() {
		return fmt.Errorf("%w: QSR=%s", ErrSwapBalanceNonZero, swapQsr)
	}
	if blk := blocksByAddr[types.SwapContract]; blk != nil {
		for zts := range blk.BalanceList {
			if zts != types.ZnnTokenStandard && zts != types.QsrTokenStandard {
				return fmt.Errorf("%w: SwapContract holds %s", ErrInvalidContractBalance, zts)
			}
		}
	}
	if cfg.SwapConfig != nil {
		seenSwap := make(map[types.Hash]struct{}, len(cfg.SwapConfig.Entries))
		for i, e := range cfg.SwapConfig.Entries {
			if e == nil {
				return fmt.Errorf("%w: nil at index %d", ErrInvalidSwapEntry, i)
			}
			if _, dup := seenSwap[e.KeyIdHash]; dup {
				return fmt.Errorf("%w: %s", ErrDuplicateSwapEntry, e.KeyIdHash)
			}
			seenSwap[e.KeyIdHash] = struct{}{}
		}
	}

	// 5. Validate optional SporkConfig uniqueness.
	if cfg.SporkConfig != nil {
		seenSporks := make(map[types.Hash]struct{}, len(cfg.SporkConfig.Sporks))
		for i, sp := range cfg.SporkConfig.Sporks {
			if sp == nil {
				return fmt.Errorf("%w: nil at index %d", ErrInvalidSpork, i)
			}
			if _, dup := seenSporks[sp.Id]; dup {
				return fmt.Errorf("%w: %s", ErrDuplicateSporkID, sp.Id)
			}
			seenSporks[sp.Id] = struct{}{}
		}
	}

	// 6. Validate TokenConfig uniqueness, TotalSupply <= MaxSupply, exact supply conservation,
	//    and reject any undeclared ZTS appearing in GenesisBlocks.
	declaredTokens := make(map[types.ZenonTokenStandard]bool)
	if cfg.TokenConfig != nil {
		for i, tok := range cfg.TokenConfig.Tokens {
			if tok == nil || tok.TokenStandard == types.ZeroTokenStandard {
				return fmt.Errorf("%w at index %d", ErrInvalidToken, i)
			}
			if declaredTokens[tok.TokenStandard] {
				return fmt.Errorf("%w: %s", ErrDuplicateTokenStandard, tok.TokenStandard)
			}
			declaredTokens[tok.TokenStandard] = true

			if tok.TotalSupply.Cmp(tok.MaxSupply) > 0 {
				return fmt.Errorf("%w: %s total=%s max=%s",
					ErrTokenSupplyExceedsMax, tok.TokenStandard, tok.TotalSupply, tok.MaxSupply)
			}
			dist := distributed[tok.TokenStandard]
			if tok.TotalSupply.Cmp(dist) != 0 {
				return fmt.Errorf("%w: %s total=%s distributed=%s",
					ErrTokenSupplyMismatch, tok.TokenStandard, tok.TotalSupply, dist)
			}
		}
	}

	for zts := range seenZTSInBlocks {
		if !declaredTokens[zts] {
			return fmt.Errorf("%w: %s", ErrUndeclaredTokenStandard, zts)
		}
	}

	return nil
}
