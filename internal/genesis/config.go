package genesis

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/zenon-network/go-zenon-v1/internal/codec/jsonx"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

const maxGenesisJSONDepth = 64

// Genesis JSON parsing sentinel errors.
var (
	ErrInvalidGenesisJSON = errors.New("genesis: invalid genesis JSON")
	ErrInvalidAmount      = errors.New("genesis: invalid uint256 amount")
)

// GenesisConfig represents the complete canonical Zenon genesis configuration
// (spec/04 §3.3, spec/06, spec/07).
type GenesisConfig struct {
	ChainIdentifier     uint64                `json:"ChainIdentifier"`
	ExtraData           string                `json:"ExtraData"`
	GenesisTimestampSec int64                 `json:"GenesisTimestampSec"`
	SporkAddress        *types.Address        `json:"SporkAddress,omitempty"`
	PillarConfig        *PillarGenesisConfig  `json:"PillarConfig,omitempty"`
	TokenConfig         *TokenGenesisConfig   `json:"TokenConfig,omitempty"`
	PlasmaConfig        *PlasmaGenesisConfig  `json:"PlasmaConfig,omitempty"`
	SwapConfig          *SwapGenesisConfig    `json:"SwapConfig,omitempty"`
	SporkConfig         *SporkGenesisConfig   `json:"SporkConfig,omitempty"`
	GenesisBlocks       []*GenesisBlockConfig `json:"GenesisBlocks"`
}

// PillarGenesisConfig holds genesis Pillar, Delegation, and LegacyPillar records.
type PillarGenesisConfig struct {
	Pillars       []*PillarGenesisInfo       `json:"Pillars"`
	Delegations   []*DelegationGenesisInfo   `json:"Delegations"`
	LegacyPillars []*LegacyPillarGenesisInfo `json:"LegacyPillars"`
}

// PillarGenesisInfo matches PillarContract's pillarInfo ABI variable (spec/06 §3.1).
type PillarGenesisInfo struct {
	Name                         string         `json:"Name"`
	BlockProducingAddress        types.Address  `json:"BlockProducingAddress"`
	RewardWithdrawAddress        types.Address  `json:"RewardWithdrawAddress"`
	StakeAddress                 types.Address  `json:"StakeAddress"`
	Amount                       common.Uint256 `json:"Amount"`
	RegistrationTime             int64          `json:"RegistrationTime"`
	RevokeTime                   int64          `json:"RevokeTime"`
	GiveBlockRewardPercentage    uint8          `json:"GiveBlockRewardPercentage"`
	GiveDelegateRewardPercentage uint8          `json:"GiveDelegateRewardPercentage"`
	PillarType                   uint8          `json:"PillarType"`
}

// DelegationGenesisInfo matches PillarContract's delegationInfo ABI variable (spec/06 §3.1).
type DelegationGenesisInfo struct {
	Name   string        `json:"Name"`
	Backer types.Address `json:"Backer"`
}

// LegacyPillarGenesisInfo matches PillarContract's LegacyPillarEntry ABI variable (spec/06 §3.1).
type LegacyPillarGenesisInfo struct {
	KeyIdHash   types.Hash `json:"KeyIdHash"`
	PillarCount uint8      `json:"pillarCount"`
}

// TokenGenesisConfig holds genesis TokenContract records.
type TokenGenesisConfig struct {
	Tokens []*TokenGenesisInfo `json:"Tokens"`
}

// TokenGenesisInfo matches TokenContract's tokenInfo ABI variable (spec/06 §4).
type TokenGenesisInfo struct {
	Owner         types.Address            `json:"Owner"`
	TokenName     string                   `json:"TokenName"`
	TokenSymbol   string                   `json:"TokenSymbol"`
	TokenDomain   string                   `json:"TokenDomain"`
	TotalSupply   common.Uint256           `json:"TotalSupply"`
	MaxSupply     common.Uint256           `json:"MaxSupply"`
	Decimals      uint8                    `json:"Decimals"`
	IsMintable    bool                     `json:"IsMintable"`
	IsBurnable    bool                     `json:"IsBurnable"`
	IsUtility     bool                     `json:"IsUtility"`
	TokenStandard types.ZenonTokenStandard `json:"TokenStandard"`
}

