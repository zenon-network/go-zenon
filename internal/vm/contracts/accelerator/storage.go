// Package accelerator implements the AcceleratorContract embedded contract
// (z1qxemdeddedxaccelerat0rxxxxxxxxxxp4tk22) per spec/07 §1.
package accelerator

import (
	"errors"
	"fmt"
	"math/bits"
	"regexp"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// AcceleratorContract storage key prefixes inside [0x04] (spec/07 §1.1).
const (
	PrefixProject byte = 0x0c // [0x0c] || projectId[32] (33B)
	PrefixPhase   byte = 0x0d // [0x0d] || phaseId[32] (33B)
)

// Project and phase lifecycle status values (spec/07 §1.1).
const (
	StatusVoting    uint8 = 0
	StatusActive    uint8 = 1
	StatusPaid      uint8 = 2
	StatusClosed    uint8 = 3
	StatusCompleted uint8 = 4
)

// Pillar vote enum values (spec/07 §1.1). Values >= 3 -> vmerr.ErrForbiddenParam.
const (
	VoteYes     uint8 = 0
	VoteNo      uint8 = 1
	VoteAbstain uint8 = 2
	VoteMax     uint8 = 3
)

const (
	maxProjectNameLen        = 30
	maxProjectDescriptionLen = 240
)

// Canonical 4-byte FIPS-202 SHA3-256 method selectors for AcceleratorContract (spec/07 §1.1).
var (
	SelectorDonate            = abi_common.SelectorDonate       // 0xcb7f8b2a
	SelectorUpdate            = abi_common.SelectorUpdate       // 0x20093ea6
	SelectorCreateProject     = [4]byte{0x77, 0xc0, 0x44, 0xb6} // CreateProject(string,string,string,uint256,uint256)
	SelectorAddPhase          = [4]byte{0xc7, 0xe1, 0x3d, 0xdc} // AddPhase(hash,string,string,string,uint256,uint256)
	SelectorUpdatePhase       = [4]byte{0xc1, 0xd7, 0xd3, 0x23} // UpdatePhase(hash,string,string,string,uint256,uint256)
	SelectorVoteByName        = [4]byte{0x5c, 0x6c, 0x10, 0x64} // VoteByName(hash,string,uint8)
	SelectorVoteByProdAddress = [4]byte{0x90, 0xed, 0x00, 0x1c} // VoteByProdAddress(hash,uint8)
)

// Exact Accelerator URL validation regex from spec/07 §1.2.
var projectURLRegex = regexp.MustCompile(`^([Hh][Tt][Tt][Pp][Ss]?://)?[a-zA-Z0-9]{2,60}\.[a-zA-Z]{1,6}([-a-zA-Z0-9()@:%_+.~#?&/=]{0,100})$`)

const acceleratorABISchemaJSON = `[
	{"type":"function","name":"Donate","inputs":[]},
	{"type":"function","name":"Update","inputs":[]},
	{"type":"function","name":"CreateProject","inputs":[
		{"name":"name","type":"string"},
		{"name":"description","type":"string"},
		{"name":"url","type":"string"},
		{"name":"znnFundsNeeded","type":"uint256"},
		{"name":"qsrFundsNeeded","type":"uint256"}
	]},
	{"type":"function","name":"AddPhase","inputs":[
		{"name":"id","type":"hash"},
		{"name":"name","type":"string"},
		{"name":"description","type":"string"},
		{"name":"url","type":"string"},
		{"name":"znnFundsNeeded","type":"uint256"},
		{"name":"qsrFundsNeeded","type":"uint256"}
	]},
	{"type":"function","name":"UpdatePhase","inputs":[
		{"name":"id","type":"hash"},
		{"name":"name","type":"string"},
		{"name":"description","type":"string"},
		{"name":"url","type":"string"},
		{"name":"znnFundsNeeded","type":"uint256"},
		{"name":"qsrFundsNeeded","type":"uint256"}
	]},
	{"type":"function","name":"VoteByName","inputs":[
		{"name":"id","type":"hash"},
		{"name":"pillarName","type":"string"},
		{"name":"vote","type":"uint8"}
	]},
	{"type":"function","name":"VoteByProdAddress","inputs":[
		{"name":"id","type":"hash"},
		{"name":"vote","type":"uint8"}
	]},
	{"type":"variable","name":"project","inputs":[
		{"name":"id","type":"hash"},
		{"name":"owner","type":"address"},
		{"name":"name","type":"string"},
		{"name":"description","type":"string"},
		{"name":"url","type":"string"},
		{"name":"znnFundsNeeded","type":"uint256"},
		{"name":"qsrFundsNeeded","type":"uint256"},
		{"name":"creationTimestamp","type":"int64"},
		{"name":"lastUpdateTimestamp","type":"int64"},
		{"name":"status","type":"uint8"},
		{"name":"phaseIds","type":"hash[]"}
	]},
	{"type":"variable","name":"phase","inputs":[
		{"name":"id","type":"hash"},
		{"name":"projectId","type":"hash"},
		{"name":"name","type":"string"},
		{"name":"description","type":"string"},
		{"name":"url","type":"string"},
		{"name":"znnFundsNeeded","type":"uint256"},
		{"name":"qsrFundsNeeded","type":"uint256"},
		{"name":"creationTimestamp","type":"int64"},
		{"name":"acceptedTimestamp","type":"int64"},
		{"name":"status","type":"uint8"}
	]}
]`

var acceleratorABIOnce = sync.OnceValue(func() abi.ABI {
	parsed, err := abi.ParseJSON([]byte(acceleratorABISchemaJSON))
	if err != nil {
		panic(fmt.Sprintf("accelerator: invalid static ABI schema: %v", err))
	}
	return parsed
})

// ABI returns the immutable parsed ABI for AcceleratorContract.
func ABI() abi.ABI {
	return acceleratorABIOnce()
}

// -----------------------------------------------------------------------------
// Storage Keys, Records & CRUD Helpers (spec/07 §1.1)
// -----------------------------------------------------------------------------

// ProjectKey builds [0x0c] || projectId[32] (33 bytes).
func ProjectKey(id types.Hash) [1 + types.HashSize]byte {
	var k [1 + types.HashSize]byte
	k[0] = PrefixProject
	copy(k[1:], id[:])
	return k
}

// PhaseKey builds [0x0d] || phaseId[32] (33 bytes).
func PhaseKey(id types.Hash) [1 + types.HashSize]byte {
	var k [1 + types.HashSize]byte
	k[0] = PrefixPhase
	copy(k[1:], id[:])
	return k
}

// Project represents [0x0c] || projectId -> project(...).
type Project struct {
	Id                  types.Hash
	Owner               types.Address
	Name                string
	Description         string
	Url                 string
	ZnnFundsNeeded      common.Uint256
	QsrFundsNeeded      common.Uint256
	CreationTimestamp   int64
	LastUpdateTimestamp int64
	Status              uint8
	PhaseIds            []types.Hash
}

// Phase represents [0x0d] || phaseId -> phase(...).
type Phase struct {
	Id                types.Hash
	ProjectId         types.Hash
	Name              string
	Description       string
	Url               string
	ZnnFundsNeeded    common.Uint256
	QsrFundsNeeded    common.Uint256
	CreationTimestamp int64
	AcceptedTimestamp int64
	Status            uint8
}

// CreateProjectParam holds decoded arguments for Accelerator.CreateProject.
type CreateProjectParam struct {
	Name           string
	Description    string
	Url            string
	ZnnFundsNeeded common.Uint256
	QsrFundsNeeded common.Uint256
}

// PhaseParam holds decoded arguments for Accelerator.AddPhase and UpdatePhase.
type PhaseParam struct {
	Id             types.Hash
	Name           string
	Description    string
	Url            string
	ZnnFundsNeeded common.Uint256
	QsrFundsNeeded common.Uint256
}

// VoteByNameParam holds decoded arguments for Accelerator.VoteByName.
type VoteByNameParam struct {
	Id         types.Hash
	PillarName string
	Vote       uint8
}

// VoteByProdAddressParam holds decoded arguments for Accelerator.VoteByProdAddress.
type VoteByProdAddressParam struct {
	Id   types.Hash
	Vote uint8
}

func getRaw(ctx abi_common.VmContext, key []byte) ([]byte, bool, error) {
	raw, err := ctx.GetStorage(key)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if len(raw) == 0 {
		return nil, false, nil
	}
	return raw, true, nil
}

// GetProject loads [0x0c] || id, returning vmerr.ErrDataNonExistent if absent.
func GetProject(ctx abi_common.VmContext, id types.Hash) (*Project, error) {
	k := ProjectKey(id)
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, vmerr.ErrDataNonExistent
	}
	p := &Project{}
	if err := ABI().UnpackVariable(p, "project", raw); err != nil {
		return nil, err
	}
	return p, nil
}

