//go:build bendrules

package bend_test

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/points"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/sentinel"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/stake"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

const (
	rewardsTraceRelPath      = "test/bend/rewards/trace.bend"
	rewardsDefaultRandomSeed = int64(20260407)
	maxRewardsBatchLines     = 220

	rwZnnUnit uint64 = 144_000_000_000 // 1,440 ZNN in 10^-8 units (spec/06 §1.1)
	rwQsrUnit uint64 = 500_000_000_000 // 5,000 QSR in 10^-8 units (spec/06 §1.1)
	rwBaseT0  uint64 = 1_700_000_000
)

// -----------------------------------------------------------------------------
// Deterministic Address / Name / Hash Bijections
// -----------------------------------------------------------------------------

func rwAddr(id uint64) types.Address {
	var a types.Address
	a[0] = types.UserAddrByte
	a[1] = 0x44
	binary.BigEndian.PutUint64(a[12:20], id)
	return a
}

func rwPillarName(id uint64) string {
	return fmt.Sprintf("rp%010d", id)
}

func rwHash(n uint64) types.Hash {
	var h types.Hash
	h[0] = 0x55
	binary.BigEndian.PutUint64(h[24:32], n)
	return h
}

func rwCustomParams(fn func(*common.ProtocolParamsConfig)) (*common.ProtocolParams, error) {
	base := common.AlphanetParams().WithGenesis(int64(rwBaseT0), types.DefaultSporkAddress)
	return base.With(fn)
}

func rwSetEpochDuration(cfg *common.ProtocolParamsConfig, dur uint64) {
	if dur == 0 {
		dur = 1
	}
	cfg.BlockTimeSec = 1
	cfg.NodeCount = 1
	cfg.RandCount = 0
	cfg.ElectionTickSec = 1
	cfg.EpochDurationSec = dur
	cfg.TicksPerEpoch = dur
	cfg.MomentumsPerEpoch = dur
}

// -----------------------------------------------------------------------------
// Minimal Production-Backed VmContext Over Real *chain.AccountStore
// -----------------------------------------------------------------------------

type rwVmCtx struct {
	addr     types.Address
	overlay  *storage.FlatOverlay
	as       *chain.AccountStore
	ms       *chain.MomentumStore
	frontier *nom.Momentum
	params   *common.ProtocolParams
	sporks   map[types.Hash]bool
	provider engine.EpochStatsProvider
}

func newRWVmCtx(addr types.Address, height, tsUnix uint64, params *common.ProtocolParams) *rwVmCtx {
	ov := storage.NewFlatOverlay(nil, nil, nil)
	return &rwVmCtx{
		addr:     addr,
		overlay:  ov,
		as:       chain.NewAccountStoreOverlay(addr, ov),
		frontier: &nom.Momentum{ChainIdentifier: 1, Height: height, TimestampUnix: tsUnix},
		params:   params,
		sporks:   make(map[types.Hash]bool),
	}
}

func (c *rwVmCtx) cloneWithBase() *rwVmCtx {
	childOv := storage.NewFlatOverlay(nil, nil, nil)
	for _, e := range c.overlay.Changes().Entries() {
		if !e.Deleted {
			childOv.Put(e.Key, e.Value)
		}
	}
	spCopy := make(map[types.Hash]bool, len(c.sporks))
	for k, v := range c.sporks {
		spCopy[k] = v
	}
	var frCopy *nom.Momentum
	if c.frontier != nil {
		f := *c.frontier
		frCopy = &f
	}
	return &rwVmCtx{
		addr:     c.addr,
		overlay:  childOv,
		as:       chain.NewAccountStoreOverlay(c.addr, childOv),
		ms:       c.ms,
		frontier: frCopy,
		params:   c.params,
		sporks:   spCopy,
		provider: c.provider,
	}
}

func (c *rwVmCtx) GetAccountStore() *chain.AccountStore          { return c.as }
func (c *rwVmCtx) GetMomentumStore() *chain.MomentumStore        { return c.ms }
func (c *rwVmCtx) FrontierMomentum() *nom.Momentum               { return c.frontier }
func (c *rwVmCtx) GetBlock() *nom.AccountBlock                   { return nil }
func (c *rwVmCtx) Params() *common.ProtocolParams                { return c.params }
func (c *rwVmCtx) EpochStatsProvider() engine.EpochStatsProvider { return c.provider }
func (c *rwVmCtx) IsSporkActive(id types.Hash) bool              { return c.sporks[id] }
func (c *rwVmCtx) SporkMask() uint8                              { return 0 }

func (c *rwVmCtx) GetStorage(key []byte) ([]byte, error) {
	v, ok, err := c.as.GetStorage(key)
	if err != nil || !ok {
		return nil, err
	}
	return v, nil
}
func (c *rwVmCtx) SetStorage(key, val []byte) error { return c.as.SetStorage(key, val) }
func (c *rwVmCtx) DeleteStorage(key []byte) error   { return c.as.DeleteStorage(key) }
func (c *rwVmCtx) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	return c.as.NewStorageIter(prefix)
}
func (c *rwVmCtx) Balance(zts types.ZenonTokenStandard) (common.Uint256, error) {
	return c.as.GetBalance(zts)
}
func (c *rwVmCtx) AddBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.AddBalance(zts, delta)
}
func (c *rwVmCtx) SubBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.SubBalance(zts, delta)
}
func (c *rwVmCtx) EmitContractSend(to types.Address, zts types.ZenonTokenStandard, amount common.Uint256, data []byte) *nom.AccountBlock {
	return abi_common.NewContractSendBlock(c.addr, to, zts, amount, data)
}

type rwStaticStatsProvider struct {
	ticker      election.Ticker
	stats       map[uint64]*engine.EpochStats
	delegations map[uint64]map[string]*engine.PillarDelegationDetail
}

func (p *rwStaticStatsProvider) EpochTicker() election.Ticker { return p.ticker }
func (p *rwStaticStatsProvider) GetPillarWeights(*chain.MomentumStore) (map[string]common.Uint256, error) {
	return nil, nil
}
func (p *rwStaticStatsProvider) EpochStats(_ *chain.MomentumStore, epoch uint64) (*engine.EpochStats, error) {
	if st, ok := p.stats[epoch]; ok {
		return st, nil
	}
	return p.stats[0], nil
}
func (p *rwStaticStatsProvider) GetPillarDelegationsByEpoch(_ *chain.MomentumStore, epoch uint64) (map[string]*engine.PillarDelegationDetail, error) {
	if d, ok := p.delegations[epoch]; ok {
		return d, nil
	}
	return p.delegations[0], nil
}

// -----------------------------------------------------------------------------
// Bend Trace Batch Runner (test/bend/rewards/trace.bend)
// -----------------------------------------------------------------------------

func (r *bendRunner) runRewardsTraceBatch(lines []string) ([]string, error) {
	if len(lines) == 0 {
		return nil, nil
	}
	tmpDir, err := os.MkdirTemp("", "go-zenon-bend-rewards-*")
	if err != nil {
		return nil, fmt.Errorf("create temp dir for rewards trace: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	if err := os.Chmod(tmpDir, 0o755); err != nil {
		return nil, fmt.Errorf("chmod temp dir for rewards trace: %w", err)
	}

	tracePath := filepath.Join(tmpDir, "commands.txt")
	body := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(tracePath, []byte(body), 0o644); err != nil {
		return nil, fmt.Errorf("write rewards trace file: %w", err)
	}

	var cmd *exec.Cmd
	if r.mode == "native" {
		cmd = exec.Command(r.bendBin, rewardsTraceRelPath, "file", tracePath)
		cmd.Dir = r.repoRoot
		cmd.Env = append(os.Environ(), "BEND_NO_TELEMETRY=1")
	} else {
		cmd = exec.Command(
			"docker", "run", "--rm",
			"--network", "none",
			"-v", r.repoRoot+":/work:ro",
			"-v", tmpDir+":/trace:ro",
			r.image,
			rewardsTraceRelPath, "file", "/trace/commands.txt",
		)
	}

	raw, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("bend rewards trace failed (%s): %v\n%s", r.mode, err, string(raw))
	}

	rawLines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	for _, ln := range rawLines {
		trimmed := strings.TrimSpace(ln)
		if trimmed == "" {
			continue
		}
		out = append(out, trimmed)
	}
	if len(out) != len(lines) {
		return nil, fmt.Errorf("bend rewards trace produced %d lines for %d commands:\n%s",
			len(out), len(lines), string(raw))
	}
	return out, nil
}

// -----------------------------------------------------------------------------
// CSV Parsers & Formatters (matching test/bend/rewards/trace.bend verbatim)
// -----------------------------------------------------------------------------

type rwDelegAcct struct {
	addr  uint64
	znn   uint64
	hasP  bool
	pName uint64
}

type rwBackerRow struct {
	backer uint64
	ws     []uint64
}

func parseRWNatCSV(s string) ([]uint64, error) {
	if s == "" || s == "-" {
		return nil, nil
	}
	parts := strings.Split(s, ",")
	out := make([]uint64, len(parts))
	for i, p := range parts {
		v, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("nat csv %q: %w", s, err)
		}
		out[i] = v
	}
	return out, nil
}

func formatRWNatCSV(xs []uint64) string {
	if len(xs) == 0 {
		return "-"
	}
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = strconv.FormatUint(x, 10)
	}
	return strings.Join(parts, ",")
}

func parseRWDelegAcctsCSV(s string) ([]rwDelegAcct, error) {
	if s == "" || s == "-" {
		return nil, nil
	}
	items := strings.Split(s, ",")
	out := make([]rwDelegAcct, 0, len(items))
	for _, it := range items {
		parts := strings.Split(it, ":")
		if len(parts) != 3 {
			return nil, fmt.Errorf("deleg acct %q: want a:z:p", it)
		}
		a, err1 := strconv.ParseUint(parts[0], 10, 64)
		z, err2 := strconv.ParseUint(parts[1], 10, 64)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("deleg acct %q: bad numbers", it)
		}
		rec := rwDelegAcct{addr: a, znn: z}
		if parts[2] != "none" && parts[2] != "-" && parts[2] != "" {
			p, err := strconv.ParseUint(parts[2], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("deleg acct %q: bad pillar", it)
			}
			rec.hasP = true
			rec.pName = p
		}
		out = append(out, rec)
	}
	return out, nil
}

func parseRWBackerRowsCSV(s string) ([]rwBackerRow, error) {
	if s == "" || s == "-" {
		return nil, nil
	}
	items := strings.Split(s, ",")
	out := make([]rwBackerRow, 0, len(items))
	for _, it := range items {
		parts := strings.Split(it, ":")
		if len(parts) != 2 {
			return nil, fmt.Errorf("backer row %q: want bk:w+w", it)
		}
		bk, err := strconv.ParseUint(parts[0], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("backer row %q: bad backer", it)
		}
		var ws []uint64
		if parts[1] != "" && parts[1] != "-" {
			wParts := strings.Split(parts[1], "+")
			ws = make([]uint64, len(wParts))
			for i, wp := range wParts {
				v, err := strconv.ParseUint(wp, 10, 64)
				if err != nil {
					return nil, fmt.Errorf("backer row %q: bad weight", it)
				}
				ws[i] = v
			}
		}
		out = append(out, rwBackerRow{backer: bk, ws: ws})
	}
	return out, nil
}

func parseRWContractID(s string) (types.Address, error) {
	switch s {
	case "pillar", "0":
		return types.PillarContract, nil
	case "sentinel", "1":
		return types.SentinelContract, nil
	case "stake", "2":
		return types.StakeContract, nil
	default:
		return types.ZeroAddress, fmt.Errorf("unknown contract id %q", s)
	}
}

// -----------------------------------------------------------------------------
// Stateful Go Node Model Harness for All 28 `rewards` Commands
// -----------------------------------------------------------------------------

type rwDelegHarness struct {
	eng        storage.KVEngine
	vs         *storage.VersionedStore
	mp         *chain.MomentumPool
	height     uint64
	prevHash   types.Hash
	knownAccts map[uint64]bool
	knownPils  map[uint64]bool
	snapRows   []rwBackerRow
}

func (d *rwDelegHarness) close() {
	if d.mp != nil {
		_ = d.mp.Close()
		d.mp = nil
	}
	if d.vs != nil {
		_ = d.vs.Close()
		d.vs = nil
	}
	if d.eng != nil {
		_ = d.eng.Close()
		d.eng = nil
	}
}

type rewardsNodeState struct {
	params *common.ProtocolParams

	// Subsystem 2: live DelegationIndex + MomentumPool + historical snapshot rows
	deleg *rwDelegHarness

	// Subsystem 3: live PillarContract state for EpochRewardTermsSpork testing
	termsCtx *rwVmCtx

	// Subsystem 8: 3 isolated per-contract AccountStores (Pillar, Sentinel, Stake)
	ledgers map[types.Address]*rwVmCtx
}

func newRewardsNodeState() (*rewardsNodeState, error) {
	params := common.AlphanetParams().WithGenesis(int64(rwBaseT0), types.DefaultSporkAddress)
	st := &rewardsNodeState{params: params}
	if err := st.resetAll(); err != nil {
		return nil, err
	}
	return st, nil
}

func (st *rewardsNodeState) close() {
	if st.deleg != nil {
		st.deleg.close()
		st.deleg = nil
	}
}

func (st *rewardsNodeState) resetAll() error {
	if st.deleg != nil {
		st.deleg.close()
		st.deleg = nil
	}
	if err := st.resetTerms(0, 0); err != nil {
		return err
	}
	st.ledgers = map[types.Address]*rwVmCtx{
		types.PillarContract:   newRWVmCtx(types.PillarContract, 300, rwBaseT0+90_000, st.params),
		types.SentinelContract: newRWVmCtx(types.SentinelContract, 300, rwBaseT0+90_000, st.params),
		types.StakeContract:    newRWVmCtx(types.StakeContract, 300, rwBaseT0+90_000, st.params),
	}
	return nil
}