// PlasmaGenesisConfig holds genesis PlasmaContract fusion entries and optional
// initial Dynamic Plasma controller variables.
type PlasmaGenesisConfig struct {
	Fusions   []*FusionGenesisInfo        `json:"Fusions"`
	Variables *PlasmaVariablesGenesisInfo `json:"Variables,omitempty"`
}

// PlasmaVariablesGenesisInfo configures optional initial Dynamic Plasma
// controller variables written to PlasmaContract storage key [0x03] at genesis
// height 1. Omitted on Alphanet mainnet genesis (uses protocol defaults).
type PlasmaVariablesGenesisInfo struct {
	MaxBasePlasmaInMomentum uint64 `json:"MaxBasePlasmaInMomentum"`
	FusedPlasmaTarget       uint64 `json:"FusedPlasmaTarget"`
	PowPlasmaTarget         uint64 `json:"PowPlasmaTarget"`
	MaxPriceChangePercent   uint8  `json:"MaxPriceChangePercent"`
	PriceChangeDenominator  uint8  `json:"PriceChangeDenominator"`
}

// ToPowVariables converts v into a pow.PlasmaVariables struct.
func (v PlasmaVariablesGenesisInfo) ToPowVariables() pow.PlasmaVariables {
	return pow.PlasmaVariables{
		MaxBasePlasmaInMomentum: v.MaxBasePlasmaInMomentum,
		FusedPlasmaTarget:       v.FusedPlasmaTarget,
		PowPlasmaTarget:         v.PowPlasmaTarget,
		MaxPriceChangePercent:   v.MaxPriceChangePercent,
		PriceChangeDenominator:  v.PriceChangeDenominator,
	}
}

// PlasmaVariablesGenesisFromPow converts pow.PlasmaVariables into a genesis config entry.
func PlasmaVariablesGenesisFromPow(v pow.PlasmaVariables) *PlasmaVariablesGenesisInfo {
	return &PlasmaVariablesGenesisInfo{
		MaxBasePlasmaInMomentum: v.MaxBasePlasmaInMomentum,
		FusedPlasmaTarget:       v.FusedPlasmaTarget,
		PowPlasmaTarget:         v.PowPlasmaTarget,
		MaxPriceChangePercent:   v.MaxPriceChangePercent,
		PriceChangeDenominator:  v.PriceChangeDenominator,
	}
}

// FusionGenesisInfo matches PlasmaContract's fusionInfo ABI variable (spec/06 §2.1).
type FusionGenesisInfo struct {
	Owner            types.Address  `json:"Owner"`
	Id               types.Hash     `json:"Id"`
	Amount           common.Uint256 `json:"Amount"`
	ExpirationHeight uint64         `json:"ExpirationHeight"`
	Beneficiary      types.Address  `json:"Beneficiary"`
}

// SwapGenesisConfig holds genesis SwapContract entries keyed by 32-byte KeyIdHash.
type SwapGenesisConfig struct {
	Entries []*SwapGenesisEntry `json:"Entries"`
}

// SwapGenesisEntry matches SwapContract's swapEntry ABI variable (spec/07 §2).
type SwapGenesisEntry struct {
	KeyIdHash types.Hash     `json:"KeyIdHash"`
	Znn       common.Uint256 `json:"Znn"`
	Qsr       common.Uint256 `json:"Qsr"`
}

// SporkGenesisConfig holds optional genesis SporkContract entries.
// When SporkConfig is nil, no SporkContract genesis block is created (spec/04 §3.3).
type SporkGenesisConfig struct {
	Sporks []*SporkGenesisInfo `json:"Sporks"`
}

// SporkGenesisInfo matches SporkContract's sporkInfo ABI variable (spec/06 §7).
type SporkGenesisInfo struct {
	Id                types.Hash `json:"Id"`
	Name              string     `json:"Name"`
	Description       string     `json:"Description"`
	Activated         bool       `json:"Activated"`
	EnforcementHeight uint64     `json:"EnforcementHeight"`
}

// GenesisBlockConfig defines an account's initial genesis token balances.
type GenesisBlockConfig struct {
	Address     types.Address                               `json:"Address"`
	BalanceList map[types.ZenonTokenStandard]common.Uint256 `json:"BalanceList"`
}

// jsonAmount parses a Uint256 from either a JSON decimal string or an unsigned JSON integer
// token, enforcing jsonx.CheckAmountDigits (<= 77 digits) before integer parsing.
type jsonAmount struct {
	val common.Uint256
}