// SaveProject encodes and writes [0x0c] || p.Id.
func SaveProject(ctx abi_common.VmContext, p *Project) error {
	phaseIds := p.PhaseIds
	if phaseIds == nil {
		phaseIds = []types.Hash{}
	}
	packed, err := ABI().PackVariable(
		"project",
		p.Id,
		p.Owner,
		p.Name,
		p.Description,
		p.Url,
		p.ZnnFundsNeeded,
		p.QsrFundsNeeded,
		p.CreationTimestamp,
		p.LastUpdateTimestamp,
		p.Status,
		phaseIds,
	)
	if err != nil {
		return err
	}
	k := ProjectKey(p.Id)
	return ctx.SetStorage(k[:], packed)
}

// ListProjects returns all [0x0c] || projectId records in ascending KV key order.
func ListProjects(ctx abi_common.VmContext) ([]*Project, error) {
	it, err := ctx.NewStorageIter([]byte{PrefixProject})
	if err != nil {
		return nil, err
	}
	var out []*Project
	for ok := it.First(); ok; ok = it.Next() {
		if len(it.Key()) != 1+types.HashSize {
			continue
		}
		p := &Project{}
		if decErr := ABI().UnpackVariable(p, "project", it.Value()); decErr != nil {
			_ = it.Close()
			return nil, decErr
		}
		out = append(out, p)
	}
	iterErr := it.Error()
	closeErr := it.Close()
	if iterErr != nil {
		return nil, iterErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return out, nil
}

// GetPhase loads [0x0d] || id, returning vmerr.ErrDataNonExistent if absent.
func GetPhase(ctx abi_common.VmContext, id types.Hash) (*Phase, error) {
	k := PhaseKey(id)
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, vmerr.ErrDataNonExistent
	}
	ph := &Phase{}
	if err := ABI().UnpackVariable(ph, "phase", raw); err != nil {
		return nil, err
	}
	return ph, nil
}