func (st *rewardsNodeState) resetTerms(gb, gd uint64) error {
	ctx := newRWVmCtx(types.PillarContract, 300, rwBaseT0, st.params)
	info := &pillar.PillarInfo{
		Name:                         "P1",
		BlockProducingAddress:        rwAddr(8001),
		RewardWithdrawAddress:        rwAddr(8002),
		StakeAddress:                 rwAddr(8003),
		Amount:                       common.FromUint64(1_500_000_000_000),
		RegistrationTime:             int64(rwBaseT0),
		RevokeTime:                   0,
		GiveBlockRewardPercentage:    uint8(gb),
		GiveDelegateRewardPercentage: uint8(gd),
		PillarType:                   pillar.PillarTypeNormal,
	}
	if err := pillar.SavePillarInfo(ctx, info); err != nil {
		return err
	}
	if err := pillar.SaveProducingPillarName(ctx, info.BlockProducingAddress, "P1"); err != nil {
		return err
	}
	st.termsCtx = ctx
	return nil
}

func (st *rewardsNodeState) initDeleg(accts []rwDelegAcct, snap []rwBackerRow) (uint64, uint64, error) {
	if st.deleg != nil {
		st.deleg.close()
	}
	eng := storage.NewMemEngine()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		_ = eng.Close()
		return 0, 0, err
	}
	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{NomStore: vs})
	if err != nil {
		_ = vs.Close()
		_ = eng.Close()
		return 0, 0, err
	}
	dh := &rwDelegHarness{
		eng:        eng,
		vs:         vs,
		mp:         mp,
		knownAccts: make(map[uint64]bool),
		knownPils:  make(map[uint64]bool),
		snapRows:   snap,
	}
	st.deleg = dh

	patch := storage.NewPatch()
	for _, a := range accts {
		dh.knownAccts[a.addr] = true
		addr := rwAddr(a.addr)
		b32 := common.FromUint64(a.znn).ToBytes32()
		// Write ZNN balance in both MomentumStore [0x08] mirror and AccountStore [0x03].
		mk := chain.NomZnnBalanceKey(addr)
		patch.Put(mk[:], b32[:])
		var ak [1 + types.AddressSize + 1 + types.ZTSSize]byte
		ak[0] = chain.PrefixMomentumAccountStore
		copy(ak[1:1+types.AddressSize], addr[:])
		ak[1+types.AddressSize] = chain.PrefixAccountBalance
		copy(ak[2+types.AddressSize:], types.ZnnTokenStandard[:])
		patch.Put(ak[:], b32[:])

		if a.hasP {
			if !dh.knownPils[a.pName] {
				dh.knownPils[a.pName] = true
				if err := putActivePillarInPatch(patch, a.pName); err != nil {
					return 0, 0, err
				}
			}
			dEnc, err := chain.EncodeDelegationInfo(rwPillarName(a.pName))
			if err != nil {
				return 0, 0, err
			}
			dk := chain.NomDelegationInfoKey(addr)
			patch.Put(dk[:], dEnc)
		}
	}

	if err := dh.commitPatch(patch); err != nil {
		return 0, 0, err
	}
	sup, del, _, err := dh.queryTotals(0, 0)
	return sup, del, err
}

func putActivePillarInPatch(p *storage.Patch, pID uint64) error {
	name := rwPillarName(pID)
	rec := chain.PillarInfoRecord{
		Name:                  name,
		BlockProducingAddress: rwAddr(50_000 + pID),
		RewardWithdrawAddress: rwAddr(60_000 + pID),
		StakeAddress:          rwAddr(70_000 + pID),
		Amount:                common.FromUint64(1_500_000_000_000),
		RegistrationTime:      int64(rwBaseT0),
		RevokeTime:            0,
		PillarType:            pillar.PillarTypeNormal,
	}
	enc, err := rec.EncodeABI()
	if err != nil {
		return err
	}
	pk := chain.NomPillarInfoKey(name)
	p.Put(pk[:], enc)
	return nil
}

func (d *rwDelegHarness) commitPatch(patch *storage.Patch) error {
	h := d.height + 1
	m := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		Height:          h,
		PreviousHash:    d.prevHash,
		TimestampUnix:   rwBaseT0 + h*10,
		PublicKey:       eiTestPubKey[:],
	}
	m.Hash = m.ComputeHash()
	if err := d.mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m},
		Changes:  patch,
	}); err != nil {
		return err
	}
	d.height = h
	d.prevHash = m.Hash
	return nil
}

func (d *rwDelegHarness) queryTotals(acctID, pillarID uint64) (sup, del, pw uint64, err error) {
	if d == nil || d.height == 0 {
		return 0, 0, 0, nil
	}
	ms, release := d.mp.GetFrontierMomentumStore()
	defer release()

	for aID := range d.knownAccts {
		bal, err := ms.GetZnnBalance(rwAddr(aID))
		if err != nil {
			return 0, 0, 0, err
		}
		v, _ := bal.Uint64()
		sup += v
	}

	idxDels, err := d.mp.DelegationIndex().ComputePillarDelegations(ms)
	if err != nil {
		return 0, 0, 0, err
	}
	fullDels, err := chain.ComputePillarDelegationsFullScan(ms)
	if err != nil {
		return 0, 0, 0, err
	}
	if len(idxDels) != len(fullDels) {
		return 0, 0, 0, fmt.Errorf("DelegationIndex len %d != full scan len %d", len(idxDels), len(fullDels))
	}
	wantName := rwPillarName(pillarID)
	for i, pd := range idxDels {
		if pd != fullDels[i] {
			return 0, 0, 0, fmt.Errorf("DelegationIndex[%d]=%+v != fullScan=%+v", i, pd, fullDels[i])
		}
		w, _ := pd.Weight.Uint64()
		del += w
		if pd.Name == wantName {
			pw = w
		}
	}
	return sup, del, pw, nil
}

func (d *rwDelegHarness) acctBal(acctID uint64) (uint64, error) {
	if d == nil || d.height == 0 || !d.knownAccts[acctID] {
		return 0, nil
	}
	ms, release := d.mp.GetFrontierMomentumStore()
	defer release()
	bal, err := ms.GetZnnBalance(rwAddr(acctID))
	if err != nil {
		return 0, err
	}
	v, _ := bal.Uint64()
	return v, nil
}

// execContractOp runs a real PillarContract Delegate or Undelegate method against
// a FlatOverlay mounted on top of the current MomentumPool frontier view and
// commits the resulting [0x03]||PillarContract patch into MomentumPool.
func (d *rwDelegHarness) execPillarContractDeleg(params *common.ProtocolParams, acctID uint64, delegateTo *uint64) error {
	if d == nil || d.height == 0 || !d.knownAccts[acctID] {
		return nil
	}
	patch := storage.NewPatch()
	if delegateTo != nil && !d.knownPils[*delegateTo] {
		d.knownPils[*delegateTo] = true
		if err := putActivePillarInPatch(patch, *delegateTo); err != nil {
			return err
		}
		if err := d.commitPatch(patch); err != nil {
			return err
		}
		patch = storage.NewPatch()
	}

	view := d.vs.AcquireView()
	pref := chain.AccountStorePrefix(types.PillarContract)
	ov := storage.NewFlatOverlay(view, nil, pref[:])
	as := chain.NewAccountStoreOverlay(types.PillarContract, ov)
	ctx := &rwVmCtx{
		addr:     types.PillarContract,
		overlay:  ov,
		as:       as,
		frontier: &nom.Momentum{ChainIdentifier: 1, Height: d.height, TimestampUnix: rwBaseT0 + d.height*10},
		params:   params,
		sporks:   make(map[types.Hash]bool),
	}

	contract := pillar.NewContract(params)
	var execErr error
	if delegateTo != nil {
		m, _ := contract.GetMethod(pillar.SelectorDelegate)
		data, err := pillar.ABI().PackMethod("Delegate", rwPillarName(*delegateTo))
		if err != nil {
			view.Release()
			return err
		}
		_, execErr = m.ReceiveBlock(ctx, &nom.AccountBlock{Address: rwAddr(acctID), Data: data})
	} else {
		m, _ := contract.GetMethod(pillar.SelectorUndelegate)
		sel := pillar.SelectorUndelegate
		_, execErr = m.ReceiveBlock(ctx, &nom.AccountBlock{Address: rwAddr(acctID), Data: sel[:]})
		if errors.Is(execErr, vmerr.ErrDataNonExistent) {
			view.Release()
			return nil
		}
	}
	if execErr != nil {
		view.Release()
		return execErr
	}
	acctChanges := ov.Changes()
	view.Release()

	for _, e := range acctChanges.Entries() {
		fullKey := storage.AppendPrefixedKey(nil, pref[:], e.Key)
		if e.Deleted {
			patch.Delete(fullKey)
		} else {
			patch.Put(fullKey, e.Value)
		}
	}
	return d.commitPatch(patch)
}

// computeSnapBackerAvg builds a real past-epoch MomentumPool + LegacyDposV1
// with numTicks ticks in epoch 1 (using exact tick weights from snapRows) and
// queries production LegacyDposV1.GetPillarDelegationsByEpoch to verify
// snapshot isolation and exact TruncDiv averaging!
func computeSnapBackerAvg(snapRows []rwBackerRow, bkID, numTicks uint64) (uint64, error) {
	if numTicks == 0 {
		return 0, nil
	}
	var targetWS []uint64
	found := false
	for _, r := range snapRows {
		if r.backer == bkID {
			targetWS = r.ws
			found = true
			break
		}
	}
	if !found {
		return 0, nil
	}

	nomEng := storage.NewMemEngine()
	defer nomEng.Close()
	vs, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		return 0, err
	}
	defer vs.Close()
	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{NomStore: vs})
	if err != nil {
		return 0, err
	}
	defer mp.Close()

	consEng := storage.NewMemEngine()
	defer consEng.Close()
	es, err := election.NewElectionStore(consEng, 64)
	if err != nil {
		return 0, err
	}

	const (
		t0      uint64 = 1000
		tickDur uint64 = 10
	)
	tk := election.Ticker{
		GenesisTs:     t0,
		TickDuration:  tickDur,
		BlockTime:     1,
		NodeCount:     1,
		RandCount:     0,
		EpochDuration: tickDur * numTicks,
	}
	// Use epoch = 1 when numTicks >= 2 so every tick in [startTick, startTick+numTicks)
	// has its own distinct GenProofTime(tick) = t0 + (tick - 1)*tickDur!
	var targetEpoch, startTick uint64
	if numTicks >= 2 {
		targetEpoch = 1
		startTick = numTicks
	} else {
		targetEpoch = 0
		startTick = 0
	}

	const pName = "SnapPillar"
	backerAddr := rwAddr(bkID)

	commit := func(h uint64, prev types.Hash, ts uint64, patch *storage.Patch) (*nom.Momentum, error) {
		m := &nom.Momentum{
			Version:         1,
			ChainIdentifier: 1,
			Height:          h,
			PreviousHash:    prev,
			TimestampUnix:   ts,
			PublicKey:       eiTestPubKey[:],
		}
		m.Hash = m.ComputeHash()
		if err := mp.AddMomentumTransaction(&chain.MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: m},
			Changes:  patch,
		}); err != nil {
			return nil, err
		}
		return m, nil
	}

	var prevHash types.Hash
	var h uint64
	// Seed pillar + delegation + per-tick backer weights before each tick's GenProofTime.
	for j := uint64(0); j < numTicks; j++ {
		var w uint64
		if int(j) < len(targetWS) {
			w = targetWS[j]
		}
		p := storage.NewPatch()
		if j == 0 {
			rec := chain.PillarInfoRecord{
				Name:                  pName,
				BlockProducingAddress: eiTestProdAddr,
				StakeAddress:          rwAddr(90_001),
				Amount:                common.FromUint64(1_500_000_000_000),
				RegistrationTime:      1,
				RevokeTime:            0,
				PillarType:            pillar.PillarTypeNormal,
			}
			enc, err := rec.EncodeABI()
			if err != nil {
				return 0, err
			}
			pk := chain.NomPillarInfoKey(pName)
			p.Put(pk[:], enc)
			dEnc, err := chain.EncodeDelegationInfo(pName)
			if err != nil {
				return 0, err
			}
			dk := chain.NomDelegationInfoKey(backerAddr)
			p.Put(dk[:], dEnc)
		}
		zk := chain.NomZnnBalanceKey(backerAddr)
		b32 := common.FromUint64(w).ToBytes32()
		p.Put(zk[:], b32[:])

		tick := startTick + j
		ts := tk.GenProofTime(tick) - 1
		if j == 0 && targetEpoch == 0 {
			ts = t0
		}
		h++
		m, err := commit(h, prevHash, ts, p)
		if err != nil {
			return 0, err
		}
		prevHash = m.Hash
	}
	// Commit a final momentum at EpochEnd so all numTicks ticks are present & finished.
	h++
	if _, err := commit(h, prevHash, tk.TickStart(startTick+numTicks), nil); err != nil {
		return 0, err
	}

	ps, err := points.NewPointStore(consEng, es, tk, mp.DelegationIndex(), mp, 64)
	if err != nil {
		return 0, err
	}
	dpos, err := engine.NewLegacyDposV1(es, ps, tk, mp.DelegationIndex(), mp.DelegationIndex(), mp)
	if err != nil {
		return 0, err
	}
	ms, release := mp.GetFrontierMomentumStore()
	defer release()

	epochDels, err := dpos.GetPillarDelegationsByEpoch(ms, targetEpoch)
	if err != nil {
		return 0, err
	}
	det := epochDels[pName]
	if det == nil {
		return 0, nil
	}
	avg, _ := det.Backers[backerAddr].Uint64()
	return avg, nil
}