func (a *jsonAmount) UnmarshalJSON(raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		a.val = common.ZeroUint256()
		return nil
	}

	var s string
	if trimmed[0] == '"' {
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidAmount, err)
		}
	} else {
		// Bare JSON integer token (must consist of ASCII digits only; rejects signs, decimals, exponents).
		s = string(trimmed)
	}

	if err := jsonx.CheckAmountDigits(s); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidAmount, err)
	}
	u, err := jsonx.ParseAmountUint256(s)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidAmount, err)
	}
	a.val = u
	return nil
}

// UnmarshalJSON parses PillarGenesisConfig accepting both canonical Alphanet
// "LegacyEntries" and the "LegacyPillars" alias (case-insensitively).
func (pc *PillarGenesisConfig) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var out PillarGenesisConfig
	err := jsonx.IterObject(trimmed, maxGenesisJSONDepth, func(k string, rawVal []byte) error {
		switch {
		case jsonx.EqualFoldASCII(k, "Pillars"):
			return json.Unmarshal(rawVal, &out.Pillars)
		case jsonx.EqualFoldASCII(k, "Delegations"):
			return json.Unmarshal(rawVal, &out.Delegations)
		case jsonx.EqualFoldASCII(k, "LegacyEntries"), jsonx.EqualFoldASCII(k, "LegacyPillars"):
			return json.Unmarshal(rawVal, &out.LegacyPillars)
		default:
			return nil
		}
	})
	if err != nil {
		return err
	}
	*pc = out
	return nil
}

// UnmarshalJSON parses LegacyPillarGenesisInfo accepting both canonical
// "pillarCount" and "NumPillars" aliases (case-insensitively, last-occurrence-wins).
func (lp *LegacyPillarGenesisInfo) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var out LegacyPillarGenesisInfo
	err := jsonx.IterObject(trimmed, maxGenesisJSONDepth, func(k string, rawVal []byte) error {
		switch {
		case jsonx.EqualFoldASCII(k, "KeyIdHash"):
			return json.Unmarshal(rawVal, &out.KeyIdHash)
		case jsonx.EqualFoldASCII(k, "PillarCount"), jsonx.EqualFoldASCII(k, "NumPillars"):
			return json.Unmarshal(rawVal, &out.PillarCount)
		default:
			return nil
		}
	})
	if err != nil {
		return err
	}
	*lp = out
	return nil
}

