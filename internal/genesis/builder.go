package genesis

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// GenesisSporkAddressMetaKey is the VersionedStore metadata key binding the
// genesis spork authority address on first initialization (spec/03 §4.2, spec/04 §3.3).
const GenesisSporkAddressMetaKey = "genesis-spork-address"

// Builder and metadata binding sentinel errors.
var (
	ErrNilVersionedStore    = errors.New("genesis: nil versioned store")
	ErrSporkAddressMismatch = errors.New("genesis: spork address mismatch")
)

// Storage logical key prefixes matching spec/03 §4.2 verbatim.
const (
	storeFrontierKeyByte     byte = 0x00 // [0x00] -> HashHeightProto
	storeHeightByHashPrefix  byte = 0x01 // [0x01] || hash[32] -> be_u64(height)
	storeEntryByHeightPrefix byte = 0x02 // [0x02] || be_u64(height) -> EntryProto

	acctBalancePrefix byte = 0x03 // [0x03] || zts[10] -> 32B padded balance
	acctStoragePrefix byte = 0x04 // [0x04] || contractKey -> ABI variable bytes

	momAccountPrefix             byte = 0x03 // [0x03] || addr[20] || acctKey
	momBlockConfHeightPrefix     byte = 0x05 // [0x05] || blockHash[32] -> be_u64(momHeight)
	momZnnBalancePrefix          byte = 0x08 // [0x08] || addr[20] -> 32B padded ZNN balance
	momAccountHeaderByHashPrefix byte = 0x09 // [0x09] || blockHash[32] -> AccountHeaderProto

	// Embedded contract internal storage sub-prefixes (spec/06, spec/07).
	pillarInfoPrefix          byte = 0x01 // [0x01] || SHA3_256(name)[32]
	pillarProducingNamePrefix byte = 0x02 // [0x02] || producingAddr[20]
	pillarLegacyPrefix        byte = 0x03 // [0x03] || keyIdHash[32]
	pillarDelegationPrefix    byte = 0x04 // [0x04] || backerAddr[20]

	tokenInfoPrefix byte = 0x01 // [0x01] || zts[10]

	plasmaFusionPrefix      byte = 0x01 // [0x01] || owner[20] || id[32]
	plasmaFusedAmountPrefix byte = 0x02 // [0x02] || beneficiary[20]
	plasmaVariablesPrefix   byte = 0x03 // [0x03] -> plasmaVariables(uint64,uint64,uint64,uint8,uint8)

	sporkInfoPrefix byte = 0x01 // [0x01] || id[32]
)

const genesisABISchemaJSON = `[
	{"type":"variable","name":"pillarInfo","inputs":[
		{"name":"name","type":"string"},
		{"name":"blockProducingAddress","type":"address"},
		{"name":"rewardWithdrawAddress","type":"address"},
		{"name":"stakeAddress","type":"address"},
		{"name":"amount","type":"uint256"},
		{"name":"registrationTime","type":"int64"},
		{"name":"revokeTime","type":"int64"},
		{"name":"giveBlockRewardPercentage","type":"uint8"},
		{"name":"giveDelegateRewardPercentage","type":"uint8"},
		{"name":"pillarType","type":"uint8"}
	]},
	{"type":"variable","name":"producingPillarName","inputs":[
		{"name":"name","type":"string"}
	]},
	{"type":"variable","name":"LegacyPillarEntry","inputs":[
		{"name":"pillarCount","type":"uint8"}
	]},
	{"type":"variable","name":"delegationInfo","inputs":[
		{"name":"name","type":"string"}
	]},
	{"type":"variable","name":"tokenInfo","inputs":[
		{"name":"owner","type":"address"},
		{"name":"tokenName","type":"string"},
		{"name":"tokenSymbol","type":"string"},
		{"name":"tokenDomain","type":"string"},
		{"name":"totalSupply","type":"uint256"},
		{"name":"maxSupply","type":"uint256"},
		{"name":"decimals","type":"uint8"},
		{"name":"isMintable","type":"bool"},
		{"name":"isBurnable","type":"bool"},
		{"name":"isUtility","type":"bool"}
	]},
	{"type":"variable","name":"fusionInfo","inputs":[
		{"name":"amount","type":"uint256"},
		{"name":"expirationHeight","type":"uint64"},
		{"name":"beneficiary","type":"address"}
	]},
	{"type":"variable","name":"fusedAmount","inputs":[
		{"name":"amount","type":"uint256"}
	]},
	{"type":"variable","name":"swapEntry","inputs":[
		{"name":"znn","type":"uint256"},
		{"name":"qsr","type":"uint256"}
	]},
	{"type":"variable","name":"sporkInfo","inputs":[
		{"name":"id","type":"hash"},
		{"name":"name","type":"string"},
		{"name":"description","type":"string"},
		{"name":"activated","type":"bool"},
		{"name":"enforcementHeight","type":"uint64"}
	]}
]`