// -----------------------------------------------------------------------------
// Single-Command Production Evaluator (All 28 `rewards/trace.bend` Commands)
// -----------------------------------------------------------------------------

func (st *rewardsNodeState) evalCommand(line string) (nodeLine string, checkErr string, unreadableErr string) {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return "", "", "empty command"
	}
	cmd := fields[0]
	args := fields[1:]

	switch cmd {
	case "reset_all":
		if err := st.resetAll(); err != nil {
			return "", "", fmt.Sprintf("reset_all: %v", err)
		}
		return "reset_all ok", "", ""

	// -------------------------------------------------------------------------
	// Subsystem 1: Emissions & Pool Shares (4 commands)
	// -------------------------------------------------------------------------

	case "emit_znn":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("emit_znn bad args: %v", args)
		}
		ep, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("emit_znn parse: %v", err)
		}
		znn := abi_common.ZnnRewardForEpoch(ep)
		units, rem, err := znn.DivMod(common.FromUint64(rwZnnUnit))
		if err != nil || !rem.IsZero() {
			return "", "", fmt.Sprintf("emit_znn(%d)=%s not multiple of %d", ep, znn, rwZnnUnit)
		}
		u64, _ := units.Uint64()
		return fmt.Sprintf("emit_znn %d", u64), "", ""

	case "emit_qsr":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("emit_qsr bad args: %v", args)
		}
		ep, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("emit_qsr parse: %v", err)
		}
		qsr := abi_common.QsrRewardForEpoch(ep)
		units, rem, err := qsr.DivMod(common.FromUint64(rwQsrUnit))
		if err != nil || !rem.IsZero() {
			return "", "", fmt.Sprintf("emit_qsr(%d)=%s not multiple of %d", ep, qsr, rwQsrUnit)
		}
		u64, _ := units.Uint64()
		return fmt.Sprintf("emit_qsr %d", u64), "", ""

	case "znn_pools":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("znn_pools bad args: %v", args)
		}
		z, err1 := strconv.ParseUint(args[0], 10, 64)
		m, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("znn_pools parse: %v", args)
		}
		p1, err := rwCustomParams(func(c *common.ProtocolParamsConfig) {
			rwSetEpochDuration(c, 1)
			c.NetworkZnnRewardConfig[0] = common.FromUint64(z)
		})
		if err != nil {
			return "", "", fmt.Sprintf("znn_pools params1: %v", err)
		}
		delegPool, prodPool := p1.PillarRewardPerMomentum(0)
		sentZ, _ := p1.SentinelRewardForEpoch(0)
		liqZ, _ := p1.LiquidityRewardForEpoch(0)
		var pmU, dmU uint64
		if m > 0 {
			pM, err := rwCustomParams(func(c *common.ProtocolParamsConfig) {
				rwSetEpochDuration(c, m)
				c.NetworkZnnRewardConfig[0] = common.FromUint64(z)
			})
			if err != nil {
				return "", "", fmt.Sprintf("znn_pools paramsM: %v", err)
			}
			dm, pm := pM.PillarRewardPerMomentum(0)
			pmU, _ = pm.Uint64()
			dmU, _ = dm.Uint64()
		}
		prodU, _ := prodPool.Uint64()
		delegU, _ := delegPool.Uint64()
		sentU, _ := sentZ.Uint64()
		liqU, _ := liqZ.Uint64()
		return fmt.Sprintf("znn_pools prod=%d deleg=%d sent=%d liq=%d pm=%d dm=%d",
			prodU, delegU, sentU, liqU, pmU, dmU), "", ""

	case "qsr_pools":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("qsr_pools bad args: %v", args)
		}
		q, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("qsr_pools parse: %v", err)
		}
		p1, err := rwCustomParams(func(c *common.ProtocolParamsConfig) {
			c.NetworkQsrRewardConfig[0] = common.FromUint64(q)
		})
		if err != nil {
			return "", "", fmt.Sprintf("qsr_pools params: %v", err)
		}
		_, sentQ := p1.SentinelRewardForEpoch(0)
		_, liqQ := p1.LiquidityRewardForEpoch(0)
		stakeQ := p1.StakeQsrRewardForEpoch(0)
		sentU, _ := sentQ.Uint64()
		liqU, _ := liqQ.Uint64()
		stakeU, _ := stakeQ.Uint64()
		return fmt.Sprintf("qsr_pools sent=%d liq=%d stake=%d", sentU, liqU, stakeU), "", ""

	// -------------------------------------------------------------------------
	// Subsystem 2: Zero-Lock Delegation & 288-Tick Snapshot Isolation (4 cmds)
	// -------------------------------------------------------------------------

	case "deleg_init":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("deleg_init bad args: %v", args)
		}
		accts, err1 := parseRWDelegAcctsCSV(args[0])
		snap, err2 := parseRWBackerRowsCSV(args[1])
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("deleg_init parse: %v %v", err1, err2)
		}
		sup, del, err := st.initDeleg(accts, snap)
		if err != nil {
			return "", "", fmt.Sprintf("deleg_init: %v", err)
		}
		return fmt.Sprintf("deleg_init sup=%d del=%d", sup, del), "", ""

	case "deleg_set":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("deleg_set bad args: %v", args)
		}
		aID, err1 := strconv.ParseUint(args[0], 10, 64)
		pID, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("deleg_set parse: %v", args)
		}
		if st.deleg != nil {
			if err := st.deleg.execPillarContractDeleg(st.params, aID, &pID); err != nil {
				return "", "", fmt.Sprintf("deleg_set: %v", err)
			}
		}
		bal, err := st.deleg.acctBal(aID)
		if err != nil {
			return "", "", fmt.Sprintf("deleg_set bal: %v", err)
		}
		_, del, pw, err := st.deleg.queryTotals(aID, pID)
		if err != nil {
			return "", "", fmt.Sprintf("deleg_set query: %v", err)
		}
		return fmt.Sprintf("deleg_set bal=%d del=%d pw=%d", bal, del, pw), "", ""

	case "deleg_undel":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("deleg_undel bad args: %v", args)
		}
		aID, err1 := strconv.ParseUint(args[0], 10, 64)
		bkID, err2 := strconv.ParseUint(args[1], 10, 64)
		numTicks, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("deleg_undel parse: %v", args)
		}
		if st.deleg != nil {
			if err := st.deleg.execPillarContractDeleg(st.params, aID, nil); err != nil {
				return "", "", fmt.Sprintf("deleg_undel: %v", err)
			}
		}
		bal, err := st.deleg.acctBal(aID)
		if err != nil {
			return "", "", fmt.Sprintf("deleg_undel bal: %v", err)
		}
		_, del, _, err := st.deleg.queryTotals(aID, 0)
		if err != nil {
			return "", "", fmt.Sprintf("deleg_undel query: %v", err)
		}
		var snapRows []rwBackerRow
		if st.deleg != nil {
			snapRows = st.deleg.snapRows
		}
		snapAvg, err := computeSnapBackerAvg(snapRows, bkID, numTicks)
		if err != nil {
			return "", "", fmt.Sprintf("deleg_undel snapAvg: %v", err)
		}
		return fmt.Sprintf("deleg_undel bal=%d del=%d snap_avg=%d", bal, del, snapAvg), "", ""

	case "deleg_q":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("deleg_q bad args: %v", args)
		}
		aID, err1 := strconv.ParseUint(args[0], 10, 64)
		pID, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("deleg_q parse: %v", args)
		}
		bal, err := st.deleg.acctBal(aID)
		if err != nil {
			return "", "", fmt.Sprintf("deleg_q bal: %v", err)
		}
		sup, del, pw, err := st.deleg.queryTotals(aID, pID)
		if err != nil {
			return "", "", fmt.Sprintf("deleg_q query: %v", err)
		}
		return fmt.Sprintf("deleg_q bal=%d pw=%d del=%d sup=%d", bal, pw, del, sup), "", ""

	// -------------------------------------------------------------------------
	// Subsystem 3: EpochRewardTermsSpork (5 commands)
	// Directly catches Fault #3 (`pillar-epoch-terms-overwrites-unsettled`).
	// -------------------------------------------------------------------------

	case "terms_reset":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("terms_reset bad args: %v", args)
		}
		gb, err1 := strconv.ParseUint(args[0], 10, 64)
		gd, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("terms_reset parse: %v", args)
		}
		if err := st.resetTerms(gb, gd); err != nil {
			return "", "", fmt.Sprintf("terms_reset: %v", err)
		}
		return "terms_reset ok", "", ""

	case "terms_upd":
		if len(args) != 5 {
			return "", "", fmt.Sprintf("terms_upd bad args: %v", args)
		}
		sporkOn, err0 := parsePRBool(args[0])
		gb, err1 := strconv.ParseUint(args[1], 10, 64)
		gd, err2 := strconv.ParseUint(args[2], 10, 64)
		curEp, err3 := strconv.ParseUint(args[3], 10, 64)
		unsetEp, err4 := strconv.ParseUint(args[4], 10, 64)
		if err0 != nil || err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			return "", "", fmt.Sprintf("terms_upd parse: %v", args)
		}
		st.termsCtx.sporks[types.EpochRewardTermsSpork] = sporkOn
		st.termsCtx.frontier.TimestampUnix = rwBaseT0 + curEp*abi_common.SecsInDay + 100
		if err := abi_common.SaveLastEpochUpdate(st.termsCtx, int64(unsetEp)-1); err != nil {
			return "", "", fmt.Sprintf("terms_upd SaveLastEpochUpdate: %v", err)
		}
		contract := pillar.NewContract(st.params)
		updM, _ := contract.GetMethod(pillar.SelectorUpdatePillar)
		data, err := pillar.ABI().PackMethod("UpdatePillar", "P1", rwAddr(8001), rwAddr(8002), uint8(gb), uint8(gd))
		if err != nil {
			return "", "", fmt.Sprintf("terms_upd pack: %v", err)
		}
		if _, err := updM.ReceiveBlock(st.termsCtx, &nom.AccountBlock{Address: rwAddr(8003), Data: data}); err != nil {
			return "", "", fmt.Sprintf("terms_upd ReceiveBlock: %v", err)
		}
		recs, err := pillar.ListPillarEpochTerms(st.termsCtx, "P1")
		if err != nil {
			return "", "", fmt.Sprintf("terms_upd ListPillarEpochTerms: %v", err)
		}
		return fmt.Sprintf("terms_upd len=%d sorted=%s", len(recs), bendBool(rwTermsStrictlySorted(recs))), "", ""

	case "terms_res":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("terms_res bad args: %v", args)
		}
		sporkOn, err0 := parsePRBool(args[0])
		targetEp, err := strconv.ParseUint(args[1], 10, 64)
		if err0 != nil || err != nil {
			return "", "", fmt.Sprintf("terms_res parse: %v", err)
		}
		gb, gd, err := st.evalTermsResolveViaUpdate(sporkOn, targetEp, false)
		if err != nil {
			return "", "", fmt.Sprintf("terms_res: %v", err)
		}
		return fmt.Sprintf("terms_res gb=%d gd=%d", gb, gd), "", ""

	case "terms_prune":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("terms_prune bad args: %v", args)
		}
		targetEp, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("terms_prune parse: %v", err)
		}
		if _, _, err := st.evalTermsResolveViaUpdate(true, targetEp, true); err != nil {
			return "", "", fmt.Sprintf("terms_prune: %v", err)
		}
		recs, err := pillar.ListPillarEpochTerms(st.termsCtx, "P1")
		if err != nil {
			return "", "", fmt.Sprintf("terms_prune ListPillarEpochTerms: %v", err)
		}
		return fmt.Sprintf("terms_prune len=%d sorted=%s", len(recs), bendBool(rwTermsStrictlySorted(recs))), "", ""

	case "terms_valid":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("terms_valid bad args: %v", args)
		}
		gb, err1 := strconv.ParseUint(args[0], 10, 64)
		gd, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("terms_valid parse: %v", args)
		}
		ok := gb <= 255 && gd <= 255 && pillar.CheckRewardPercentages(uint8(gb), uint8(gd)) == nil
		return "terms_valid " + bendBool(ok), "", ""

	// -------------------------------------------------------------------------
	// Subsystem 4: Pillar Two-Pool Split & Zero-Backer Fallback (2 commands)
	// Directly catches Fault #2 (`pillar-zero-backer-drops-togive`).
	// -------------------------------------------------------------------------

	case "pillar_rew":
		if len(args) != 7 {
			return "", "", fmt.Sprintf("pillar_rew bad args: %v", args)
		}
		pMom, err1 := strconv.ParseUint(args[0], 10, 64)
		dMom, err2 := strconv.ParseUint(args[1], 10, 64)
		prod, err3 := strconv.ParseUint(args[2], 10, 64)
		expN, err4 := strconv.ParseUint(args[3], 10, 64)
		wP, err5 := strconv.ParseUint(args[4], 10, 64)
		bExpTot, err6 := strconv.ParseUint(args[5], 10, 64)
		wTot, err7 := strconv.ParseUint(args[6], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil || err7 != nil {
			return "", "", fmt.Sprintf("pillar_rew parse: %v", args)
		}
		br, dr, err := evalRWPillarRew(pMom, dMom, prod, expN, wP, bExpTot, wTot)
		if err != nil {
			return "", "", fmt.Sprintf("pillar_rew: %v", err)
		}
		return fmt.Sprintf("pillar_rew br=%d dr=%d", br, dr), "", ""

	case "pillar_split":
		if len(args) != 6 {
			return "", "", fmt.Sprintf("pillar_split bad args: %v", args)
		}
		br, err1 := strconv.ParseUint(args[0], 10, 64)
		dr, err2 := strconv.ParseUint(args[1], 10, 64)
		gb, err3 := strconv.ParseUint(args[2], 10, 64)
		gd, err4 := strconv.ParseUint(args[3], 10, 64)
		totalW, err5 := strconv.ParseUint(args[4], 10, 64)
		ws, err6 := parseRWNatCSV(args[5])
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil {
			return "", "", fmt.Sprintf("pillar_split parse: %v", args)
		}
		owner, tg, backers, err := evalRWPillarSplit(br, dr, gb, gd, totalW, ws)
		if err != nil {
			return "", "", fmt.Sprintf("pillar_split: %v", err)
		}
		var bsum uint64
		for _, b := range backers {
			bsum += b
		}
		return fmt.Sprintf("pillar_split owner=%d tg=%d bsum=%d backers=%s",
			owner, tg, bsum, formatRWNatCSV(backers)), "", ""

	// -------------------------------------------------------------------------
	// Subsystem 5: Sentinel Strict > 90% Uptime & Distribution (3 commands)
	// Directly catches Fault #1 (`sentinel-uptime-allows-exact-90pct`).
	// -------------------------------------------------------------------------

	case "sent_elig":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("sent_elig bad args: %v", args)
		}
		daySecs, err1 := strconv.ParseUint(args[0], 10, 64)
		startT, err2 := strconv.ParseUint(args[1], 10, 64)
		endT, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("sent_elig parse: %v", args)
		}
		ok := evalRWSentElig(daySecs, startT, endT)
		return "sent_elig " + bendBool(ok), "", ""

	case "sent_dist":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("sent_dist bad args: %v", args)
		}
		zTot, err1 := strconv.ParseUint(args[0], 10, 64)
		qTot, err2 := strconv.ParseUint(args[1], 10, 64)
		eligCnt, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("sent_dist parse: %v", args)
		}
		zEach, qEach, err := evalRWSentDist(zTot, qTot, eligCnt)
		if err != nil {
			return "", "", fmt.Sprintf("sent_dist: %v", err)
		}
		return fmt.Sprintf("sent_dist z=%d q=%d", zEach, qEach), "", ""

	case "sent_reg":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("sent_reg bad args: %v", args)
		}
		alreadyExists, err0 := parsePRBool(args[0])
		znnAmt, err1 := strconv.ParseUint(args[1], 10, 64)
		reqZnn, err2 := strconv.ParseUint(args[2], 10, 64)
		if err0 != nil || err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("sent_reg parse: %v", args)
		}
		ok, err := evalRWSentReg(alreadyExists, znnAmt, reqZnn)
		if err != nil {
			return "", "", fmt.Sprintf("sent_reg: %v", err)
		}
		return "sent_reg " + bendBool(ok), "", ""

	// -------------------------------------------------------------------------
	// Subsystem 6: Stake Weighting, Distribution & Pruning (4 commands)
	// -------------------------------------------------------------------------

	case "stake_wt":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("stake_wt bad args: %v", args)
		}
		amt, err1 := strconv.ParseUint(args[0], 10, 64)
		months, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("stake_wt parse: %v", args)
		}
		w, err := stake.ComputeWeightedAmount(common.FromUint64(amt), months)
		if err != nil {
			return "", "", fmt.Sprintf("stake_wt: %v", err)
		}
		u64, _ := w.Uint64()
		return fmt.Sprintf("stake_wt %d", u64), "", ""

	case "stake_ew":
		if len(args) != 5 {
			return "", "", fmt.Sprintf("stake_ew bad args: %v", args)
		}
		wAmt, err1 := strconv.ParseUint(args[0], 10, 64)
		startT, err2 := strconv.ParseUint(args[1], 10, 64)
		revT, err3 := strconv.ParseUint(args[2], 10, 64)
		sEp, err4 := strconv.ParseUint(args[3], 10, 64)
		eEp, err5 := strconv.ParseUint(args[4], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil {
			return "", "", fmt.Sprintf("stake_ew parse: %v", args)
		}
		ew, err := evalRWStakeEW(wAmt, startT, revT, sEp, eEp)
		if err != nil {
			return "", "", fmt.Sprintf("stake_ew: %v", err)
		}
		return fmt.Sprintf("stake_ew %d", ew), "", ""

	case "stake_dist":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("stake_dist bad args: %v", args)
		}
		qTot, err1 := strconv.ParseUint(args[0], 10, 64)
		sumW, err2 := strconv.ParseUint(args[1], 10, 64)
		ws, err3 := parseRWNatCSV(args[2])
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("stake_dist parse: %v", args)
		}
		shares, err := evalRWStakeDist(qTot, sumW, ws)
		if err != nil {
			return "", "", fmt.Sprintf("stake_dist: %v", err)
		}
		var sum uint64
		for _, sh := range shares {
			sum += sh
		}
		return fmt.Sprintf("stake_dist sum=%d shares=%s", sum, formatRWNatCSV(shares)), "", ""

	case "stake_prune":
		if len(args) != 4 {
			return "", "", fmt.Sprintf("stake_prune bad args: %v", args)
		}
		revT, err1 := strconv.ParseUint(args[0], 10, 64)
		eEp, err2 := strconv.ParseUint(args[1], 10, 64)
		isDP, err3 := parsePRBool(args[2])
		sumWZero, err4 := parsePRBool(args[3])
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			return "", "", fmt.Sprintf("stake_prune parse: %v", args)
		}
		pruned, err := evalRWStakePrune(revT, eEp, isDP, sumWZero)
		if err != nil {
			return "", "", fmt.Sprintf("stake_prune: %v", err)
		}
		return "stake_prune " + bendBool(pruned), "", ""

	// -------------------------------------------------------------------------
	// Subsystem 7: MaxRewardEpochsPerCall = 50 Cap & Update Delay Guards (2 cmds)
	// Directly catches Fault #5 (`stake-update-ignores-50-cap`).
	// -------------------------------------------------------------------------

	case "upd_chk":
		if len(args) != 6 {
			return "", "", fmt.Sprintf("upd_chk bad args: %v", args)
		}
		lastH, err1 := strconv.ParseUint(args[0], 10, 64)
		frontierH, err2 := strconv.ParseUint(args[1], 10, 64)
		minGap, err3 := strconv.ParseUint(args[2], 10, 64)
		frontierTs, err4 := strconv.ParseUint(args[3], 10, 64)
		epochEndTs, err5 := strconv.ParseUint(args[4], 10, 64)
		settleDelay, err6 := strconv.ParseUint(args[5], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil {
			return "", "", fmt.Sprintf("upd_chk parse: %v", args)
		}
		hOK, eOK, err := evalRWUpdChk(lastH, frontierH, minGap, frontierTs, epochEndTs, settleDelay)
		if err != nil {
			return "", "", fmt.Sprintf("upd_chk: %v", err)
		}
		return fmt.Sprintf("upd_chk h=%s e=%s", bendBool(hOK), bendBool(eOK)), "", ""

	case "upd_cap":
		if len(args) != 4 {
			return "", "", fmt.Sprintf("upd_cap bad args: %v", args)
		}
		lastEpPlus1, err1 := strconv.ParseUint(args[0], 10, 64)
		isDP, err0 := parsePRBool(args[1])
		preDPLimit, err2 := strconv.ParseUint(args[2], 10, 64)
		dueEpochs, err3 := strconv.ParseUint(args[3], 10, 64)
		if err0 != nil || err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("upd_cap parse: %v", args)
		}
		settled, nextPlus1, err := evalRWUpdCap(lastEpPlus1, isDP, preDPLimit, dueEpochs)
		if err != nil {
			return "", "", fmt.Sprintf("upd_cap: %v", err)
		}
		return fmt.Sprintf("upd_cap settled=%d next=%d", settled, nextPlus1), "", ""

	// -------------------------------------------------------------------------
	// Subsystem 8: Isolated Per-Contract CollectReward & History (3 commands)
	// Directly catches Fault #4 (`collect-reward-keeps-deposit`).
	// -------------------------------------------------------------------------

	case "rew_add":
		if len(args) != 5 {
			return "", "", fmt.Sprintf("rew_add bad args: %v", args)
		}
		cAddr, err1 := parseRWContractID(args[0])
		ep, err2 := strconv.ParseUint(args[1], 10, 64)
		aID, err3 := strconv.ParseUint(args[2], 10, 64)
		z, err4 := strconv.ParseUint(args[3], 10, 64)
		q, err5 := strconv.ParseUint(args[4], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil {
			return "", "", fmt.Sprintf("rew_add parse: %v", args)
		}
		ctx := st.ledgers[cAddr]
		addr := rwAddr(aID)
		if err := abi_common.AddReward(ctx, ep, addr, common.FromUint64(z), common.FromUint64(q)); err != nil {
			return "", "", fmt.Sprintf("rew_add: %v", err)
		}
		k80 := abi_common.RewardDepositKey(addr)
		_, has, err := ctx.as.GetStorage(k80[:])
		if err != nil {
			return "", "", fmt.Sprintf("rew_add GetStorage: %v", err)
		}
		dep, err := abi_common.GetRewardDeposit(ctx, addr)
		if err != nil {
			return "", "", fmt.Sprintf("rew_add GetRewardDeposit: %v", err)
		}
		hist, err := abi_common.GetRewardDepositHistory(ctx, addr, ep)
		if err != nil {
			return "", "", fmt.Sprintf("rew_add GetRewardDepositHistory: %v", err)
		}
		dz, _ := dep.Znn.Uint64()
		dq, _ := dep.Qsr.Uint64()
		hz, _ := hist.Znn.Uint64()
		hq, _ := hist.Qsr.Uint64()
		return fmt.Sprintf("rew_add has=%s z=%d q=%d hz=%d hq=%d", bendBool(has), dz, dq, hz, hq), "", ""

	case "rew_col":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("rew_col bad args: %v", args)
		}
		cAddr, err1 := parseRWContractID(args[0])
		aID, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("rew_col parse: %v", args)
		}
		ctx := st.ledgers[cAddr]
		addr := rwAddr(aID)
		collectM := abi_common.CollectRewardMethod{}
		sendBlk := &nom.AccountBlock{
			Address: addr,
			Data:    abi_common.PackCollectReward(),
		}
		emitted, err := collectM.ReceiveBlock(ctx, sendBlk)
		var (
			ok    bool
			paidZ uint64
			paidQ uint64
			chk   string
		)
		if errors.Is(err, vmerr.ErrNothingToWithdraw) {
			ok = false
		} else if err != nil {
			return "", "", fmt.Sprintf("rew_col ReceiveBlock: %v", err)
		} else {
			ok = true
			for _, blk := range emitted {
				if blk.ToAddress != types.TokenContract || blk.TokenStandard != types.ZnnTokenStandard || !blk.Amount.IsZero() {
					chk = fmt.Sprintf("CollectReward emitted invalid outer block: to=%s zts=%s amt=%s",
						blk.ToAddress, blk.TokenStandard, blk.Amount)
					break
				}
				var mp token.MintParam
				if uErr := token.ABI().UnpackMethod(&mp, "Mint", blk.Data); uErr != nil {
					return "", "", fmt.Sprintf("rew_col unpack Mint: %v", uErr)
				}
				if mp.ReceiveAddress != addr {
					chk = fmt.Sprintf("CollectReward Mint receiver %s != %s", mp.ReceiveAddress, addr)
					break
				}
				amtU, _ := mp.Amount.Uint64()
				switch mp.TokenStandard {
				case types.ZnnTokenStandard:
					paidZ += amtU
				case types.QsrTokenStandard:
					paidQ += amtU
				default:
					chk = fmt.Sprintf("CollectReward Mint unexpected zts %s", mp.TokenStandard)
				}
			}
		}
		rem, err := abi_common.GetRewardDeposit(ctx, addr)
		if err != nil {
			return "", "", fmt.Sprintf("rew_col GetRewardDeposit: %v", err)
		}
		remZ, _ := rem.Znn.Uint64()
		remQ, _ := rem.Qsr.Uint64()
		return fmt.Sprintf("rew_col ok=%s z=%d q=%d rem_z=%d rem_q=%d",
			bendBool(ok), paidZ, paidQ, remZ, remQ), chk, ""

	case "rew_q":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("rew_q bad args: %v", args)
		}
		cAddr, err1 := parseRWContractID(args[0])
		ep, err2 := strconv.ParseUint(args[1], 10, 64)
		aID, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", "", fmt.Sprintf("rew_q parse: %v", args)
		}
		ctx := st.ledgers[cAddr]
		addr := rwAddr(aID)
		k80 := abi_common.RewardDepositKey(addr)
		_, has, err := ctx.as.GetStorage(k80[:])
		if err != nil {
			return "", "", fmt.Sprintf("rew_q GetStorage: %v", err)
		}
		dep, err := abi_common.GetRewardDeposit(ctx, addr)
		if err != nil {
			return "", "", fmt.Sprintf("rew_q GetRewardDeposit: %v", err)
		}
		hist, err := abi_common.GetRewardDepositHistory(ctx, addr, ep)
		if err != nil {
			return "", "", fmt.Sprintf("rew_q GetRewardDepositHistory: %v", err)
		}
		totZ, totQ, err := sumRWAllDeposits(ctx)
		if err != nil {
			return "", "", fmt.Sprintf("rew_q sumAllDeposits: %v", err)
		}
		dz, _ := dep.Znn.Uint64()
		dq, _ := dep.Qsr.Uint64()
		hz, _ := hist.Znn.Uint64()
		hq, _ := hist.Qsr.Uint64()
		return fmt.Sprintf("rew_q has=%s z=%d q=%d hz=%d hq=%d tot_z=%d tot_q=%d",
			bendBool(has), dz, dq, hz, hq, totZ, totQ), "", ""

	default:
		return "", "", fmt.Sprintf("unknown rewards trace command %q", cmd)
	}
}