// UnmarshalJSON parses PillarGenesisInfo enforcing <= 77-digit decimal amount bounds.
func (p *PillarGenesisInfo) UnmarshalJSON(data []byte) error {
	var raw struct {
		Name                         string        `json:"Name"`
		BlockProducingAddress        types.Address `json:"BlockProducingAddress"`
		RewardWithdrawAddress        types.Address `json:"RewardWithdrawAddress"`
		StakeAddress                 types.Address `json:"StakeAddress"`
		Amount                       jsonAmount    `json:"Amount"`
		RegistrationTime             int64         `json:"RegistrationTime"`
		RevokeTime                   int64         `json:"RevokeTime"`
		GiveBlockRewardPercentage    uint8         `json:"GiveBlockRewardPercentage"`
		GiveDelegateRewardPercentage uint8         `json:"GiveDelegateRewardPercentage"`
		PillarType                   uint8         `json:"PillarType"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*p = PillarGenesisInfo{
		Name:                         raw.Name,
		BlockProducingAddress:        raw.BlockProducingAddress,
		RewardWithdrawAddress:        raw.RewardWithdrawAddress,
		StakeAddress:                 raw.StakeAddress,
		Amount:                       raw.Amount.val,
		RegistrationTime:             raw.RegistrationTime,
		RevokeTime:                   raw.RevokeTime,
		GiveBlockRewardPercentage:    raw.GiveBlockRewardPercentage,
		GiveDelegateRewardPercentage: raw.GiveDelegateRewardPercentage,
		PillarType:                   raw.PillarType,
	}
	return nil
}

// UnmarshalJSON parses TokenGenesisInfo enforcing <= 77-digit decimal amount bounds.
func (t *TokenGenesisInfo) UnmarshalJSON(data []byte) error {
	var raw struct {
		Owner         types.Address            `json:"Owner"`
		TokenName     string                   `json:"TokenName"`
		TokenSymbol   string                   `json:"TokenSymbol"`
		TokenDomain   string                   `json:"TokenDomain"`
		TotalSupply   jsonAmount               `json:"TotalSupply"`
		MaxSupply     jsonAmount               `json:"MaxSupply"`
		Decimals      uint8                    `json:"Decimals"`
		IsMintable    bool                     `json:"IsMintable"`
		IsBurnable    bool                     `json:"IsBurnable"`
		IsUtility     bool                     `json:"IsUtility"`
		TokenStandard types.ZenonTokenStandard `json:"TokenStandard"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*t = TokenGenesisInfo{
		Owner:         raw.Owner,
		TokenName:     raw.TokenName,
		TokenSymbol:   raw.TokenSymbol,
		TokenDomain:   raw.TokenDomain,
		TotalSupply:   raw.TotalSupply.val,
		MaxSupply:     raw.MaxSupply.val,
		Decimals:      raw.Decimals,
		IsMintable:    raw.IsMintable,
		IsBurnable:    raw.IsBurnable,
		IsUtility:     raw.IsUtility,
		TokenStandard: raw.TokenStandard,
	}
	return nil
}

// UnmarshalJSON parses FusionGenesisInfo enforcing <= 77-digit decimal amount
// bounds and accepting both canonical JSON keys ("withdrawHeight",
// "beneficiaryAddress") and struct-field aliases ("ExpirationHeight",
// "Beneficiary") case-insensitively (P2-03).
func (f *FusionGenesisInfo) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var out FusionGenesisInfo
	err := jsonx.IterObject(trimmed, maxGenesisJSONDepth, func(k string, rawVal []byte) error {
		switch {
		case jsonx.EqualFoldASCII(k, "Owner"):
			return json.Unmarshal(rawVal, &out.Owner)
		case jsonx.EqualFoldASCII(k, "Id"):
			return json.Unmarshal(rawVal, &out.Id)
		case jsonx.EqualFoldASCII(k, "Amount"):
			var amt jsonAmount
			if err := amt.UnmarshalJSON(rawVal); err != nil {
				return err
			}
			out.Amount = amt.val
			return nil
		case jsonx.EqualFoldASCII(k, "withdrawHeight"), jsonx.EqualFoldASCII(k, "ExpirationHeight"):
			return json.Unmarshal(rawVal, &out.ExpirationHeight)
		case jsonx.EqualFoldASCII(k, "beneficiaryAddress"), jsonx.EqualFoldASCII(k, "Beneficiary"):
			return json.Unmarshal(rawVal, &out.Beneficiary)
		default:
			return nil
		}
	})
	if err != nil {
		return err
	}
	*f = out
	return nil
}

// UnmarshalJSON parses SwapGenesisEntry enforcing <= 77-digit decimal amount bounds.
func (s *SwapGenesisEntry) UnmarshalJSON(data []byte) error {
	var raw struct {
		KeyIdHash types.Hash `json:"KeyIdHash"`
		Znn       jsonAmount `json:"Znn"`
		Qsr       jsonAmount `json:"Qsr"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*s = SwapGenesisEntry{
		KeyIdHash: raw.KeyIdHash,
		Znn:       raw.Znn.val,
		Qsr:       raw.Qsr.val,
	}
	return nil
}

// UnmarshalJSON parses SwapGenesisConfig supporting both Entries array format
// ([{"KeyIdHash","Znn","Qsr"}]) and hex-keyed Entries object format ({"<hex64>":{"Znn","Qsr"}}).
func (s *SwapGenesisConfig) UnmarshalJSON(data []byte) error {
	var raw struct {
		Entries json.RawMessage `json:"Entries"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	trimmed := bytes.TrimSpace(raw.Entries)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		s.Entries = nil
		return nil
	}
	switch trimmed[0] {
	case '[':
		var list []*SwapGenesisEntry
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return err
		}
		s.Entries = list
		return nil
	case '{':
		byHash := make(map[types.Hash]*SwapGenesisEntry)
		err := jsonx.IterObject(trimmed, maxGenesisJSONDepth, func(k string, rawVal []byte) error {
			h, err := types.ParseHash(k)
			if err != nil {
				return fmt.Errorf("%w: invalid swap keyIdHash %q: %v", ErrInvalidGenesisJSON, k, err)
			}
			var v struct {
				Znn jsonAmount `json:"Znn"`
				Qsr jsonAmount `json:"Qsr"`
			}
			if err := json.Unmarshal(rawVal, &v); err != nil {
				return err
			}
			// Deduplicate duplicate hex keys with last-occurrence-wins (spec/03 §3.3 #3).
			byHash[h] = &SwapGenesisEntry{
				KeyIdHash: h,
				Znn:       v.Znn.val,
				Qsr:       v.Qsr.val,
			}
			return nil
		})
		if err != nil {
			return err
		}
		entries := make([]*SwapGenesisEntry, 0, len(byHash))
		for _, e := range byHash {
			entries = append(entries, e)
		}
		slices.SortFunc(entries, func(a, b *SwapGenesisEntry) int {
			return a.KeyIdHash.Cmp(b.KeyIdHash)
		})
		s.Entries = entries
		return nil
	default:
		return fmt.Errorf("%w: SwapConfig.Entries must be array or object", ErrInvalidGenesisJSON)
	}
}