// SavePhase encodes and writes [0x0d] || ph.Id.
func SavePhase(ctx abi_common.VmContext, ph *Phase) error {
	packed, err := ABI().PackVariable(
		"phase",
		ph.Id,
		ph.ProjectId,
		ph.Name,
		ph.Description,
		ph.Url,
		ph.ZnnFundsNeeded,
		ph.QsrFundsNeeded,
		ph.CreationTimestamp,
		ph.AcceptedTimestamp,
		ph.Status,
	)
	if err != nil {
		return err
	}
	k := PhaseKey(ph.Id)
	return ctx.SetStorage(k[:], packed)
}

// DeletePhase deletes [0x0d] || id.
func DeletePhase(ctx abi_common.VmContext, id types.Hash) error {
	k := PhaseKey(id)
	return ctx.DeleteStorage(k[:])
}

// -----------------------------------------------------------------------------
// Static Metadata, Running Gate, Quorum & Pillar Lookup Helpers (spec/07 §1.2)
// -----------------------------------------------------------------------------

// IsAcceleratorRunning reports whether genesisTs + AcceleratorDurationSec >= frontierTs
// (spec/07 §1.2).
func IsAcceleratorRunning(ctx abi_common.VmContext, params *common.ProtocolParams) (bool, error) {
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return false, vmerr.ErrInvalidArguments
	}
	ticker, err := abi_common.EpochTickerFromContext(ctx)
	if err != nil {
		return false, err
	}
	dur := abi_common.ResolveParams(params).Config().AcceleratorDurationSec
	if dur < 0 {
		absDur := uint64(-(dur + 1)) + 1
		if absDur > ticker.GenesisTs {
			return false, nil
		}
		return ticker.GenesisTs-absDur >= frontier.TimestampUnix, nil
	}
	end, carry := bits.Add64(ticker.GenesisTs, uint64(dur), 0)
	return carry != 0 || end >= frontier.TimestampUnix, nil
}

// CheckMetaDataStatic runs the exact ordered 4-step Accelerator metadata check
// (spec/07 §1.2):
//  1. 1 <= len(name) <= 30 -> vmerr.ErrInvalidName
//  2. 1 <= len(description) <= 240 -> vmerr.ErrInvalidDescription
//  3. len(url) > 0 && projectURLRegex match -> vmerr.ErrForbiddenParam
//  4. znnFundsNeeded <= 500_000_000_000 && qsrFundsNeeded <= 5_000_000_000_000 -> vmerr.ErrAcceleratorInvalidFunds
func CheckMetaDataStatic(
	name, description, url string,
	znnFundsNeeded, qsrFundsNeeded common.Uint256,
	params *common.ProtocolParams,
) error {
	if len(name) == 0 || len(name) > maxProjectNameLen {
		return vmerr.ErrInvalidName
	}
	if len(description) == 0 || len(description) > maxProjectDescriptionLen {
		return vmerr.ErrInvalidDescription
	}
	if len(url) == 0 || !projectURLRegex.MatchString(url) {
		return vmerr.ErrForbiddenParam
	}
	cfg := abi_common.ResolveParams(params).Config()
	if znnFundsNeeded.Cmp(cfg.AcceleratorProjectMaxZnnFunds) > 0 ||
		qsrFundsNeeded.Cmp(cfg.AcceleratorProjectMaxQsrFunds) > 0 {
		return vmerr.ErrAcceleratorInvalidFunds
	}
	return nil
}