// -----------------------------------------------------------------------------
// Subsystem Production Helpers
// -----------------------------------------------------------------------------

func rwTermsStrictlySorted(recs []*pillar.PillarEpochTerms) bool {
	for i := 1; i < len(recs); i++ {
		if recs[i-1].EffectiveEpoch >= recs[i].EffectiveEpoch {
			return false
		}
	}
	return true
}

// evalTermsResolveViaUpdate runs real Pillar.UpdateMethod.ReceiveBlock on
// targetEp to resolve (giveBlock, giveDelegate) and (when mutate == true) prune
// [0x06] records strictly older than the governing record for targetEp.
func (st *rewardsNodeState) evalTermsResolveViaUpdate(sporkOn bool, targetEp uint64, mutate bool) (uint64, uint64, error) {
	ctx := st.termsCtx
	if !mutate {
		ctx = st.termsCtx.cloneWithBase()
	}
	ctx.sporks[types.EpochRewardTermsSpork] = sporkOn
	ctx.sporks[types.DynamicPlasmaSpork] = true
	if err := abi_common.SaveLastUpdate(ctx, 0); err != nil {
		return 0, 0, err
	}
	if err := abi_common.SaveLastEpochUpdate(ctx, int64(targetEp)-1); err != nil {
		return 0, 0, err
	}
	ctx.frontier.Height = 300
	ctx.frontier.TimestampUnix = rwBaseT0 + (targetEp+1)*abi_common.SecsInDay + uint64(abi_common.EpochUpdateGracePeriodSec)
	ctx.provider = &rwStaticStatsProvider{
		ticker: election.NewTicker(rwBaseT0),
		stats: map[uint64]*engine.EpochStats{
			targetEp: {
				Epoch:       targetEp,
				TotalWeight: common.FromUint64(100),
				Pillars: map[string]*engine.PillarEpochStat{
					"P1": {Name: "P1", ProducedBlockNum: 1, ExpectedBlockNum: 1, Weight: common.FromUint64(100)},
				},
			},
		},
		delegations: map[uint64]map[string]*engine.PillarDelegationDetail{
			targetEp: {},
		},
	}

	contract := pillar.NewContract(st.params)
	updM, _ := contract.GetMethod(pillar.SelectorUpdate)
	if _, err := updM.ReceiveBlock(ctx, &nom.AccountBlock{Address: rwAddr(8003), Data: abi_common.PackUpdate()}); err != nil {
		return 0, 0, err
	}
	h, err := pillar.GetPillarEpochHistory(ctx, targetEp, "P1")
	if err != nil {
		return 0, 0, err
	}
	return uint64(h.GiveBlockRewardPercentage), uint64(h.GiveDelegateRewardPercentage), nil
}