// UnmarshalJSON parses GenesisBlockConfig validating Bech32 ZTS keys and <= 77-digit amounts.
func (g *GenesisBlockConfig) UnmarshalJSON(data []byte) error {
	var raw struct {
		Address     types.Address   `json:"Address"`
		BalanceList json.RawMessage `json:"BalanceList"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	balances := make(map[types.ZenonTokenStandard]common.Uint256)
	trimmed := bytes.TrimSpace(raw.BalanceList)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if trimmed[0] != '{' {
			return fmt.Errorf("%w: BalanceList must be a JSON object", ErrInvalidGenesisJSON)
		}
		err := jsonx.IterObject(trimmed, maxGenesisJSONDepth, func(ztsStr string, rawAmt []byte) error {
			zts, err := types.ParseZTS(ztsStr)
			if err != nil {
				return fmt.Errorf("%w: invalid balanceList token standard %q: %v", ErrInvalidGenesisJSON, ztsStr, err)
			}
			var amt jsonAmount
			if err := amt.UnmarshalJSON(rawAmt); err != nil {
				return err
			}
			balances[zts] = amt.val
			return nil
		})
		if err != nil {
			return err
		}
	}
	g.Address = raw.Address
	g.BalanceList = balances
	return nil
}

// UnmarshalJSON parses GenesisConfig accepting GenesisBlocks as either a direct JSON array
// or a wrapped {"Blocks": [...]} object.
func (c *GenesisConfig) UnmarshalJSON(data []byte) error {
	var raw struct {
		ChainIdentifier     uint64               `json:"ChainIdentifier"`
		ExtraData           string               `json:"ExtraData"`
		GenesisTimestampSec int64                `json:"GenesisTimestampSec"`
		SporkAddress        *types.Address       `json:"SporkAddress,omitempty"`
		PillarConfig        *PillarGenesisConfig `json:"PillarConfig,omitempty"`
		TokenConfig         *TokenGenesisConfig  `json:"TokenConfig,omitempty"`
		PlasmaConfig        *PlasmaGenesisConfig `json:"PlasmaConfig,omitempty"`
		SwapConfig          *SwapGenesisConfig   `json:"SwapConfig,omitempty"`
		SporkConfig         *SporkGenesisConfig  `json:"SporkConfig,omitempty"`
		GenesisBlocks       json.RawMessage      `json:"GenesisBlocks"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}

	var blocks []*GenesisBlockConfig
	trimmed := bytes.TrimSpace(raw.GenesisBlocks)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		switch trimmed[0] {
		case '[':
			if err := json.Unmarshal(trimmed, &blocks); err != nil {
				return err
			}
		case '{':
			var wrapper struct {
				Blocks       []*GenesisBlockConfig `json:"Blocks"`
				SporkAddress *types.Address        `json:"SporkAddress,omitempty"`
			}
			if err := json.Unmarshal(trimmed, &wrapper); err != nil {
				return err
			}
			blocks = wrapper.Blocks
			if raw.SporkAddress == nil && wrapper.SporkAddress != nil {
				raw.SporkAddress = wrapper.SporkAddress
			}
		default:
			return fmt.Errorf("%w: GenesisBlocks must be array or object", ErrInvalidGenesisJSON)
		}
	}

	*c = GenesisConfig{
		ChainIdentifier:     raw.ChainIdentifier,
		ExtraData:           raw.ExtraData,
		GenesisTimestampSec: raw.GenesisTimestampSec,
		SporkAddress:        raw.SporkAddress,
		PillarConfig:        raw.PillarConfig,
		TokenConfig:         raw.TokenConfig,
		PlasmaConfig:        raw.PlasmaConfig,
		SwapConfig:          raw.SwapConfig,
		SporkConfig:         raw.SporkConfig,
		GenesisBlocks:       blocks,
	}
	return nil
}