var errNilMomentumStore = errors.New("accelerator: nil momentum store")

// activePillarSet holds the deterministic count and O(1) name-membership index
// derived from pillar.ListActivePillarsFromStore. names is used strictly for
// membership checks and is never iterated.
type activePillarSet struct {
	count uint64
	names map[string]struct{}
}

func newActivePillarSet(active []*pillar.PillarInfo) activePillarSet {
	names := make(map[string]struct{}, len(active))
	for _, info := range active {
		names[info.Name] = struct{}{}
	}
	return activePillarSet{
		count: uint64(len(active)),
		names: names,
	}
}

// listActivePillars returns all active pillars (RevokeTime == 0) from
// PillarContract's [0x01] || SHA3_256(name) storage in canonical ascending KV
// key order, matching go-zenon definition.GetPillarsList.
func listActivePillars(ctx abi_common.VmContext) ([]*pillar.PillarInfo, error) {
	ms := ctx.GetMomentumStore()
	if ms == nil {
		return nil, vmerr.InternalError(errNilMomentumStore)
	}
	active, err := pillar.ListActivePillarsFromStore(ms.GetAccountStore(types.PillarContract))
	if err != nil {
		return nil, vmerr.InternalError(err)
	}
	return active, nil
}

// findActivePillarByName loads [0x01] || SHA3_256(name) from PillarContract storage
// and verifies it exists, is active, and has StakeAddress == sender.
func findActivePillarByName(ctx abi_common.VmContext, name string, sender types.Address) (*pillar.PillarInfo, error) {
	ms := ctx.GetMomentumStore()
	if ms == nil {
		return nil, vmerr.InternalError(errNilMomentumStore)
	}
	info, err := pillar.GetPillarInfoFromStore(ms.GetAccountStore(types.PillarContract), name)
	if err != nil {
		if errors.Is(err, vmerr.ErrDataNonExistent) {
			return nil, vmerr.ErrForbiddenParam
		}
		return nil, vmerr.InternalError(err)
	}
	if !info.IsActive() || info.StakeAddress != sender {
		return nil, vmerr.ErrForbiddenParam
	}
	return info, nil
}

// findActivePillarByProdAddr returns the first active pillar in canonical
// ascending [0x01] || SHA3_256(name) KV key order whose current
// BlockProducingAddress matches sender (matching go-zenon GetPillarsList scan).
func findActivePillarByProdAddr(ctx abi_common.VmContext, sender types.Address) (*pillar.PillarInfo, error) {
	active, err := listActivePillars(ctx)
	if err != nil {
		return nil, err
	}
	for _, info := range active {
		if info.BlockProducingAddress == sender {
			return info, nil
		}
	}
	return nil, vmerr.ErrForbiddenParam
}

// checkAcceleratorVotes evaluates quorum for votable id (spec/07 §1.2):
//   - Pre-DP: counts all stored votes under [0x85] || id.
//   - Post-DP: counts ONLY votes whose Name is in activePillars.
//   - Passes iff Yes > No && Total * 100 > N * quorumPct (33).
func checkAcceleratorVotes(
	ctx abi_common.VmContext,
	id types.Hash,
	activePillars activePillarSet,
	isDP bool,
	quorumPct uint64,
) (bool, error) {
	pref := abi_common.PillarVotePrefix(id)
	it, err := ctx.NewStorageIter(pref[:])
	if err != nil {
		return false, err
	}
	var yes, no, total uint64
	for ok := it.First(); ok; ok = it.Next() {
		if len(it.Key()) != 1+types.HashSize+20 {
			continue
		}
		var pv abi_common.PillarVote
		if decErr := abi_common.CommonABI().UnpackVariable(&pv, "pillarVote", it.Value()); decErr != nil {
			_ = it.Close()
			return false, decErr
		}
		if isDP {
			if _, ok := activePillars.names[pv.Name]; !ok {
				continue
			}
		}
		switch pv.Vote {
		case VoteYes:
			yes++
			total++
		case VoteNo:
			no++
			total++
		case VoteAbstain:
			total++
		}
	}
	iterErr := it.Error()
	closeErr := it.Close()
	if iterErr != nil {
		return false, iterErr
	}
	if closeErr != nil {
		return false, closeErr
	}

	n := activePillars.count
	return yes > no && total*100 > n*quorumPct, nil
}