var (
	genesisABIOnce sync.Once
	genesisABIInst abi.ABI
	genesisABIErr  error
)

func getGenesisABI() (abi.ABI, error) {
	genesisABIOnce.Do(func() {
		genesisABIInst, genesisABIErr = abi.ParseJSON([]byte(genesisABISchemaJSON))
	})
	return genesisABIInst, genesisABIErr
}

// GenesisResult holds the deterministic height-1 genesis Momentum, all genesis
// AccountBlocks in canonical sorted Content order, per-account stored patches,
// the full height-1 MomentumStore patch (ready for VersionedStore.Add), and the
// height-1 genesis Momentum hash.
type GenesisResult struct {
	Detailed       *nom.DetailedMomentum
	MomentumPatch  *storage.Patch
	AccountPatches map[types.Address]*storage.Patch
	GenesisHash    types.Hash
}

type builtAccount struct {
	block      *nom.AccountBlock
	patch      *storage.Patch
	hasZnnBal  bool
	znnBalance common.Uint256
}

func putHeightKey(dst *storage.Patch, prefix byte, height uint64, val []byte) {
	var k [9]byte
	k[0] = prefix
	binary.BigEndian.PutUint64(k[1:9], height)
	dst.Put(k[:], val)
}

func putHashKey(dst *storage.Patch, prefix byte, h types.Hash, val []byte) {
	var k [1 + types.HashSize]byte
	k[0] = prefix
	copy(k[1:], h[:])
	dst.Put(k[:], val)
}

func putBeUint64Val(v uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], v)
	return b[:]
}

func applyGenesisBalances(patch *storage.Patch, blkCfg *GenesisBlockConfig) (hasZnn bool, znnBal common.Uint256) {
	if blkCfg == nil || len(blkCfg.BalanceList) == 0 {
		return false, common.ZeroUint256()
	}
	for zts, amt := range blkCfg.BalanceList {
		var k [1 + types.ZTSSize]byte
		k[0] = acctBalancePrefix
		copy(k[1:], zts[:])
		v32 := amt.ToBytes32()
		patch.Put(k[:], v32[:])
		if zts == types.ZnnTokenStandard {
			hasZnn = true
			znnBal = amt
		}
	}
	return hasZnn, znnBal
}

func finalizeGenesisAccountBlock(
	chainID uint64,
	addr types.Address,
	preFrontierPatch *storage.Patch,
	hasZnn bool,
	znnBal common.Uint256,
) (*builtAccount, error) {
	block := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      chainID,
		BlockType:            nom.BlockTypeGenesisReceive,
		PreviousHash:         types.ZeroHash,
		Height:               1,
		MomentumAcknowledged: types.ZeroHashHeight,
		Address:              addr,
		ChangesHash:          preFrontierPatch.PatchHash(),
	}
	block.Hash = block.ComputeHash()

	blockProto, err := block.SerializeProto()
	if err != nil {
		return nil, fmt.Errorf("genesis: serialize account block %s: %w", addr, err)
	}

	// Append the account's 3 SetFrontier keys into its stored patch AFTER computing ChangesHash.
	fullPatch := preFrontierPatch.Clone()
	fullPatch.Put([]byte{storeFrontierKeyByte}, nom.SerializeHashHeightProto(block.Identifier()))
	putHashKey(fullPatch, storeHeightByHashPrefix, block.Hash, putBeUint64Val(1))
	putHeightKey(fullPatch, storeEntryByHeightPrefix, 1, blockProto)

	return &builtAccount{
		block:      block,
		patch:      fullPatch,
		hasZnnBal:  hasZnn,
		znnBalance: znnBal,
	}, nil
}