// ParseGenesisJSON validates nesting depth and parses canonical genesis JSON into GenesisConfig.
func ParseGenesisJSON(data []byte) (*GenesisConfig, error) {
	if err := jsonx.CheckDepth(data, maxGenesisJSONDepth); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidGenesisJSON, err)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("%w: expected top-level JSON object", ErrInvalidGenesisJSON)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var cfg GenesisConfig
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidGenesisJSON, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("%w: unexpected trailing data", ErrInvalidGenesisJSON)
	}
	return &cfg, nil
}

// LoadGenesisFile reads path from disk and parses it with ParseGenesisJSON.
func LoadGenesisFile(path string) (*GenesisConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseGenesisJSON(data)
}

// EffectiveSporkAddress returns cfg.SporkAddress when explicitly configured,
// otherwise types.DefaultSporkAddress (Alphanet genesis spork authority).
func EffectiveSporkAddress(cfg *GenesisConfig) types.Address {
	if cfg != nil && cfg.SporkAddress != nil {
		return *cfg.SporkAddress
	}
	return types.DefaultSporkAddress
}

func formatGenesisAmount(u common.Uint256) (json.Number, error) {
	s := u.String()
	if err := jsonx.CheckAmountDigits(s); err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidAmount, err)
	}
	return json.Number(s), nil
}