// evalRWPillarRew drives real Pillar.UpdateMethod.ReceiveBlock twice (once with
// 100% producing share for br, once with 100% delegation share for dr).
func evalRWPillarRew(pMom, dMom, prod, expN, wP, bExpTot, wTot uint64) (uint64, uint64, error) {
	runSingle := func(prodPct, delPct, emitZnn uint64) (uint64, error) {
		params, err := rwCustomParams(func(c *common.ProtocolParamsConfig) {
			rwSetEpochDuration(c, 1)
			c.PillarProducingZnnSharePct = prodPct
			c.PillarDelegationZnnSharePct = delPct
			c.SentinelZnnSharePct = 0
			c.LiquidityZnnSharePct = 0
			c.NetworkZnnRewardConfig[0] = common.FromUint64(emitZnn)
		})
		if err != nil {
			return 0, err
		}
		ctx := newRWVmCtx(types.PillarContract, 300, rwBaseT0+1+uint64(abi_common.EpochUpdateGracePeriodSec), params)
		rewAddr := rwAddr(9101)
		if err := pillar.SavePillarInfo(ctx, &pillar.PillarInfo{
			Name:                         "P1",
			BlockProducingAddress:        rwAddr(9102),
			RewardWithdrawAddress:        rewAddr,
			StakeAddress:                 rwAddr(9103),
			Amount:                       common.FromUint64(1_500_000_000_000),
			RegistrationTime:             int64(rwBaseT0),
			GiveBlockRewardPercentage:    0,
			GiveDelegateRewardPercentage: 0,
			PillarType:                   pillar.PillarTypeNormal,
		}); err != nil {
			return 0, err
		}

		pilStats := map[string]*engine.PillarEpochStat{
			"P1": {
				Name:             "P1",
				ProducedBlockNum: uint32(prod),
				ExpectedBlockNum: uint32(expN),
				Weight:           common.FromUint64(wP),
			},
		}
		if bExpTot > expN {
			// Auxiliary registered pillar adjusts B_exp_total to exact bExpTot.
			if err := pillar.SavePillarInfo(ctx, &pillar.PillarInfo{
				Name:                  "P_OTHER",
				BlockProducingAddress: rwAddr(9112),
				RewardWithdrawAddress: rwAddr(9111),
				StakeAddress:          rwAddr(9113),
				Amount:                common.FromUint64(1_500_000_000_000),
				RegistrationTime:      int64(rwBaseT0),
				PillarType:            pillar.PillarTypeNormal,
			}); err != nil {
				return 0, err
			}
			pilStats["P_OTHER"] = &engine.PillarEpochStat{
				Name:             "P_OTHER",
				ProducedBlockNum: 0,
				ExpectedBlockNum: uint32(bExpTot - expN),
				Weight:           common.ZeroUint256(),
			}
		}
		ctx.provider = &rwStaticStatsProvider{
			ticker: election.Ticker{GenesisTs: rwBaseT0, TickDuration: 1, BlockTime: 1, NodeCount: 1, EpochDuration: 1},
			stats: map[uint64]*engine.EpochStats{
				0: {Epoch: 0, TotalWeight: common.FromUint64(wTot), Pillars: pilStats},
			},
			delegations: map[uint64]map[string]*engine.PillarDelegationDetail{0: {}},
		}

		contract := pillar.NewContract(params)
		updM, _ := contract.GetMethod(pillar.SelectorUpdate)
		if _, err := updM.ReceiveBlock(ctx, &nom.AccountBlock{Address: rwAddr(9103), Data: abi_common.PackUpdate()}); err != nil {
			return 0, err
		}
		h, err := abi_common.GetRewardDepositHistory(ctx, rewAddr, 0)
		if err != nil {
			return 0, err
		}
		v, _ := h.Znn.Uint64()
		return v, nil
	}

	br, err := runSingle(100, 0, pMom)
	if err != nil {
		return 0, 0, err
	}
	if bExpTot < expN {
		return 0, 0, fmt.Errorf("pillar_rew requires bExpTot (%d) >= expN (%d)", bExpTot, expN)
	}
	dr, err := runSingle(0, 100, dMom)
	if err != nil {
		return 0, 0, err
	}
	return br, dr, nil
}

// evalRWPillarSplit drives real Pillar.UpdateMethod.ReceiveBlock with exact
// BlockReward == br and DelegationReward == dr, returning the exact owner
// payout, toGive, and per-backer payouts. Directly catches Fault #2
// (`pillar-zero-backer-drops-togive`).
func evalRWPillarSplit(br, dr, gb, gd, totalW uint64, ws []uint64) (owner, tg uint64, backers []uint64, err error) {
	runSplit := func(tw uint64, weights []uint64) (uint64, []uint64, error) {
		var (
			prodPct, delPct, emitZnn uint64
			prodN, expN              uint32
			wP, wTot                 uint64
		)
		switch {
		case br > 0:
			// prodPerMom = (2*50)/100 = 1, delPerMom = (2*50)/100 = 1:
			//   BlockReward = 1 * br = br
			//   DelReward   = ((1 * br * dr * br) / br) / br = dr
			prodPct, delPct, emitZnn = 50, 50, 2
			prodN, expN = uint32(br), uint32(br)
			wP, wTot = dr, br
		case dr > 0:
			prodPct, delPct, emitZnn = 0, 100, dr
			prodN, expN = 1, 1
			wP, wTot = 1, 1
		default:
			prodPct, delPct, emitZnn = 50, 50, 0
			prodN, expN = 0, 0
			wP, wTot = 0, 0
		}

		params, err := rwCustomParams(func(c *common.ProtocolParamsConfig) {
			rwSetEpochDuration(c, 1)
			c.PillarProducingZnnSharePct = prodPct
			c.PillarDelegationZnnSharePct = delPct
			c.SentinelZnnSharePct = 0
			c.LiquidityZnnSharePct = 0
			c.NetworkZnnRewardConfig[0] = common.FromUint64(emitZnn)
		})
		if err != nil {
			return 0, nil, err
		}

		ctx := newRWVmCtx(types.PillarContract, 300, rwBaseT0+1+uint64(abi_common.EpochUpdateGracePeriodSec), params)
		rewAddr := rwAddr(9201)
		if err := pillar.SavePillarInfo(ctx, &pillar.PillarInfo{
			Name:                         "P1",
			BlockProducingAddress:        rwAddr(9202),
			RewardWithdrawAddress:        rewAddr,
			StakeAddress:                 rwAddr(9203),
			Amount:                       common.FromUint64(1_500_000_000_000),
			RegistrationTime:             int64(rwBaseT0),
			GiveBlockRewardPercentage:    uint8(gb),
			GiveDelegateRewardPercentage: uint8(gd),
			PillarType:                   pillar.PillarTypeNormal,
		}); err != nil {
			return 0, nil, err
		}

		dels := map[string]*engine.PillarDelegationDetail{
			"P1": {
				Name:    "P1",
				Weight:  common.ZeroUint256(),
				Backers: map[types.Address]common.Uint256{},
			},
		}
		if tw > 0 {
			bMap := make(map[types.Address]common.Uint256, len(weights)+1)
			var wSum uint64
			for i, w := range weights {
				bMap[rwAddr(10_000+uint64(i))] = common.FromUint64(w)
				wSum += w
			}
			if wSum > tw {
				return 0, nil, fmt.Errorf("pillar_split sum(ws)=%d > total_w=%d", wSum, tw)
			}
			if wSum < tw {
				bMap[rwAddr(19_999)] = common.FromUint64(tw - wSum)
			}
			dels["P1"] = &engine.PillarDelegationDetail{
				Name:    "P1",
				Weight:  common.FromUint64(tw),
				Backers: bMap,
			}
		}

		ctx.provider = &rwStaticStatsProvider{
			ticker: election.Ticker{GenesisTs: rwBaseT0, TickDuration: 1, BlockTime: 1, NodeCount: 1, EpochDuration: 1},
			stats: map[uint64]*engine.EpochStats{
				0: {
					Epoch:       0,
					TotalWeight: common.FromUint64(wTot),
					Pillars: map[string]*engine.PillarEpochStat{
						"P1": {Name: "P1", ProducedBlockNum: prodN, ExpectedBlockNum: expN, Weight: common.FromUint64(wP)},
					},
				},
			},
			delegations: map[uint64]map[string]*engine.PillarDelegationDetail{0: dels},
		}

		contract := pillar.NewContract(params)
		updM, _ := contract.GetMethod(pillar.SelectorUpdate)
		if _, err := updM.ReceiveBlock(ctx, &nom.AccountBlock{Address: rwAddr(9203), Data: abi_common.PackUpdate()}); err != nil {
			return 0, nil, err
		}

		ownerHist, err := abi_common.GetRewardDepositHistory(ctx, rewAddr, 0)
		if err != nil {
			return 0, nil, err
		}
		ownerU, _ := ownerHist.Znn.Uint64()

		var outs []uint64
		if tw > 0 {
			outs = make([]uint64, len(weights))
			for i := range weights {
				bh, err := abi_common.GetRewardDepositHistory(ctx, rwAddr(10_000+uint64(i)), 0)
				if err != nil {
					return 0, nil, err
				}
				outs[i], _ = bh.Znn.Uint64()
			}
		}
		return ownerU, outs, nil
	}

	owner, backers, err = runSplit(totalW, ws)
	if err != nil {
		return 0, 0, nil, err
	}
	if totalW > 0 {
		if br+dr >= owner {
			tg = (br + dr) - owner
		}
	} else {
		// Derive tg via a 1-backer probe on real Pillar.UpdateMethod so zero-backer
		// fallback faults surface cleanly in `owner` without masking `tg`.
		ownerWithBacker, _, err := runSplit(1, []uint64{1})
		if err != nil {
			return 0, 0, nil, err
		}
		if br+dr >= ownerWithBacker {
			tg = (br + dr) - ownerWithBacker
		}
	}
	return owner, tg, backers, nil
}

// evalRWSentElig calls production sentinel.IsEligibleForEpoch directly.
// Directly catches Fault #1 (`sentinel-uptime-allows-exact-90pct`).
func evalRWSentElig(daySecs, startT, endT uint64) bool {
	if endT == 0 {
		return false
	}
	const base int64 = 1000
	info := &sentinel.SentinelInfo{
		Owner:                 rwAddr(9301),
		RegistrationTimestamp: base + int64(startT),
		RevokeTimestamp:       base + int64(endT),
	}
	return sentinel.IsEligibleForEpoch(info, base, base+int64(daySecs), 90)
}