// BuildGenesis validates cfg via CheckGenesis and deterministically builds the
// height-1 genesis Momentum, DetailedMomentum, AccountPatches, and MomentumPatch
// conforming to spec/03 §4.1–§4.2, spec/04 §3.3, spec/06, and spec/07.
func BuildGenesis(cfg *GenesisConfig) (*GenesisResult, error) {
	if err := CheckGenesis(cfg); err != nil {
		return nil, err
	}
	gABI, err := getGenesisABI()
	if err != nil {
		return nil, fmt.Errorf("genesis: parse internal ABI: %w", err)
	}

	blocksByAddr := make(map[types.Address]*GenesisBlockConfig, len(cfg.GenesisBlocks))
	for _, b := range cfg.GenesisBlocks {
		blocksByAddr[b.Address] = b
	}

	handled := make(map[types.Address]bool, len(cfg.GenesisBlocks)+5)
	built := make([]*builtAccount, 0, len(cfg.GenesisBlocks)+5)

	// 1. PillarContract genesis block.
	{
		p := storage.NewPatch()
		hasZnn, znnBal := applyGenesisBalances(p, blocksByAddr[types.PillarContract])
		if cfg.PillarConfig != nil {
			for _, pil := range cfg.PillarConfig.Pillars {
				packed, err := gABI.PackVariable("pillarInfo",
					pil.Name,
					pil.BlockProducingAddress,
					pil.RewardWithdrawAddress,
					pil.StakeAddress,
					pil.Amount,
					pil.RegistrationTime,
					pil.RevokeTime,
					pil.GiveBlockRewardPercentage,
					pil.GiveDelegateRewardPercentage,
					pil.PillarType,
				)
				if err != nil {
					return nil, fmt.Errorf("genesis: pack pillarInfo %q: %w", pil.Name, err)
				}
				nameHash := crypto.SHA3256([]byte(pil.Name))
				var kInfo [2 + types.HashSize]byte
				kInfo[0] = acctStoragePrefix
				kInfo[1] = pillarInfoPrefix
				copy(kInfo[2:], nameHash[:])
				p.Put(kInfo[:], packed)

				packedName, err := gABI.PackVariable("producingPillarName", pil.Name)
				if err != nil {
					return nil, fmt.Errorf("genesis: pack producingPillarName %q: %w", pil.Name, err)
				}
				var kProd [2 + types.AddressSize]byte
				kProd[0] = acctStoragePrefix
				kProd[1] = pillarProducingNamePrefix
				copy(kProd[2:], pil.BlockProducingAddress[:])
				p.Put(kProd[:], packedName)
			}

			for _, lp := range cfg.PillarConfig.LegacyPillars {
				packed, err := gABI.PackVariable("LegacyPillarEntry", lp.PillarCount)
				if err != nil {
					return nil, fmt.Errorf("genesis: pack LegacyPillarEntry %s: %w", lp.KeyIdHash, err)
				}
				var k [2 + types.HashSize]byte
				k[0] = acctStoragePrefix
				k[1] = pillarLegacyPrefix
				copy(k[2:], lp.KeyIdHash[:])
				p.Put(k[:], packed)
			}

			for _, d := range cfg.PillarConfig.Delegations {
				packed, err := gABI.PackVariable("delegationInfo", d.Name)
				if err != nil {
					return nil, fmt.Errorf("genesis: pack delegationInfo %s: %w", d.Backer, err)
				}
				var k [2 + types.AddressSize]byte
				k[0] = acctStoragePrefix
				k[1] = pillarDelegationPrefix
				copy(k[2:], d.Backer[:])
				p.Put(k[:], packed)
			}
		}
		acc, err := finalizeGenesisAccountBlock(cfg.ChainIdentifier, types.PillarContract, p, hasZnn, znnBal)
		if err != nil {
			return nil, err
		}
		built = append(built, acc)
		handled[types.PillarContract] = true
	}

	// 2. TokenContract genesis block.
	{
		p := storage.NewPatch()
		hasZnn, znnBal := applyGenesisBalances(p, blocksByAddr[types.TokenContract])
		if cfg.TokenConfig != nil {
			for _, tok := range cfg.TokenConfig.Tokens {
				packed, err := gABI.PackVariable("tokenInfo",
					tok.Owner,
					tok.TokenName,
					tok.TokenSymbol,
					tok.TokenDomain,
					tok.TotalSupply,
					tok.MaxSupply,
					tok.Decimals,
					tok.IsMintable,
					tok.IsBurnable,
					tok.IsUtility,
				)
				if err != nil {
					return nil, fmt.Errorf("genesis: pack tokenInfo %s: %w", tok.TokenStandard, err)
				}
				var k [2 + types.ZTSSize]byte
				k[0] = acctStoragePrefix
				k[1] = tokenInfoPrefix
				copy(k[2:], tok.TokenStandard[:])
				p.Put(k[:], packed)
			}
		}
		acc, err := finalizeGenesisAccountBlock(cfg.ChainIdentifier, types.TokenContract, p, hasZnn, znnBal)
		if err != nil {
			return nil, err
		}
		built = append(built, acc)
		handled[types.TokenContract] = true
	}

	// 3. PlasmaContract genesis block.
	{
		p := storage.NewPatch()
		hasZnn, znnBal := applyGenesisBalances(p, blocksByAddr[types.PlasmaContract])
		if cfg.PlasmaConfig != nil {
			fusedByBeneficiary := make(map[types.Address]common.Uint256)
			for _, f := range cfg.PlasmaConfig.Fusions {
				packed, err := gABI.PackVariable("fusionInfo", f.Amount, f.ExpirationHeight, f.Beneficiary)
				if err != nil {
					return nil, fmt.Errorf("genesis: pack fusionInfo %s: %w", f.Id, err)
				}
				var k [2 + types.AddressSize + types.HashSize]byte
				k[0] = acctStoragePrefix
				k[1] = plasmaFusionPrefix
				copy(k[2:2+types.AddressSize], f.Owner[:])
				copy(k[2+types.AddressSize:], f.Id[:])
				p.Put(k[:], packed)

				sum, overflow := fusedByBeneficiary[f.Beneficiary].Add(f.Amount)
				if overflow {
					return nil, fmt.Errorf("%w: beneficiary %s", ErrSupplyOverflow, f.Beneficiary)
				}
				fusedByBeneficiary[f.Beneficiary] = sum
			}

			for beneficiary, total := range fusedByBeneficiary {
				packed, err := gABI.PackVariable("fusedAmount", total)
				if err != nil {
					return nil, fmt.Errorf("genesis: pack fusedAmount %s: %w", beneficiary, err)
				}
				var k [2 + types.AddressSize]byte
				k[0] = acctStoragePrefix
				k[1] = plasmaFusedAmountPrefix
				copy(k[2:], beneficiary[:])
				p.Put(k[:], packed)
			}

			if cfg.PlasmaConfig.Variables != nil {
				if cfg.ChainIdentifier == common.AlphanetParams().ChainIdentifier() {
					return nil, fmt.Errorf("%w: PlasmaConfig.Variables is forbidden on Alphanet (chainIdentifier=%d)",
						ErrInvalidPlasmaVariables, cfg.ChainIdentifier)
				}
				vars := cfg.PlasmaConfig.Variables.ToPowVariables()
				if err := vars.Validate(); err != nil {
					return nil, fmt.Errorf("%w: %v", ErrInvalidPlasmaVariables, err)
				}
				k := [2]byte{acctStoragePrefix, plasmaVariablesPrefix}
				p.Put(k[:], vars.EncodeABI())
			}
		}
		acc, err := finalizeGenesisAccountBlock(cfg.ChainIdentifier, types.PlasmaContract, p, hasZnn, znnBal)
		if err != nil {
			return nil, err
		}
		built = append(built, acc)
		handled[types.PlasmaContract] = true
	}

	// 4. SwapContract genesis block (bare 32-byte keyIdHash directly under [0x04]).
	{
		p := storage.NewPatch()
		hasZnn, znnBal := applyGenesisBalances(p, blocksByAddr[types.SwapContract])
		if cfg.SwapConfig != nil {
			for _, e := range cfg.SwapConfig.Entries {
				packed, err := gABI.PackVariable("swapEntry", e.Znn, e.Qsr)
				if err != nil {
					return nil, fmt.Errorf("genesis: pack swapEntry %s: %w", e.KeyIdHash, err)
				}
				var k [1 + types.HashSize]byte
				k[0] = acctStoragePrefix
				copy(k[1:], e.KeyIdHash[:])
				p.Put(k[:], packed)
			}
		}
		acc, err := finalizeGenesisAccountBlock(cfg.ChainIdentifier, types.SwapContract, p, hasZnn, znnBal)
		if err != nil {
			return nil, err
		}
		built = append(built, acc)
		handled[types.SwapContract] = true
	}

	// 5. Optional SporkContract genesis block (ONLY when cfg.SporkConfig != nil per spec/04 §3.3).
	if cfg.SporkConfig != nil {
		p := storage.NewPatch()
		hasZnn, znnBal := applyGenesisBalances(p, blocksByAddr[types.SporkContract])
		for _, sp := range cfg.SporkConfig.Sporks {
			packed, err := gABI.PackVariable("sporkInfo",
				sp.Id,
				sp.Name,
				sp.Description,
				sp.Activated,
				sp.EnforcementHeight,
			)
			if err != nil {
				return nil, fmt.Errorf("genesis: pack sporkInfo %s: %w", sp.Id, err)
			}
			var k [2 + types.HashSize]byte
			k[0] = acctStoragePrefix
			k[1] = sporkInfoPrefix
			copy(k[2:], sp.Id[:])
			p.Put(k[:], packed)
		}
		acc, err := finalizeGenesisAccountBlock(cfg.ChainIdentifier, types.SporkContract, p, hasZnn, znnBal)
		if err != nil {
			return nil, err
		}
		built = append(built, acc)
		handled[types.SporkContract] = true
	}

	// 6. All remaining addresses declared in GenesisBlocks.
	for _, blkCfg := range cfg.GenesisBlocks {
		if handled[blkCfg.Address] {
			continue
		}
		p := storage.NewPatch()
		hasZnn, znnBal := applyGenesisBalances(p, blkCfg)
		acc, err := finalizeGenesisAccountBlock(cfg.ChainIdentifier, blkCfg.Address, p, hasZnn, znnBal)
		if err != nil {
			return nil, err
		}
		built = append(built, acc)
		handled[blkCfg.Address] = true
	}

	// Sort all genesis AccountBlocks and Momentum.Content strictly ascending by 60-byte AccountHeader.Bytes().
	slices.SortFunc(built, func(a, b *builtAccount) int {
		return a.block.Header().Cmp(b.block.Header())
	})

	accountBlocks := make([]*nom.AccountBlock, len(built))
	content := make(nom.MomentumContent, len(built))
	accountPatches := make(map[types.Address]*storage.Patch, len(built))
	momPatch := storage.NewPatch()

	height1Bytes := putBeUint64Val(1)

	for i, acc := range built {
		accountBlocks[i] = acc.block
		hdr := acc.block.Header()
		content[i] = hdr
		accountPatches[acc.block.Address] = acc.patch

		// Replay full account patch (INCLUDING account SetFrontier [0x00], [0x01], [0x02])
		// under [0x03] || addr[20] || acctKey.
		var acctPref [1 + types.AddressSize]byte
		acctPref[0] = momAccountPrefix
		copy(acctPref[1:], acc.block.Address[:])
		for _, e := range acc.patch.Entries() {
			k := make([]byte, len(acctPref)+len(e.Key))
			copy(k, acctPref[:])
			copy(k[len(acctPref):], e.Key)
			if e.Deleted {
				momPatch.Delete(k)
			} else {
				momPatch.Put(k, e.Value)
			}
		}

		// Write confirmation height [0x05] || blockHash -> be_u64(1).
		putHashKey(momPatch, momBlockConfHeightPrefix, acc.block.Hash, height1Bytes)

		// Write account header by hash [0x09] || blockHash -> AccountHeaderProto.
		putHashKey(momPatch, momAccountHeaderByHashPrefix, acc.block.Hash, nom.SerializeAccountHeaderProto(hdr))

		// Unconditionally mirror 32-byte padded ZNN balance [0x08] || addr for every
		// confirmed genesis account block (32 zero bytes when ZNN balance is 0),
		// matching canonical Momentum.ChangesHash (go-zenon ledger_store.go).
		var kZnn [1 + types.AddressSize]byte
		kZnn[0] = momZnnBalancePrefix
		copy(kZnn[1:], acc.block.Address[:])
		v32 := acc.znnBalance.ToBytes32()
		momPatch.Put(kZnn[:], v32[:])
	}

	var extraData []byte
	if len(cfg.ExtraData) > 0 {
		extraData = []byte(cfg.ExtraData)
	}

	momentum := &nom.Momentum{
		Version:         1,
		ChainIdentifier: cfg.ChainIdentifier,
		PreviousHash:    types.ZeroHash,
		Height:          1,
		TimestampUnix:   uint64(cfg.GenesisTimestampSec),
		Data:            extraData,
		Content:         content,
		ChangesHash:     momPatch.PatchHash(),
	}
	momentum.Hash = momentum.ComputeHash()

	momProto, err := momentum.SerializeProto()
	if err != nil {
		return nil, fmt.Errorf("genesis: serialize height-1 momentum: %w", err)
	}

	// Append Momentum's own 3 SetFrontier keys AFTER computing Momentum.ChangesHash so
	// MomentumPatch can be passed directly into VersionedStore.Add(1, momentum.Hash, res.MomentumPatch).
	momPatch.Put([]byte{storeFrontierKeyByte}, nom.SerializeHashHeightProto(momentum.Identifier()))
	putHashKey(momPatch, storeHeightByHashPrefix, momentum.Hash, height1Bytes)
	putHeightKey(momPatch, storeEntryByHeightPrefix, 1, momProto)

	return &GenesisResult{
		Detailed: &nom.DetailedMomentum{
			Momentum:      momentum,
			AccountBlocks: accountBlocks,
		},
		MomentumPatch:  momPatch,
		AccountPatches: accountPatches,
		GenesisHash:    momentum.Hash,
	}, nil
}

// BindGenesisSporkAddress persists sporkAddr under VersionedStore metadata key
// "genesis-spork-address" on first initialization, succeeding idempotently when
// already bound to the same address and returning ErrSporkAddressMismatch if bound
// to a different address (spec/04 §3.3).
func BindGenesisSporkAddress(store *storage.VersionedStore, sporkAddr types.Address) error {
	if store == nil {
		return ErrNilVersionedStore
	}
	key := []byte(GenesisSporkAddressMetaKey)
	existing, err := store.GetMetadata(key)
	if err == nil {
		if len(existing) != types.AddressSize || !bytes.Equal(existing, sporkAddr[:]) {
			return fmt.Errorf("%w: stored=%x want=%x", ErrSporkAddressMismatch, existing, sporkAddr[:])
		}
		return nil
	}
	if !errors.Is(err, storage.ErrNotFound) {
		return err
	}
	return store.PutMetadata(key, sporkAddr[:])
}