// remainingProjectFunds computes (ZnnRemaining, QsrRemaining) by subtracting all
// StatusPaid phases of proj from proj's total requested funds.
func remainingProjectFunds(ctx abi_common.VmContext, proj *Project) (remZnn, remQsr common.Uint256, err error) {
	paidZnn := common.ZeroUint256()
	paidQsr := common.ZeroUint256()
	for _, pid := range proj.PhaseIds {
		ph, err := GetPhase(ctx, pid)
		if err != nil {
			return common.ZeroUint256(), common.ZeroUint256(), err
		}
		if ph.Status != StatusPaid {
			continue
		}
		var ov1, ov2 bool
		paidZnn, ov1 = paidZnn.Add(ph.ZnnFundsNeeded)
		paidQsr, ov2 = paidQsr.Add(ph.QsrFundsNeeded)
		if ov1 || ov2 {
			return common.ZeroUint256(), common.ZeroUint256(), vmerr.ErrAcceleratorInvalidFunds
		}
	}
	remZnn, u1 := proj.ZnnFundsNeeded.Sub(paidZnn)
	remQsr, u2 := proj.QsrFundsNeeded.Sub(paidQsr)
	if u1 || u2 {
		return common.ZeroUint256(), common.ZeroUint256(), vmerr.ErrAcceleratorInvalidFunds
	}
	return remZnn, remQsr, nil
}

// checkPhaseFunds verifies ph fits within proj's remaining unpaid funds and
// returns the remaining (remZnn, remQsr) BEFORE paying ph.
func checkPhaseFunds(ctx abi_common.VmContext, proj *Project, ph *Phase) (remZnn, remQsr common.Uint256, err error) {
	remZnn, remQsr, err = remainingProjectFunds(ctx, proj)
	if err != nil {
		return common.ZeroUint256(), common.ZeroUint256(), err
	}
	if ph.ZnnFundsNeeded.Cmp(remZnn) > 0 || ph.QsrFundsNeeded.Cmp(remQsr) > 0 {
		return common.ZeroUint256(), common.ZeroUint256(), vmerr.ErrAcceleratorInvalidFunds
	}
	return remZnn, remQsr, nil
}

func deletePillarVotes(ctx abi_common.VmContext, id types.Hash) error {
	pref := abi_common.PillarVotePrefix(id)
	it, err := ctx.NewStorageIter(pref[:])
	if err != nil {
		return err
	}
	var keys [][]byte
	for ok := it.First(); ok; ok = it.Next() {
		k := it.Key()
		if len(k) != 1+types.HashSize+20 {
			continue
		}
		cp := make([]byte, len(k))
		copy(cp, k)
		keys = append(keys, cp)
	}
	iterErr := it.Error()
	closeErr := it.Close()
	if iterErr != nil {
		return iterErr
	}
	if closeErr != nil {
		return closeErr
	}
	for _, k := range keys {
		if err := ctx.DeleteStorage(k); err != nil {
			return err
		}
	}
	return nil
}

// checkPostDPProjectExpiry enforces the post-DynamicPlasmaSpork voting cutoff on
// expired projects (spec/07 §1.2): if id is a Project with
// CreationTimestamp + 1_209_600 < frontierTs -> vmerr.ErrDataNonExistent.
func checkPostDPProjectExpiry(ctx abi_common.VmContext, id types.Hash, params *common.ProtocolParams) error {
	if !ctx.IsSporkActive(abi_common.DynamicPlasmaSporkID(ctx, params)) {
		return nil
	}
	frontier := ctx.FrontierMomentum()
	if frontier == nil {
		return vmerr.ErrInvalidArguments
	}
	proj, err := GetProject(ctx, id)
	if err != nil {
		if errors.Is(err, vmerr.ErrDataNonExistent) {
			return nil // id is a Phase, not a Project
		}
		return err
	}
	period := abi_common.ResolveParams(params).Config().AcceleratorProjectVotingPeriodSec
	if proj.CreationTimestamp+period < int64(frontier.TimestampUnix) {
		return vmerr.ErrDataNonExistent
	}
	return nil
}