func evalRWSentDist(zTot, qTot, eligCnt uint64) (uint64, uint64, error) {
	params, err := rwCustomParams(func(c *common.ProtocolParamsConfig) {
		rwSetEpochDuration(c, abi_common.SecsInDay)
		c.PillarProducingZnnSharePct = 0
		c.PillarDelegationZnnSharePct = 0
		c.SentinelZnnSharePct = 100
		c.LiquidityZnnSharePct = 0
		c.SentinelQsrSharePct = 100
		c.LiquidityQsrSharePct = 0
		c.StakeQsrSharePct = 0
		c.NetworkZnnRewardConfig[0] = common.FromUint64(zTot)
		c.NetworkQsrRewardConfig[0] = common.FromUint64(qTot)
	})
	if err != nil {
		return 0, 0, err
	}
	ctx := newRWVmCtx(types.SentinelContract, 300, rwBaseT0+abi_common.SecsInDay+uint64(abi_common.EpochUpdateGracePeriodSec), params)
	for i := uint64(0); i < eligCnt; i++ {
		if err := sentinel.SaveSentinelInfo(ctx, &sentinel.SentinelInfo{
			Owner:                 rwAddr(20_000 + i),
			RegistrationTimestamp: int64(rwBaseT0),
		}); err != nil {
			return 0, 0, err
		}
	}
	contract := sentinel.NewContract(params)
	updM, _ := contract.GetMethod(sentinel.SelectorUpdate)
	if _, err := updM.ReceiveBlock(ctx, &nom.AccountBlock{Address: rwAddr(20_000), Data: abi_common.PackUpdate()}); err != nil {
		return 0, 0, err
	}
	if eligCnt == 0 {
		return 0, 0, nil
	}
	h, err := abi_common.GetRewardDepositHistory(ctx, rwAddr(20_000), 0)
	if err != nil {
		return 0, 0, err
	}
	zU, _ := h.Znn.Uint64()
	qU, _ := h.Qsr.Uint64()
	return zU, qU, nil
}

func evalRWSentReg(alreadyExists bool, znnAmt, reqZnn uint64) (bool, error) {
	params, err := rwCustomParams(func(c *common.ProtocolParamsConfig) {
		c.SentinelRegisterZnnAmount = common.FromUint64(reqZnn)
	})
	if err != nil {
		return false, err
	}
	ctx := newRWVmCtx(types.SentinelContract, 10, rwBaseT0, params)
	owner := rwAddr(9350)
	if err := abi_common.SaveQsrDeposit(ctx, owner, params.Config().SentinelRegisterQsrAmount); err != nil {
		return false, err
	}
	if alreadyExists {
		// Seed a revoked sentinel record so we also test no-re-register-after-revoke!
		if err := sentinel.SaveSentinelInfo(ctx, &sentinel.SentinelInfo{
			Owner:                 owner,
			RegistrationTimestamp: int64(rwBaseT0 - 100),
			RevokeTimestamp:       int64(rwBaseT0 - 10),
		}); err != nil {
			return false, err
		}
	}
	contract := sentinel.NewContract(params)
	regM, _ := contract.GetMethod(sentinel.SelectorRegister)
	sel := sentinel.SelectorRegister
	_, execErr := regM.ReceiveBlock(ctx, &nom.AccountBlock{
		Address:       owner,
		TokenStandard: types.ZnnTokenStandard,
		Amount:        common.FromUint64(znnAmt),
		Data:          sel[:],
	})
	if execErr == nil {
		return true, nil
	}
	if errors.Is(execErr, vmerr.ErrAlreadyRegistered) || errors.Is(execErr, vmerr.ErrInvalidTokenOrAmount) {
		return false, nil
	}
	return false, execErr
}

// evalRWStakeEW drives real Stake.UpdateMethod.ReceiveBlock over epoch [sEp, eEp)
// and recovers the entry's exact epoch weight through its pro-rata QSR payout.
func evalRWStakeEW(wAmt, startT, revT, sEp, eEp uint64) (uint64, error) {
	if eEp <= sEp {
		return 0, nil
	}
	dur := eEp - sEp
	lo := sEp
	if startT > lo {
		lo = startT
	}
	hi := eEp
	if revT != 0 && revT < hi {
		hi = revT
	}
	var expectedEW uint64
	if hi > lo {
		expectedEW = (hi - lo) * wAmt
	}

	// Shift all timestamps by rwBaseT0 so GenesisTimestampSec > 0 and
	// EpochTickerFromContext uses the custom EpochDurationSec == dur.
	// Use scale factor K > expectedEW + dur so even a +-1 error in actual
	// weight changes floor(qTot * actualEW / (actualEW + dur)).
	base := rwBaseT0
	scaleK := expectedEW + dur + 1
	qTot := scaleK * (expectedEW + dur)
	params, err := rwCustomParams(func(c *common.ProtocolParamsConfig) {
		c.GenesisTimestampSec = int64(base + sEp)
		rwSetEpochDuration(c, dur)
		c.SentinelQsrSharePct = 0
		c.LiquidityQsrSharePct = 0
		c.StakeQsrSharePct = 100
		c.NetworkQsrRewardConfig[0] = common.FromUint64(qTot)
	})
	if err != nil {
		return 0, err
	}
	ctx := newRWVmCtx(types.StakeContract, 300, base+eEp+uint64(abi_common.EpochUpdateGracePeriodSec), params)
	targetAddr := rwAddr(9401)
	refAddr := rwAddr(9402)
	var shiftedRev int64
	if revT != 0 {
		shiftedRev = int64(base + revT)
	}
	if err := stake.SaveStakeInfo(ctx, &stake.StakeInfo{
		StakeAddress:   targetAddr,
		Id:             rwHash(1),
		WeightedAmount: common.FromUint64(wAmt),
		StartTime:      int64(base + startT),
		RevokeTime:     shiftedRev,
	}); err != nil {
		return 0, err
	}
	if err := stake.SaveStakeInfo(ctx, &stake.StakeInfo{
		StakeAddress:   refAddr,
		Id:             rwHash(2),
		WeightedAmount: common.FromUint64(1),
		StartTime:      int64(base + sEp),
		RevokeTime:     0,
	}); err != nil {
		return 0, err
	}
	contract := stake.NewContract(params)
	updM, _ := contract.GetMethod(stake.SelectorUpdate)
	if _, err := updM.ReceiveBlock(ctx, &nom.AccountBlock{Address: targetAddr, Data: abi_common.PackUpdate()}); err != nil {
		return 0, err
	}
	h, err := abi_common.GetRewardDepositHistory(ctx, targetAddr, 0)
	if err != nil {
		return 0, err
	}
	gotScaled, _ := h.Qsr.Uint64()
	if gotScaled%scaleK != 0 {
		return gotScaled, nil
	}
	return gotScaled / scaleK, nil
}

func evalRWStakeDist(qTot, sumW uint64, ws []uint64) ([]uint64, error) {
	if sumW == 0 {
		return nil, nil
	}
	params, err := rwCustomParams(func(c *common.ProtocolParamsConfig) {
		rwSetEpochDuration(c, 1)
		c.SentinelQsrSharePct = 0
		c.LiquidityQsrSharePct = 0
		c.StakeQsrSharePct = 100
		c.NetworkQsrRewardConfig[0] = common.FromUint64(qTot)
	})
	if err != nil {
		return nil, err
	}
	ctx := newRWVmCtx(types.StakeContract, 300, rwBaseT0+1+uint64(abi_common.EpochUpdateGracePeriodSec), params)
	var acc uint64
	for i, w := range ws {
		acc += w
		if err := stake.SaveStakeInfo(ctx, &stake.StakeInfo{
			StakeAddress:   rwAddr(30_000 + uint64(i)),
			Id:             rwHash(100 + uint64(i)),
			WeightedAmount: common.FromUint64(w),
			StartTime:      int64(rwBaseT0),
		}); err != nil {
			return nil, err
		}
	}
	if acc > sumW {
		return nil, fmt.Errorf("stake_dist sum(ws)=%d > sum_w=%d", acc, sumW)
	}
	if acc < sumW {
		if err := stake.SaveStakeInfo(ctx, &stake.StakeInfo{
			StakeAddress:   rwAddr(39_999),
			Id:             rwHash(999),
			WeightedAmount: common.FromUint64(sumW - acc),
			StartTime:      int64(rwBaseT0),
		}); err != nil {
			return nil, err
		}
	}

	contract := stake.NewContract(params)
	updM, _ := contract.GetMethod(stake.SelectorUpdate)
	if _, err := updM.ReceiveBlock(ctx, &nom.AccountBlock{Address: rwAddr(30_000), Data: abi_common.PackUpdate()}); err != nil {
		return nil, err
	}

	out := make([]uint64, len(ws))
	for i := range ws {
		h, err := abi_common.GetRewardDepositHistory(ctx, rwAddr(30_000+uint64(i)), 0)
		if err != nil {
			return nil, err
		}
		out[i], _ = h.Qsr.Uint64()
	}
	return out, nil
}

func evalRWStakePrune(revT, eEp uint64, isDP, sumWZero bool) (bool, error) {
	if eEp == 0 {
		return false, nil
	}
	base := rwBaseT0
	params, err := rwCustomParams(func(c *common.ProtocolParamsConfig) {
		c.GenesisTimestampSec = int64(base)
		rwSetEpochDuration(c, eEp)
	})
	if err != nil {
		return false, err
	}
	ctx := newRWVmCtx(types.StakeContract, 300, base+eEp+uint64(abi_common.EpochUpdateGracePeriodSec), params)
	ctx.sporks[types.DynamicPlasmaSpork] = isDP

	targetAddr := rwAddr(9501)
	targetID := rwHash(501)
	wTarget := common.FromUint64(10)
	if sumWZero {
		wTarget = common.ZeroUint256()
	}
	var shiftedRev int64
	if revT != 0 {
		shiftedRev = int64(base + revT)
	}
	if err := stake.SaveStakeInfo(ctx, &stake.StakeInfo{
		StakeAddress:   targetAddr,
		Id:             targetID,
		WeightedAmount: wTarget,
		StartTime:      int64(base),
		RevokeTime:     shiftedRev,
	}); err != nil {
		return false, err
	}
	if !sumWZero {
		if err := stake.SaveStakeInfo(ctx, &stake.StakeInfo{
			StakeAddress:   rwAddr(9502),
			Id:             rwHash(502),
			WeightedAmount: common.FromUint64(100),
			StartTime:      int64(base),
			RevokeTime:     0,
		}); err != nil {
			return false, err
		}
	}

	contract := stake.NewContract(params)
	updM, _ := contract.GetMethod(stake.SelectorUpdate)
	if _, err := updM.ReceiveBlock(ctx, &nom.AccountBlock{Address: targetAddr, Data: abi_common.PackUpdate()}); err != nil {
		return false, err
	}
	_, getErr := stake.GetStakeInfo(ctx, targetAddr, targetID)
	if errors.Is(getErr, vmerr.ErrDataNonExistent) {
		return true, nil
	}
	if getErr != nil {
		return false, getErr
	}
	return false, nil
}

func evalRWUpdChk(lastH, frontierH, minGap, frontierTs, epochEndTs, settleDelay uint64) (hOK, eOK bool, err error) {
	base := rwBaseT0
	params, err := rwCustomParams(func(c *common.ProtocolParamsConfig) {
		if epochEndTs > 0 {
			c.GenesisTimestampSec = int64(base)
			rwSetEpochDuration(c, epochEndTs)
		} else {
			c.GenesisTimestampSec = int64(base - 1)
			rwSetEpochDuration(c, 1)
		}
		if settleDelay > 0 {
			c.EpochUpdateGracePeriodSec = int64(settleDelay)
		}
	})
	if err != nil {
		return false, false, err
	}
	ctx := newRWVmCtx(types.StakeContract, frontierH, base+frontierTs, params)
	if err := abi_common.SaveLastUpdate(ctx, lastH); err != nil {
		return false, false, err
	}
	if minGap == 0 {
		hOK = frontierH >= lastH
	} else {
		uErr := abi_common.CheckAndPerformUpdate(ctx, minGap)
		if uErr == nil {
			hOK = true
		} else if !errors.Is(uErr, vmerr.ErrUpdateTooRecent) {
			return false, false, uErr
		}
	}

	if settleDelay == 0 {
		eOK = frontierTs >= epochEndTs
	} else {
		_, eErr := abi_common.CheckAndPerformUpdateEpoch(ctx)
		if eErr == nil {
			eOK = true
		} else if !errors.Is(eErr, vmerr.ErrEpochUpdateTooRecent) {
			return false, false, eErr
		}
	}
	return hOK, eOK, nil
}