// MarshalGenesisJSON encodes a GenesisConfig into canonical indented JSON,
// formatting every Uint256 amount as a validated <= 77-digit base-10 JSON
// number, emitting canonical "LegacyEntries" / "pillarCount", "withdrawHeight" /
// "beneficiaryAddress", and object-form "GenesisBlocks": {"Blocks": [...]},
// and rejecting nil entries so ParseGenesisJSON and reference Zenon parsers
// round-trip losslessly (P2-03).
func MarshalGenesisJSON(cfg *GenesisConfig) ([]byte, error) {
	if cfg == nil {
		return nil, ErrNilGenesisConfig
	}

	type jsonPillar struct {
		Name                         string        `json:"Name"`
		BlockProducingAddress        types.Address `json:"BlockProducingAddress"`
		RewardWithdrawAddress        types.Address `json:"RewardWithdrawAddress"`
		StakeAddress                 types.Address `json:"StakeAddress"`
		Amount                       json.Number   `json:"Amount"`
		RegistrationTime             int64         `json:"RegistrationTime"`
		RevokeTime                   int64         `json:"RevokeTime"`
		GiveBlockRewardPercentage    uint8         `json:"GiveBlockRewardPercentage"`
		GiveDelegateRewardPercentage uint8         `json:"GiveDelegateRewardPercentage"`
		PillarType                   uint8         `json:"PillarType"`
	}
	type jsonLegacyEntry struct {
		KeyIdHash   types.Hash `json:"KeyIdHash"`
		PillarCount uint8      `json:"pillarCount"`
	}
	type jsonPillarCfg struct {
		Pillars       []jsonPillar             `json:"Pillars"`
		Delegations   []*DelegationGenesisInfo `json:"Delegations,omitempty"`
		LegacyEntries []jsonLegacyEntry        `json:"LegacyEntries,omitempty"`
	}
	type jsonToken struct {
		Owner         types.Address            `json:"Owner"`
		TokenName     string                   `json:"TokenName"`
		TokenSymbol   string                   `json:"TokenSymbol"`
		TokenDomain   string                   `json:"TokenDomain"`
		TotalSupply   json.Number              `json:"TotalSupply"`
		MaxSupply     json.Number              `json:"MaxSupply"`
		Decimals      uint8                    `json:"Decimals"`
		IsMintable    bool                     `json:"IsMintable"`
		IsBurnable    bool                     `json:"IsBurnable"`
		IsUtility     bool                     `json:"IsUtility"`
		TokenStandard types.ZenonTokenStandard `json:"TokenStandard"`
	}
	type jsonTokenCfg struct {
		Tokens []jsonToken `json:"Tokens"`
	}
	type jsonFusion struct {
		Owner              types.Address `json:"Owner"`
		Id                 types.Hash    `json:"Id"`
		Amount             json.Number   `json:"Amount"`
		WithdrawHeight     uint64        `json:"withdrawHeight"`
		BeneficiaryAddress types.Address `json:"beneficiaryAddress"`
	}
	type jsonPlasmaCfg struct {
		Fusions   []jsonFusion                `json:"Fusions"`
		Variables *PlasmaVariablesGenesisInfo `json:"Variables,omitempty"`
	}
	type jsonSwapEntry struct {
		KeyIdHash types.Hash  `json:"KeyIdHash"`
		Znn       json.Number `json:"Znn"`
		Qsr       json.Number `json:"Qsr"`
	}
	type jsonSwapCfg struct {
		Entries []jsonSwapEntry `json:"Entries"`
	}
	type jsonBlock struct {
		Address     types.Address          `json:"Address"`
		BalanceList map[string]json.Number `json:"BalanceList"`
	}
	type jsonGenesisBlocks struct {
		Blocks []jsonBlock `json:"Blocks"`
	}
	type jsonGenesis struct {
		ChainIdentifier     uint64              `json:"ChainIdentifier"`
		ExtraData           string              `json:"ExtraData"`
		GenesisTimestampSec int64               `json:"GenesisTimestampSec"`
		SporkAddress        *types.Address      `json:"SporkAddress,omitempty"`
		PillarConfig        *jsonPillarCfg      `json:"PillarConfig,omitempty"`
		TokenConfig         *jsonTokenCfg       `json:"TokenConfig,omitempty"`
		PlasmaConfig        *jsonPlasmaCfg      `json:"PlasmaConfig,omitempty"`
		SwapConfig          *jsonSwapCfg        `json:"SwapConfig,omitempty"`
		SporkConfig         *SporkGenesisConfig `json:"SporkConfig,omitempty"`
		GenesisBlocks       jsonGenesisBlocks   `json:"GenesisBlocks"`
	}

	out := jsonGenesis{
		ChainIdentifier:     cfg.ChainIdentifier,
		ExtraData:           cfg.ExtraData,
		GenesisTimestampSec: cfg.GenesisTimestampSec,
		SporkAddress:        cfg.SporkAddress,
	}

	if cfg.SporkConfig != nil {
		for i, sp := range cfg.SporkConfig.Sporks {
			if sp == nil {
				return nil, fmt.Errorf("%w: nil at index %d", ErrInvalidSpork, i)
			}
		}
		out.SporkConfig = cfg.SporkConfig
	}

	if cfg.PillarConfig != nil {
		for i, d := range cfg.PillarConfig.Delegations {
			if d == nil {
				return nil, fmt.Errorf("%w at index %d", ErrInvalidDelegation, i)
			}
		}
		var legacyEntries []jsonLegacyEntry
		if len(cfg.PillarConfig.LegacyPillars) > 0 {
			legacyEntries = make([]jsonLegacyEntry, 0, len(cfg.PillarConfig.LegacyPillars))
			for i, lp := range cfg.PillarConfig.LegacyPillars {
				if lp == nil {
					return nil, fmt.Errorf("%w at index %d", ErrInvalidLegacyPillar, i)
				}
				legacyEntries = append(legacyEntries, jsonLegacyEntry{
					KeyIdHash:   lp.KeyIdHash,
					PillarCount: lp.PillarCount,
				})
			}
		}
		pc := &jsonPillarCfg{
			Pillars:       make([]jsonPillar, 0, len(cfg.PillarConfig.Pillars)),
			Delegations:   cfg.PillarConfig.Delegations,
			LegacyEntries: legacyEntries,
		}
		for i, p := range cfg.PillarConfig.Pillars {
			if p == nil {
				return nil, fmt.Errorf("%w: nil at index %d", ErrInvalidPillar, i)
			}
			amtStr, err := formatGenesisAmount(p.Amount)
			if err != nil {
				return nil, fmt.Errorf("pillar %q amount: %w", p.Name, err)
			}
			pc.Pillars = append(pc.Pillars, jsonPillar{
				Name:                         p.Name,
				BlockProducingAddress:        p.BlockProducingAddress,
				RewardWithdrawAddress:        p.RewardWithdrawAddress,
				StakeAddress:                 p.StakeAddress,
				Amount:                       amtStr,
				RegistrationTime:             p.RegistrationTime,
				RevokeTime:                   p.RevokeTime,
				GiveBlockRewardPercentage:    p.GiveBlockRewardPercentage,
				GiveDelegateRewardPercentage: p.GiveDelegateRewardPercentage,
				PillarType:                   p.PillarType,
			})
		}
		out.PillarConfig = pc
	}

	if cfg.TokenConfig != nil {
		tc := &jsonTokenCfg{
			Tokens: make([]jsonToken, 0, len(cfg.TokenConfig.Tokens)),
		}
		for i, tk := range cfg.TokenConfig.Tokens {
			if tk == nil {
				return nil, fmt.Errorf("%w at index %d", ErrInvalidToken, i)
			}
			totStr, err := formatGenesisAmount(tk.TotalSupply)
			if err != nil {
				return nil, fmt.Errorf("token %s totalSupply: %w", tk.TokenStandard, err)
			}
			maxStr, err := formatGenesisAmount(tk.MaxSupply)
			if err != nil {
				return nil, fmt.Errorf("token %s maxSupply: %w", tk.TokenStandard, err)
			}
			tc.Tokens = append(tc.Tokens, jsonToken{
				Owner:         tk.Owner,
				TokenName:     tk.TokenName,
				TokenSymbol:   tk.TokenSymbol,
				TokenDomain:   tk.TokenDomain,
				TotalSupply:   totStr,
				MaxSupply:     maxStr,
				Decimals:      tk.Decimals,
				IsMintable:    tk.IsMintable,
				IsBurnable:    tk.IsBurnable,
				IsUtility:     tk.IsUtility,
				TokenStandard: tk.TokenStandard,
			})
		}
		out.TokenConfig = tc
	}

	if cfg.PlasmaConfig != nil {
		plc := &jsonPlasmaCfg{
			Fusions:   make([]jsonFusion, 0, len(cfg.PlasmaConfig.Fusions)),
			Variables: cfg.PlasmaConfig.Variables,
		}
		for i, f := range cfg.PlasmaConfig.Fusions {
			if f == nil {
				return nil, fmt.Errorf("%w: nil at index %d", ErrInvalidFusion, i)
			}
			amtStr, err := formatGenesisAmount(f.Amount)
			if err != nil {
				return nil, fmt.Errorf("fusion %s amount: %w", f.Id, err)
			}
			plc.Fusions = append(plc.Fusions, jsonFusion{
				Owner:              f.Owner,
				Id:                 f.Id,
				Amount:             amtStr,
				WithdrawHeight:     f.ExpirationHeight,
				BeneficiaryAddress: f.Beneficiary,
			})
		}
		out.PlasmaConfig = plc
	}

	if cfg.SwapConfig != nil {
		sc := &jsonSwapCfg{
			Entries: make([]jsonSwapEntry, 0, len(cfg.SwapConfig.Entries)),
		}
		for i, e := range cfg.SwapConfig.Entries {
			if e == nil {
				return nil, fmt.Errorf("%w: nil at index %d", ErrInvalidSwapEntry, i)
			}
			znnStr, err := formatGenesisAmount(e.Znn)
			if err != nil {
				return nil, fmt.Errorf("swap %s znn: %w", e.KeyIdHash, err)
			}
			qsrStr, err := formatGenesisAmount(e.Qsr)
			if err != nil {
				return nil, fmt.Errorf("swap %s qsr: %w", e.KeyIdHash, err)
			}
			sc.Entries = append(sc.Entries, jsonSwapEntry{
				KeyIdHash: e.KeyIdHash,
				Znn:       znnStr,
				Qsr:       qsrStr,
			})
		}
		out.SwapConfig = sc
	}

	out.GenesisBlocks.Blocks = make([]jsonBlock, 0, len(cfg.GenesisBlocks))
	for i, b := range cfg.GenesisBlocks {
		if b == nil {
			return nil, fmt.Errorf("%w at index %d", ErrNilGenesisBlock, i)
		}
		bm := make(map[string]json.Number, len(b.BalanceList))
		for zts, amt := range b.BalanceList {
			amtStr, err := formatGenesisAmount(amt)
			if err != nil {
				return nil, fmt.Errorf("genesis block %s balance %s: %w", b.Address, zts, err)
			}
			bm[zts.String()] = amtStr
		}
		out.GenesisBlocks.Blocks = append(out.GenesisBlocks.Blocks, jsonBlock{
			Address:     b.Address,
			BalanceList: bm,
		})
	}

	raw, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}