// evalRWUpdCap drives real Stake.UpdateMethod.ReceiveBlock (and cross-checks
// Sentinel.UpdateMethod) to verify MaxRewardEpochsPerCall = 50 post-DP cap.
// Directly catches Fault #5 (`stake-update-ignores-50-cap`).
func evalRWUpdCap(lastEpPlus1 uint64, isDP bool, preDPLimit, dueEpochs uint64) (uint64, uint64, error) {
	params := common.AlphanetParams().WithGenesis(int64(rwBaseT0), types.DefaultSporkAddress)
	frontierTs := rwBaseT0 + (lastEpPlus1+dueEpochs)*abi_common.SecsInDay + uint64(abi_common.EpochUpdateGracePeriodSec)
	if dueEpochs == 0 {
		frontierTs = rwBaseT0 + lastEpPlus1*abi_common.SecsInDay
	}

	ctx := newRWVmCtx(types.StakeContract, 300, frontierTs, params)
	ctx.sporks[types.DynamicPlasmaSpork] = isDP
	if err := abi_common.SaveLastEpochUpdate(ctx, int64(lastEpPlus1)-1); err != nil {
		return 0, 0, err
	}

	contract := stake.NewContract(params)
	updM, _ := contract.GetMethod(stake.SelectorUpdate)
	if _, err := updM.ReceiveBlock(ctx, &nom.AccountBlock{Address: rwAddr(9601), Data: abi_common.PackUpdate()}); err != nil {
		return 0, 0, err
	}
	le, err := abi_common.GetLastEpochUpdate(ctx)
	if err != nil {
		return 0, 0, err
	}
	nextPlus1 := uint64(le.LastEpoch + 1)
	settled := nextPlus1 - lastEpPlus1
	if !isDP && preDPLimit < dueEpochs {
		return 0, 0, fmt.Errorf("upd_cap pre-DP limit %d < due %d unsupported by real Stake.Update (uses MaxInt32)", preDPLimit, dueEpochs)
	}
	return settled, nextPlus1, nil
}

func sumRWAllDeposits(ctx *rwVmCtx) (totZ, totQ uint64, err error) {
	it, err := ctx.NewStorageIter([]byte{abi_common.PrefixRewardDeposit})
	if err != nil {
		return 0, 0, err
	}
	for ok := it.First(); ok; ok = it.Next() {
		if len(it.Key()) != 1+types.AddressSize {
			continue
		}
		var dep abi_common.RewardDeposit
		if decErr := abi_common.CommonABI().UnpackVariable(&dep, "rewardDeposit", it.Value()); decErr != nil {
			_ = it.Close()
			return 0, 0, decErr
		}
		z, _ := dep.Znn.Uint64()
		q, _ := dep.Qsr.Uint64()
		totZ += z
		totQ += q
	}
	iterErr := it.Error()
	closeErr := it.Close()
	if iterErr != nil {
		return 0, 0, iterErr
	}
	if closeErr != nil {
		return 0, 0, closeErr
	}
	return totZ, totQ, nil
}

// -----------------------------------------------------------------------------
// Scenario Runner (Exact spec/09 §4.2 bend-diff / bend-check / bend-unreadable)
// -----------------------------------------------------------------------------

type rewardsScenario struct {
	name  string
	lines []string
}

func runRewardsScenarios(t *testing.T, runner *bendRunner, scenarios []rewardsScenario) (totalSteps, totalDiff int) {
	t.Helper()

	type scenarioSpan struct {
		name  string
		start int
		count int
	}

	st, err := newRewardsNodeState()
	if err != nil {
		emitUnreadable(t, "rewards-init", err.Error())
		return 0, 0
	}
	defer st.close()

	// Chunk strictly at scenario boundaries so stateful scenarios (deleg, terms,
	// rew_*) never straddle a fresh Bend process invocation.
	idx := 0
	for idx < len(scenarios) {
		var (
			batchLines []string
			spans      []scenarioSpan
		)
		for idx < len(scenarios) {
			sc := scenarios[idx]
			extra := len(sc.lines)
			if len(spans) > 0 {
				extra++ // "reset_all" separator
			}
			if len(spans) > 0 && len(batchLines)+extra > maxRewardsBatchLines {
				break
			}
			if len(spans) > 0 {
				batchLines = append(batchLines, "reset_all")
			}
			spans = append(spans, scenarioSpan{
				name:  sc.name,
				start: len(batchLines),
				count: len(sc.lines),
			})
			batchLines = append(batchLines, sc.lines...)
			idx++
		}

		modelOut, err := runner.runRewardsTraceBatch(batchLines)
		if err != nil {
			emitUnreadable(t, "rewards-batch", err.Error())
			return totalSteps, totalDiff
		}

		for _, sp := range spans {
			if err := st.resetAll(); err != nil {
				emitUnreadable(t, sp.name, fmt.Sprintf("reset: %v", err))
				continue
			}
			for i := 0; i < sp.count; i++ {
				lineIdx := sp.start + i
				line := batchLines[lineIdx]
				want := modelOut[lineIdx]
				got, chkErr, unreadErr := st.evalCommand(line)
				totalSteps++
				if unreadErr != "" {
					emitUnreadable(t, sp.name, unreadErr)
					break
				}
				if chkErr != "" {
					emitCheck(t, sp.name, i, chkErr)
				}
				if got != want {
					emitDiff(t, sp.name, got, want)
					totalDiff++
					break
				}
			}
		}
	}
	return totalSteps, totalDiff
}

// -----------------------------------------------------------------------------
// Written Scenarios Covering All 53 Laws & All 5 Go -overlay Faults (Step 4 & 5)
// -----------------------------------------------------------------------------

func writtenRewardsScenarios() []rewardsScenario {
	return []rewardsScenario{
		// 1. ZNN & QSR emission schedule & pool share conservation (Laws 1..7)
		{
			name: "emissions-schedule-and-pool-shares",
			lines: []string{
				"emit_znn 0",
				"emit_znn 29",
				"emit_znn 30",
				"emit_znn 60",
				"emit_znn 90",
				"emit_znn 120",
				"emit_znn 150",
				"emit_znn 180",
				"emit_znn 210",
				"emit_znn 240",
				"emit_znn 270",
				"emit_znn 300",
				"emit_znn 999",
				"emit_qsr 0",
				"emit_qsr 119",
				"emit_qsr 120",
				"emit_qsr 209",
				"emit_qsr 210",
				"emit_qsr 500",
				"znn_pools 1000 10",
				"znn_pools 1440 8640",
				"znn_pools 777 7",
				"qsr_pools 1000",
				"qsr_pools 777",
			},
		},

		// 2. Zero-lock delegation weight & immutable past-epoch snapshot (Laws 8..13)
		{
			name: "zero-lock-delegation-and-snapshot-isolation",
			lines: []string{
				"deleg_init 1:50:10,2:30:none,3:20:20 1:50+50,2:30+10,3:20+0",
				"deleg_q 1 10",
				"deleg_set 2 10",
				"deleg_q 2 10",
				"deleg_undel 1 1 2",
				"deleg_q 1 10",
				"deleg_undel 2 2 2",
				"deleg_undel 3 3 2",
				"deleg_q 3 20",
			},
		},

		// 3. EpochRewardTermsSpork unsettled-epoch protection & pruning (Laws 14..20)
		//    Directly catches Fault #3 (`pillar-epoch-terms-overwrites-unsettled`).
		{
			name: "epoch-reward-terms-spork-protection-and-pruning",
			lines: []string{
				"terms_valid 0 0",
				"terms_valid 100 100",
				"terms_valid 101 0",
				"terms_valid 0 101",
				"terms_reset 0 50",
				"terms_upd 1 10 90 5 5", // baseline 0:(0,50), new 6:(10,90) (Fault #3 writes 5:(10,90)!)
				"terms_res 1 5",         // unsettled epoch 5 MUST use (0,50)!
				"terms_res 1 6",         // epoch 6 uses (10,90)
				"terms_res 0 5",         // pre-spork uses live (10,90)
				"terms_upd 1 25 75 7 6", // prunes 0 (<6), keeps 6, writes 8:(25,75)
				"terms_res 1 6",
				"terms_res 1 7",
				"terms_res 1 8",
				"terms_prune 8",
				"terms_res 1 8",
			},
		},

		// 4. Pillar two-pool split & zero-backer fallback (Laws 21..27)
		//    Directly catches Fault #2 (`pillar-zero-backer-drops-togive`).
		{
			name: "pillar-two-pool-split-and-zero-backer-fallback",
			lines: []string{
				"pillar_rew 100 40 10 10 400 20 500",
				"pillar_rew 100 40 5 0 400 20 500", // E_p == 0 => (0, 0)
				"pillar_rew 100 40 5 10 400 20 0",  // W_total == 0 => dr == 0
				"pillar_split 100 100 50 50 0 -",   // ZERO backers -> owner=200 (Fault #2 -> owner=100!)
				"pillar_split 120 80 25 75 0 -",    // ZERO backers -> owner=200 (Fault #2 -> owner=110!)
				"pillar_split 100 100 50 50 100 60,40",
				"pillar_split 120 80 25 75 100 33,33,34",
				"pillar_split 100 100 0 0 100 100",
				"pillar_split 100 100 100 100 100 50,50",
			},
		},

		// 5. Sentinel strict > 90% uptime, distribution & no re-register (Laws 28..33)
		//    Directly catches Fault #1 (`sentinel-uptime-allows-exact-90pct`).
		{
			name: "sentinel-strict-over-90pct-uptime-and-dist",
			lines: []string{
				"sent_elig 86400 0 77760", // EXACT 90% -> False (Fault #1 -> True!)
				"sent_elig 86400 0 77761", // > 90%     -> True
				"sent_elig 86400 8640 86400",
				"sent_elig 86400 8639 86400",
				"sent_elig 100 0 90", // EXACT 90% -> False (Fault #1 -> True!)
				"sent_elig 100 0 91", // > 90%     -> True
				"sent_elig 100 50 50",
				"sent_elig 100 60 50",
				"sent_dist 1000 500 0",
				"sent_dist 1000 500 3",
				"sent_reg 0 5000 5000",
				"sent_reg 0 4999 5000",
				"sent_reg 1 5000 5000", // revoked sentinel cannot re-register
			},
		},

		// 6. Stake duration weighting, epoch shares & pre/post-DP pruning (Laws 34..40)
		{
			name: "stake-weighting-distribution-and-pruning",
			lines: []string{
				"stake_wt 100 1",
				"stake_wt 100 6",
				"stake_wt 100 12",
				"stake_wt 77 5",
				"stake_ew 10 0 0 0 100",
				"stake_ew 10 25 75 0 100",
				"stake_ew 10 100 0 0 100",
				"stake_dist 1000 100 60,40",
				"stake_dist 1000 3 1,1,1",
				"stake_dist 1000 0 -",
				"stake_prune 0 100 1 0",
				"stake_prune 50 100 0 0",
				"stake_prune 100 100 1 0", // rev == E -> False
				"stake_prune 50 100 0 1",  // pre-DP sum_w==0 -> False
				"stake_prune 50 100 1 1",  // post-DP sum_w==0 -> True
			},
		},

		// 7. MaxRewardEpochsPerCall = 50 cap & delay guards (Laws 41..45)
		//    Directly catches Fault #5 (`stake-update-ignores-50-cap`).
		{
			name: "update-50-epoch-cap-and-delay-guards",
			lines: []string{
				"upd_chk 0 299 300 89999 86400 3600",
				"upd_chk 0 300 300 90000 86400 3600",
				"upd_chk 100 399 300 5000 1400 3600",
				"upd_chk 100 400 300 5000 1400 3600",
				"upd_cap 0 1 1000 80", // post-DP 80 due -> 50 (Fault #5 -> 80!)
				"upd_cap 5 1 1000 65", // post-DP 65 due -> 50, next=55 (Fault #5 -> 65!)
				"upd_cap 5 1 1000 50", // exact boundary 50
				"upd_cap 5 1 1000 12", // below cap 12
				"upd_cap 0 0 1000 65", // pre-DP uncapped -> 65
				"upd_cap 3 1 1000 0",  // 0 due -> 0
			},
		},

		// 8. Isolated per-contract CollectReward claim-once & zero-write (Laws 46..52)
		//    Directly catches Fault #4 (`collect-reward-keeps-deposit`).
		{
			name: "isolated-collect-reward-claim-once-and-zero-write",
			lines: []string{
				"rew_add pillar 0 1 0 0", // zero write persists [0x80]!
				"rew_q pillar 0 1",
				"rew_col pillar 1", // (0,0) -> ok=False
				"rew_add pillar 0 1 40 10",
				"rew_add sentinel 0 1 15 25",
				"rew_add stake 0 1 0 30",
				"rew_col pillar 1", // claims (40,10), deletes [0x80] (Fault #4 keeps [0x80]!)
				"rew_col pillar 1", // second claim -> ok=False (Fault #4 -> ok=True!)
				"rew_q pillar 0 1",
				"rew_q sentinel 0 1", // isolated: sentinel untouched!
				"rew_q stake 0 1",    // isolated: stake untouched!
				"rew_col sentinel 1",
				"rew_col stake 1",
				"rew_q sentinel 0 1",
				"rew_q stake 0 1",
			},
		},

		// 9. End-to-end story matching model.bend:story_rewards() (Law 53)
		{
			name: "end-to-end-rewards-story",
			lines: []string{
				"emit_znn 0",
				"emit_znn 300",
				"emit_qsr 0",
				"emit_qsr 210",
				"deleg_init 1:50:10 1:50+50",
				"deleg_undel 1 1 2",
				"terms_reset 0 50",
				"terms_upd 1 0 0 5 5",
				"terms_res 1 5",
				"terms_res 1 6",
				"pillar_split 100 100 50 50 0 -",
				"sent_elig 100 0 90",
				"sent_elig 100 0 91",
				"stake_wt 100 1",
				"stake_wt 100 12",
				"upd_cap 0 1 1000 80",
				"rew_add pillar 0 1 40 10",
				"rew_add sentinel 0 1 15 25",
				"rew_col pillar 1",
				"rew_col pillar 1",
				"rew_q sentinel 0 1",
			},
		},
	}
}

// -----------------------------------------------------------------------------
// Deterministic Randomized Differential Scenarios (Step 4)
// -----------------------------------------------------------------------------

func randomRewardsScenarios(count int, seed int64) []rewardsScenario {
	if count <= 0 {
		return nil
	}
	rng := rand.New(rand.NewSource(seed))
	out := make([]rewardsScenario, 0, count)

	cids := []string{"pillar", "sentinel", "stake"}
	for i := 0; i < count; i++ {
		var lines []string

		// 1. Emissions & pools
		ep := uint64(rng.Intn(400))
		z := uint64(100 + rng.Intn(2000))
		q := uint64(100 + rng.Intn(2000))
		moms := uint64(1 + rng.Intn(50))
		lines = append(lines,
			fmt.Sprintf("emit_znn %d", ep),
			fmt.Sprintf("emit_qsr %d", ep),
			fmt.Sprintf("znn_pools %d %d", z, moms),
			fmt.Sprintf("qsr_pools %d", q),
		)

		// 2. Delegation zero-lock & snapshot
		b1 := uint64(10 + rng.Intn(90))
		b2 := uint64(10 + rng.Intn(90))
		lines = append(lines,
			fmt.Sprintf("deleg_init 1:%d:1,2:%d:none 1:%d+%d,2:%d+0", b1, b2, b1, b2, b2),
			"deleg_set 2 1",
			"deleg_undel 1 1 2",
			"deleg_q 2 1",
		)

		// 3. EpochRewardTermsSpork (always pass distinct gb/gd so UpdatePillar records terms!)
		gb0 := uint64(rng.Intn(50))
		gd0 := uint64(rng.Intn(50))
		gb1 := gb0 + 1 + uint64(rng.Intn(40))
		gd1 := gd0 + 1 + uint64(rng.Intn(40))
		curE := uint64(2 + rng.Intn(10))
		unsetE := uint64(rng.Intn(int(curE) + 1))
		lines = append(lines,
			fmt.Sprintf("terms_reset %d %d", gb0, gd0),
			fmt.Sprintf("terms_upd 1 %d %d %d %d", gb1, gd1, curE, unsetE),
			fmt.Sprintf("terms_res 1 %d", curE),
			fmt.Sprintf("terms_res 1 %d", curE+1),
		)

		// 4. Pillar two-pool & zero-backer vs multi-backer split
		prod := uint64(1 + rng.Intn(20))
		expN := prod + uint64(rng.Intn(10))
		bExp := expN + uint64(rng.Intn(20))
		wP := uint64(10 + rng.Intn(200))
		wTot := wP + uint64(rng.Intn(200))
		br := uint64(10 + rng.Intn(300))
		dr := uint64(10 + rng.Intn(300))
		w1 := uint64(1 + rng.Intn(50))
		w2 := uint64(1 + rng.Intn(50))
		lines = append(lines,
			fmt.Sprintf("pillar_rew %d %d %d %d %d %d %d", 10+rng.Intn(50), 10+rng.Intn(50), prod, expN, wP, bExp, wTot),
			fmt.Sprintf("pillar_split %d %d %d %d 0 -", br, dr, gb1, gd1),
			fmt.Sprintf("pillar_split %d %d %d %d %d %d,%d", br, dr, gb1, gd1, w1+w2, w1, w2),
		)

		// 5. Sentinel strict > 90% & Stake weighting / pruning / 50-cap
		sT := uint64(rng.Intn(20))
		eT := sT + uint64(75+rng.Intn(25))
		if eT > 100 {
			eT = 100
		}
		months := uint64(1 + rng.Intn(12))
		sAmt := uint64(10 + rng.Intn(200))
		due := uint64(rng.Intn(85))
		dpFlag := rng.Intn(2)
		lines = append(lines,
			fmt.Sprintf("sent_elig 100 %d %d", sT, eT),
			fmt.Sprintf("sent_dist %d %d %d", z, q, rng.Intn(5)),
			fmt.Sprintf("stake_wt %d %d", sAmt, months),
			fmt.Sprintf("stake_ew %d %d %d 0 100", 1+rng.Intn(15), rng.Intn(40), rng.Intn(101)),
			fmt.Sprintf("stake_dist %d %d %d,%d", q, w1+w2, w1, w2),
			fmt.Sprintf("stake_prune %d 100 %d %d", rng.Intn(110), dpFlag, rng.Intn(2)),
			fmt.Sprintf("upd_cap %d %d 1000 %d", rng.Intn(10), dpFlag, due),
		)

		// 6. Isolated CollectReward
		c1 := cids[rng.Intn(len(cids))]
		c2 := cids[(rng.Intn(2)+1+slices.Index(cids, c1))%len(cids)]
		acct := uint64(1 + rng.Intn(4))
		lines = append(lines,
			fmt.Sprintf("rew_add %s %d %d %d %d", c1, ep, acct, rng.Intn(100), rng.Intn(100)),
			fmt.Sprintf("rew_add %s %d %d %d %d", c2, ep, acct, 1+rng.Intn(100), rng.Intn(100)),
			fmt.Sprintf("rew_col %s %d", c1, acct),
			fmt.Sprintf("rew_col %s %d", c1, acct),
			fmt.Sprintf("rew_q %s %d %d", c2, ep, acct),
		)

		out = append(out, rewardsScenario{
			name:  fmt.Sprintf("random-%02d", i),
			lines: lines,
		})
	}
	return out
}

// TestBendRewards runs Step 4 (written + BEND_RANDOM differential scenarios) and
// Step 5 (BEND_RANDOM=0 under go test -overlay fault injection) comparing
// production abi_common, pillar, sentinel, stake, chain, and consensus/engine
// against test/bend/rewards/trace.bend.
func TestBendRewards(t *testing.T) {
	runner, err := newBendRunner()
	if err != nil {
		emitUnreadable(t, "setup", err.Error())
		return
	}

	randomCount, err := parseEnvInt("BEND_RANDOM", defaultRandomCount)
	if err != nil || randomCount < 0 {
		emitUnreadable(t, "setup", fmt.Sprintf("invalid BEND_RANDOM: %v", err))
		return
	}
	seed, err := parseEnvInt64("BEND_SEED", rewardsDefaultRandomSeed)
	if err != nil {
		emitUnreadable(t, "setup", fmt.Sprintf("invalid BEND_SEED: %v", err))
		return
	}

	scenarios := writtenRewardsScenarios()
	scenarios = append(scenarios, randomRewardsScenarios(randomCount, seed)...)

	steps, diff := runRewardsScenarios(t, runner, scenarios)
	t.Logf("rewards differential: scenarios=%d steps=%d different=%d (mode=%s random=%d seed=%d)",
		len(scenarios), steps, diff, runner.mode, randomCount, seed)
}

// -----------------------------------------------------------------------------
// Step 6: Sharded Exhaustive Sequence Enumeration (TestBendRewardsExhaustive)
// -----------------------------------------------------------------------------

type rewardsExState struct {
	step uint64
}

type rewardsExAction struct {
	name  string
	build func(st rewardsExState) ([]string, rewardsExState)
}

func rewardsAlphabet() []rewardsExAction {
	return []rewardsExAction{
		{
			name: "emissions_and_pools",
			build: func(st rewardsExState) ([]string, rewardsExState) {
				st.step++
				ep := (st.step * 60) % 360
				return []string{
					fmt.Sprintf("emit_znn %d", ep),
					fmt.Sprintf("emit_qsr %d", ep),
					fmt.Sprintf("znn_pools %d 10", 500+st.step*100),
					fmt.Sprintf("qsr_pools %d", 400+st.step*50),
				}, st
			},
		},
		{
			name: "deleg_zero_lock_snap",
			build: func(st rewardsExState) ([]string, rewardsExState) {
				st.step++
				bal := 30 + st.step*10
				return []string{
					fmt.Sprintf("deleg_init 1:%d:1,2:20:none 1:%d+%d", bal, bal, bal),
					"deleg_set 2 1",
					"deleg_undel 1 1 2",
					"deleg_q 1 1",
				}, st
			},
		},
		{
			name: "epoch_terms_spork",
			build: func(st rewardsExState) ([]string, rewardsExState) {
				st.step++
				gb := 10 + (st.step*15)%70
				gd := 20 + (st.step*10)%70
				curE := 2 + st.step
				return []string{
					"terms_reset 5 15",
					fmt.Sprintf("terms_upd 1 %d %d %d %d", gb, gd, curE, curE),
					fmt.Sprintf("terms_res 1 %d", curE),
					fmt.Sprintf("terms_res 1 %d", curE+1),
					fmt.Sprintf("terms_prune %d", curE+1),
				}, st
			},
		},
		{
			name: "pillar_two_pool_split",
			build: func(st rewardsExState) ([]string, rewardsExState) {
				st.step++
				br := 80 + st.step*20
				dr := 60 + st.step*10
				return []string{
					fmt.Sprintf("pillar_rew 20 10 4 4 %d 8 100", 20+st.step*10),
					fmt.Sprintf("pillar_split %d %d 25 50 0 -", br, dr),
					fmt.Sprintf("pillar_split %d %d 25 50 100 70,30", br, dr),
				}, st
			},
		},
		{
			name: "sentinel_gt90_and_reg",
			build: func(st rewardsExState) ([]string, rewardsExState) {
				st.step++
				endT := uint64(77760)
				if st.step%2 == 0 {
					endT = 77761
				}
				return []string{
					fmt.Sprintf("sent_elig 86400 0 %d", endT),
					fmt.Sprintf("sent_dist 1000 500 %d", 1+st.step%3),
					fmt.Sprintf("sent_reg %d 5000 5000", st.step%2),
				}, st
			},
		},
		{
			name: "stake_wt_dist_prune",
			build: func(st rewardsExState) ([]string, rewardsExState) {
				st.step++
				months := 1 + (st.step % 12)
				return []string{
					fmt.Sprintf("stake_wt 100 %d", months),
					"stake_ew 10 20 80 0 100",
					"stake_dist 1000 100 60,40",
					fmt.Sprintf("stake_prune 50 100 %d 1", st.step%2),
				}, st
			},
		},
		{
			name: "upd_cap_50_and_delay",
			build: func(st rewardsExState) ([]string, rewardsExState) {
				st.step++
				due := 40 + (st.step%3)*20
				return []string{
					"upd_chk 0 300 300 90000 86400 3600",
					fmt.Sprintf("upd_cap %d 1 1000 %d", st.step, due),
					fmt.Sprintf("upd_cap %d 0 1000 %d", st.step, due),
				}, st
			},
		},
		{
			name: "collect_reward_isolated",
			build: func(st rewardsExState) ([]string, rewardsExState) {
				st.step++
				return []string{
					fmt.Sprintf("rew_add pillar %d 1 %d 10", st.step, 20+st.step*5),
					fmt.Sprintf("rew_add sentinel %d 1 15 25", st.step),
					"rew_col pillar 1",
					"rew_col pillar 1",
					fmt.Sprintf("rew_q sentinel %d 1", st.step),
				}, st
			},
		},
	}
}

func buildRewardsExhaustiveShard(alphabet []rewardsExAction, depth, totalShards, shard int) ([]rewardsScenario, string) {
	var scenarios []rewardsScenario
	hasher := sha256.New()
	seqIdx := 0

	var dfs func(targetLen int, path []int)
	dfs = func(targetLen int, path []int) {
		if len(path) == targetLen {
			idx := seqIdx
			seqIdx++
			if idx%totalShards != shard {
				return
			}
			names := make([]string, len(path))
			var lines []string
			st := rewardsExState{}
			for i, actIdx := range path {
				act := alphabet[actIdx]
				names[i] = act.name
				var stepLines []string
				stepLines, st = act.build(st)
				lines = append(lines, stepLines...)
			}
			seqName := strings.Join(names, "/")
			hasher.Write([]byte(seqName))
			hasher.Write([]byte{'\n'})
			scenarios = append(scenarios, rewardsScenario{
				name:  seqName,
				lines: lines,
			})
			return
		}
		for i := range alphabet {
			dfs(targetLen, append(path, i))
		}
	}

	for length := 1; length <= depth; length++ {
		dfs(length, make([]int, 0, length))
	}
	return scenarios, hex.EncodeToString(hasher.Sum(nil))
}

// TestBendRewardsExhaustive runs Step 6 sharded exhaustive sequence comparison
// up to BEND_DEPTH across BEND_SHARDS shards, emitting the exact summary line
// validated by test/bend/summary.py. Returns cleanly without skipping when
// BEND_DEPTH is unset or 0.
func TestBendRewardsExhaustive(t *testing.T) {
	depth, err := parseEnvInt("BEND_DEPTH", 0)
	if err != nil || depth < 0 {
		emitUnreadable(t, "exhaustive-setup", fmt.Sprintf("invalid BEND_DEPTH: %v", err))
		return
	}
	if depth == 0 {
		return
	}

	totalShards, err := parseEnvInt("BEND_SHARDS", 1)
	if err != nil || totalShards <= 0 {
		emitUnreadable(t, "exhaustive-setup", fmt.Sprintf("invalid BEND_SHARDS: %v", err))
		return
	}
	shard, err := parseEnvInt("BEND_SHARD", 0)
	if err != nil || shard < 0 || shard >= totalShards {
		emitUnreadable(t, "exhaustive-setup", fmt.Sprintf("invalid BEND_SHARD=%d for BEND_SHARDS=%d", shard, totalShards))
		return
	}

	runner, err := newBendRunner()
	if err != nil {
		emitUnreadable(t, "exhaustive-setup", err.Error())
		return
	}

	alphabet := rewardsAlphabet()
	scenarios, namesDigest := buildRewardsExhaustiveShard(alphabet, depth, totalShards, shard)
	steps, diff := runRewardsScenarios(t, runner, scenarios)

	fmt.Printf("exhaustive: test=%s shard=%d/%d depth=%d steps=%d compared=%d names=%s different=%d\n",
		t.Name(), shard, totalShards, depth, steps, len(scenarios), namesDigest, diff)
}
