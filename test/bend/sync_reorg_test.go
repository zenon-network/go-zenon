//go:build bendrules

package bend_test

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/p2p/libp2p"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/protocol/pipeline"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

const (
	srMaxBatchLines = 300
	srGenesisTs     = uint64(1_700_000_000)
	srTenureSec     = int64(libp2p.PeerDBTenureThreshold / time.Second) // 86400s
	srPeerDBBaseSec = int64(1_700_000_000)
)

// -----------------------------------------------------------------------------
// Deterministic Keys, NodeIDs & PeerIDs (Cached for Fast Repeated Scenarios)
// -----------------------------------------------------------------------------

type srEdKey struct {
	pub  ed25519.PublicKey
	priv ed25519.PrivateKey
	addr types.Address
}

var (
	srKeyMu        sync.RWMutex
	srEdKeyCache   = make(map[string]srEdKey)
	srNodeIDCache  = make(map[uint64]p2p.NodeID)
	srPeerIDCache  = make(map[uint64]peer.ID)
	srPeerIDToUint = make(map[peer.ID]uint64)
)

func srGetEdKey(domain string, id uint64) srEdKey {
	k := fmt.Sprintf("%s:%d", domain, id)
	srKeyMu.RLock()
	if cached, ok := srEdKeyCache[k]; ok {
		srKeyMu.RUnlock()
		return cached
	}
	srKeyMu.RUnlock()

	seed := sha256.Sum256([]byte("go-zenon-v1-bend-sync-reorg-" + k))
	priv := ed25519.NewKeyFromSeed(seed[:ed25519.SeedSize])
	pub := priv.Public().(ed25519.PublicKey)
	ek := srEdKey{pub: pub, priv: priv, addr: types.PubKeyToAddress(pub)}

	srKeyMu.Lock()
	srEdKeyCache[k] = ek
	srKeyMu.Unlock()
	return ek
}

func srNodeID(id uint64) p2p.NodeID {
	srKeyMu.RLock()
	if nid, ok := srNodeIDCache[id]; ok {
		srKeyMu.RUnlock()
		return nid
	}
	srKeyMu.RUnlock()

	var scalar [32]byte
	sum := sha256.Sum256([]byte(fmt.Sprintf("go-zenon-v1-bend-sr-node-%d", id)))
	copy(scalar[:], sum[:])
	scalar[0] &= 0x0f
	if scalar[31] == 0 {
		scalar[31] = 1
	}
	pub65, err := crypto.ScalarBaseMult(scalar)
	if err != nil {
		panic(fmt.Sprintf("srNodeID(%d): %v", id, err))
	}
	var nid p2p.NodeID
	copy(nid[:], pub65[1:65])

	srKeyMu.Lock()
	srNodeIDCache[id] = nid
	srKeyMu.Unlock()
	return nid
}

func srPeerID(id uint64) peer.ID {
	srKeyMu.RLock()
	if pid, ok := srPeerIDCache[id]; ok {
		srKeyMu.RUnlock()
		return pid
	}
	srKeyMu.RUnlock()

	var scalar [32]byte
	sum := sha256.Sum256([]byte(fmt.Sprintf("go-zenon-v1-bend-sr-peer-%d", id)))
	copy(scalar[:], sum[:])
	scalar[0] &= 0x0f
	if scalar[31] == 0 {
		scalar[31] = 1
	}
	pk, err := p2p.PrivateKeyFromBytes(scalar[:])
	if err != nil {
		panic(fmt.Sprintf("srPeerID(%d) key: %v", id, err))
	}
	defer pk.Zeroize()

	lpKey, err := libp2p.Secp256k1PrivKeyToLibp2p(pk)
	if err != nil {
		panic(fmt.Sprintf("srPeerID(%d) lp2p key: %v", id, err))
	}
	pid, err := peer.IDFromPrivateKey(lpKey)
	if err != nil {
		panic(fmt.Sprintf("srPeerID(%d) peer.ID: %v", id, err))
	}

	srKeyMu.Lock()
	srPeerIDCache[id] = pid
	srPeerIDToUint[pid] = id
	srKeyMu.Unlock()
	return pid
}

func srOriginString(origin uint64) string {
	hi := (origin/250)%200 + 1
	lo := (origin % 250) + 1
	return fmt.Sprintf("ipv4:%d.%d.0.0/16", hi, lo)
}

// -----------------------------------------------------------------------------
// Batched Bend Runner for test/bend/sync_reorg/trace.bend
// -----------------------------------------------------------------------------

func (r *bendRunner) runSyncReorgTraceBatch(lines []string) ([]string, error) {
	if len(lines) == 0 {
		return nil, nil
	}

	tmpDir, err := os.MkdirTemp("", "go-zenon-bend-sync-reorg-*")
	if err != nil {
		return nil, fmt.Errorf("create temp dir for sync_reorg trace: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	if err := os.Chmod(tmpDir, 0o755); err != nil {
		return nil, fmt.Errorf("chmod temp dir for sync_reorg trace: %w", err)
	}

	tracePath := filepath.Join(tmpDir, "commands.txt")
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(tracePath, []byte(content), 0o644); err != nil {
		return nil, fmt.Errorf("write sync_reorg trace file: %w", err)
	}

	var cmd *exec.Cmd
	if r.mode == "native" {
		cmd = exec.Command(r.bendBin, "test/bend/sync_reorg/trace.bend", "file", tracePath)
		cmd.Dir = r.repoRoot
		cmd.Env = append(os.Environ(), "BEND_NO_TELEMETRY=1")
	} else {
		cmd = exec.Command(
			"docker", "run", "--rm", "--network", "none",
			"-v", r.repoRoot+":/work:ro",
			"-v", tmpDir+":/trace:ro",
			r.image,
			"test/bend/sync_reorg/trace.bend", "file", "/trace/commands.txt",
		)
	}

	raw, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("bend sync_reorg trace failed (%s): %v\n%s", r.mode, err, string(raw))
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
		return nil, fmt.Errorf("bend sync_reorg trace produced %d lines for %d commands:\n%s",
			len(out), len(lines), string(raw))
	}
	return out, nil
}

// -----------------------------------------------------------------------------
// Parsing & Formatting Helpers Matching test/bend/sync_reorg/trace.bend
// -----------------------------------------------------------------------------

func srParseU64(s string) (uint64, error) {
	return strconv.ParseUint(s, 10, 64)
}

func srParseBool(s string) bool {
	return s == "1" || s == "true" || s == "True"
}

func srParseNatCSV(s string) ([]uint64, error) {
	if s == "" || s == "-" {
		return nil, nil
	}
	parts := strings.Split(s, ",")
	out := make([]uint64, 0, len(parts))
	for _, p := range parts {
		v, err := srParseU64(p)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func srFormatNatCSV(xs []uint64) string {
	if len(xs) == 0 {
		return "-"
	}
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = strconv.FormatUint(x, 10)
	}
	return strings.Join(parts, ",")
}

type srMomItemSpec struct {
	ctxOK   bool
	hashOK  bool
	sigOK   bool
	powOK   bool
	stateOK bool
}

func srParseMomBatch(s string) ([]srMomItemSpec, error) {
	if s == "" || s == "-" {
		return nil, nil
	}
	entries := strings.Split(s, ";")
	out := make([]srMomItemSpec, 0, len(entries))
	for _, ent := range entries {
		fs := strings.Split(ent, ",")
		if len(fs) != 5 {
			out = append(out, srMomItemSpec{})
			continue
		}
		out = append(out, srMomItemSpec{
			ctxOK:   srParseBool(fs[0]),
			hashOK:  srParseBool(fs[1]),
			sigOK:   srParseBool(fs[2]),
			powOK:   srParseBool(fs[3]),
			stateOK: srParseBool(fs[4]),
		})
	}
	return out, nil
}

type srSideBlkSpec struct {
	bid       uint64
	valid     bool
	txConfirm uint64
}

func srParseSideBatch(s string) ([]srSideBlkSpec, error) {
	if s == "" || s == "-" {
		return nil, nil
	}
	entries := strings.Split(s, ";")
	out := make([]srSideBlkSpec, 0, len(entries))
	for _, ent := range entries {
		fs := strings.Split(ent, ",")
		if len(fs) != 3 {
			out = append(out, srSideBlkSpec{})
			continue
		}
		bid, err := srParseU64(fs[0])
		if err != nil {
			return nil, err
		}
		txC, err := srParseU64(fs[2])
		if err != nil {
			return nil, err
		}
		out = append(out, srSideBlkSpec{
			bid:       bid,
			valid:     srParseBool(fs[1]),
			txConfirm: txC,
		})
	}
	return out, nil
}

func srIsqrt(n uint64) uint64 {
	if n == 0 {
		return 0
	}
	r := uint64(math.Floor(math.Sqrt(float64(n))))
	for (r+1)*(r+1) <= n {
		r++
	}
	for r*r > n {
		r--
	}
	return r
}

// -----------------------------------------------------------------------------
// Minimal Live SyncChain Node (MomentumPool + VersionedStore + AccountPool +
// MomentumVM + Pipeline + ReorgManager)
// -----------------------------------------------------------------------------

type srChainNode struct {
	nomEng    storage.KVEngine
	nomStore  *storage.VersionedStore
	hotCache  *storage.HotStateCache
	cacheEng  storage.KVEngine
	cc        *cache.ChainCache
	ap        *chain.AccountPool
	mp        *chain.MomentumPool
	sup       *supervisor.Supervisor
	mvm       *supervisor.MomentumVM
	pipe      *pipeline.Pipeline
	rm        *protocol.ReorgManager
	params    *common.ProtocolParams
	clock     *common.MockClock
	producer  srEdKey
	recipient srEdKey
	genesis   *nom.Momentum

	hashToBID map[types.Hash]uint64
	txOrder   []uint64
	txBlocks  map[uint64]*nom.AccountBlock
	nextTs    uint64
}

func newSRChainNode(fundedTxIDs []uint64, canonNewestFirst []uint64, finalized uint64, q *protocol.PeerQuarantine) (*srChainNode, error) {
	prod := srGetEdKey("producer", 1)
	sporkK := srGetEdKey("spork", 2)
	rcpt := srGetEdKey("recipient", 3)
	params := common.AlphanetParams().WithGenesis(int64(srGenesisTs), sporkK.addr)

	nomEng := storage.NewMemEngine()
	hot := storage.NewHotStateCache(2 << 20)
	opts := storage.DefaultVersionedOptions()
	opts.HotCache = hot
	nomStore, err := storage.NewVersionedStore(nomEng, opts)
	if err != nil {
		_ = nomEng.Close()
		return nil, err
	}
	cacheEng := storage.NewMemEngine()
	cc, err := cache.NewChainCache(cacheEng)
	if err != nil {
		_ = nomStore.Close()
		_ = nomEng.Close()
		_ = cacheEng.Close()
		return nil, err
	}
	ap := chain.NewAccountPool(nomStore)
	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{
		NomStore:    nomStore,
		ChainCache:  cc,
		AccountPool: ap,
		Params:      params,
	})
	if err != nil {
		_ = cacheEng.Close()
		_ = nomStore.Close()
		_ = nomEng.Close()
		return nil, err
	}

	reg := supervisor.NewFullRegistry(params)
	sup := supervisor.NewSupervisor(supervisor.SupervisorConfig{
		Registry: reg,
		Params:   params,
	})
	mvm := supervisor.NewMomentumVM(sup)
	clk := common.NewMockClock(time.Unix(int64(srGenesisTs)+1_000_000, 0).UTC())

	pipe, err := pipeline.New(pipeline.Config{
		MomentumPool:     mp,
		NomStore:         nomStore,
		HotCache:         hot,
		MomentumVM:       mvm,
		Params:           params,
		Clock:            clk,
		PreverifyWorkers: max(2, runtime.GOMAXPROCS(0)),
		PrefetchWorkers:  pipeline.MinPrefetchWorkers,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		_ = mp.Close()
		_ = cacheEng.Close()
		_ = nomEng.Close()
		return nil, err
	}

	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: mp,
		NomStore:     nomStore,
		AccountPool:  ap,
		MomentumVM:   mvm,
		Pipeline:     pipe,
		Quarantine:   q,
		Params:       params,
		Clock:        clk,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		_ = mp.Close()
		_ = cacheEng.Close()
		_ = nomEng.Close()
		return nil, err
	}

	n := &srChainNode{
		nomEng:    nomEng,
		nomStore:  nomStore,
		hotCache:  hot,
		cacheEng:  cacheEng,
		cc:        cc,
		ap:        ap,
		mp:        mp,
		sup:       sup,
		mvm:       mvm,
		pipe:      pipe,
		rm:        rm,
		params:    params,
		clock:     clk,
		producer:  prod,
		recipient: rcpt,
		hashToBID: make(map[types.Hash]uint64, len(canonNewestFirst)+8),
		txBlocks:  make(map[uint64]*nom.AccountBlock, len(fundedTxIDs)),
		nextTs:    srGenesisTs,
	}

	if len(canonNewestFirst) == 0 {
		return n, nil
	}

	// Build height-1 genesis funding all mempool tx accounts + verification sender.
	genPatch := storage.NewPatch()
	plasmaPref := chain.AccountStorePrefix(types.PlasmaContract)
	fundedSet := make(map[types.Address]struct{}, len(fundedTxIDs)+2)
	fundAddr := func(addr types.Address) {
		if _, dup := fundedSet[addr]; dup {
			return
		}
		fundedSet[addr] = struct{}{}
		bal32 := common.FromUint64(1_000_000_000_000).ToBytes32()
		pref := chain.AccountStorePrefix(addr)
		balKey := make([]byte, len(pref)+1+types.ZTSSize)
		copy(balKey, pref[:])
		balKey[len(pref)] = chain.PrefixAccountBalance
		copy(balKey[len(pref)+1:], types.ZnnTokenStandard[:])
		genPatch.Put(balKey, bal32[:])

		zKey := chain.NomZnnBalanceKey(addr)
		genPatch.Put(zKey[:], bal32[:])

		fusedKey := make([]byte, len(plasmaPref)+2+types.AddressSize)
		copy(fusedKey, plasmaPref[:])
		fusedKey[len(plasmaPref)] = chain.PrefixAccountContractStorage
		fusedKey[len(plasmaPref)+1] = 0x02
		copy(fusedKey[len(plasmaPref)+2:], addr[:])
		genPatch.Put(fusedKey, bal32[:])
	}

	for _, txID := range fundedTxIDs {
		fundAddr(srGetEdKey("tx", txID).addr)
	}
	fundAddr(srGetEdKey("verify-sender", 1).addr)

	genBID := canonNewestFirst[len(canonNewestFirst)-1]
	genProd := srGetEdKey("canon-prod", genBID)
	genMom := &nom.Momentum{
		Version:         1,
		ChainIdentifier: params.ChainIdentifier(),
		Height:          1,
		TimestampUnix:   srGenesisTs,
		ChangesHash:     genPatch.PatchHash(),
		PublicKey:       append([]byte(nil), genProd.pub...),
	}
	genMom.Hash = genMom.ComputeHash()
	genMom.Signature = ed25519.Sign(genProd.priv, genMom.Hash[:])

	if err := mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: genMom},
		Changes:  genPatch,
	}); err != nil {
		n.close()
		return nil, fmt.Errorf("commit genesis: %w", err)
	}
	n.genesis = genMom
	n.hashToBID[genMom.Hash] = genBID

	// Commit canonical heights 2..H (canonNewestFirst is head-first, so iterate backwards).
	// Use 100s spacing so side-chain blocks (+10..+89s) always have distinct TimestampUnix
	// and therefore distinct canonical Momentum.ComputeHash() values.
	prevMom := genMom
	for idx := len(canonNewestFirst) - 2; idx >= 0; idx-- {
		bid := canonNewestFirst[idx]
		height := uint64(len(canonNewestFirst) - idx)
		ts := prevMom.TimestampUnix + 100
		bProd := srGetEdKey("canon-prod", bid*1000+height)
		m := &nom.Momentum{
			Version:         1,
			ChainIdentifier: params.ChainIdentifier(),
			Height:          height,
			PreviousHash:    prevMom.Hash,
			TimestampUnix:   ts,
			ChangesHash:     storage.NewPatch().PatchHash(),
			PublicKey:       append([]byte(nil), bProd.pub...),
		}
		m.Hash = m.ComputeHash()
		m.Signature = ed25519.Sign(bProd.priv, m.Hash[:])

		dm := &nom.DetailedMomentum{Momentum: m}
		ms, rel := mp.GetFrontierMomentumStore()
		tx, applyErr := mvm.ApplyMomentum(ms, dm, supervisor.ApplyMomentumOptions{
			NowUnix:     uint64(clk.Now().Unix()),
			StoreLoader: mp.GetMomentumStoreAt,
		})
		rel()
		if applyErr != nil {
			n.close()
			return nil, fmt.Errorf("apply canonical height %d: %w", height, applyErr)
		}
		if err := mp.AddMomentumTransaction(tx); err != nil {
			n.close()
			return nil, fmt.Errorf("commit canonical height %d: %w", height, err)
		}
		n.hashToBID[m.Hash] = bid
		prevMom = m
		n.nextTs = ts
	}

	if finalized > 0 {
		mp.SetFinalizedHeight(finalized)
	}

	// Seed real signed uncommitted AccountBlocks into real AccountPool for each txID in mp_csv.
	seenTx := make(map[uint64]struct{}, len(fundedTxIDs))
	for _, txID := range fundedTxIDs {
		n.txOrder = append(n.txOrder, txID)
		if _, dup := seenTx[txID]; dup {
			continue
		}
		seenTx[txID] = struct{}{}
		sender := srGetEdKey("tx", txID)
		blk := &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      params.ChainIdentifier(),
			BlockType:            nom.BlockTypeUserSend,
			Height:               1,
			MomentumAcknowledged: genMom.Identifier(),
			Address:              sender.addr,
			ToAddress:            rcpt.addr,
			Amount:               common.FromUint64(100 + txID),
			TokenStandard:        types.ZnnTokenStandard,
			FusedPlasma:          21_000,
			PublicKey:            append([]byte(nil), sender.pub...),
		}
		blk.Hash = blk.ComputeHash()
		blk.Signature = ed25519.Sign(sender.priv, blk.Hash[:])
		ms, rel := mp.GetFrontierMomentumStore()
		vctx := verifier.NewStoreContext(ms, mp, ap, params).WithMomentumStoreLoader(mp.GetMomentumStoreAt)
		abTx, abErr := sup.ApplyBlock(vctx, blk, supervisor.ApplyOptions{
			External:      true,
			StoreLoader:   mp.GetMomentumStoreAt,
			MomentumStore: ms,
		})
		rel()
		if abErr != nil {
			n.close()
			return nil, fmt.Errorf("ApplyBlock(tx=%d): %w", txID, abErr)
		}
		if err := ap.AddAccountBlockTransaction(abTx, false, 0, 0); err != nil {
			n.close()
			return nil, fmt.Errorf("AccountPool.AddAccountBlockTransaction(tx=%d): %w", txID, err)
		}
		n.txBlocks[txID] = blk
	}

	return n, nil
}

func (n *srChainNode) close() {
	if n == nil {
		return
	}
	if n.mp != nil {
		_ = n.mp.Close()
		n.mp = nil
	}
	if n.cacheEng != nil {
		_ = n.cacheEng.Close()
		n.cacheEng = nil
	}
	if n.nomEng != nil {
		_ = n.nomEng.Close()
		n.nomEng = nil
	}
}

func (n *srChainNode) readCanonicalIDsNewestFirst() ([]uint64, error) {
	h := n.mp.Height()
	if h == 0 {
		return nil, nil
	}
	ms, rel := n.mp.GetFrontierMomentumStore()
	if ms == nil {
		return nil, chain.ErrMomentumPoolClosed
	}
	defer rel()

	out := make([]uint64, 0, h)
	for cur := h; cur >= 1; cur-- {
		m, err := ms.ByHeight(cur)
		if err != nil {
			return nil, err
		}
		if m == nil {
			return nil, fmt.Errorf("missing canonical momentum at height %d", cur)
		}
		bid, ok := n.hashToBID[m.Hash]
		if !ok {
			return nil, fmt.Errorf("unmapped momentum hash %s at height %d", m.Hash, cur)
		}
		out = append(out, bid)
	}
	return out, nil
}

func (n *srChainNode) readMempoolIDs() []uint64 {
	if len(n.txOrder) == 0 || n.ap == nil {
		return nil
	}
	var out []uint64
	for _, txID := range n.txOrder {
		blk, ok := n.txBlocks[txID]
		if !ok {
			continue
		}
		uncommitted := n.ap.GetUncommittedAccountBlocksByAddress(blk.Address)
		present := false
		for _, u := range uncommitted {
			if u.Hash == blk.Hash {
				present = true
				break
			}
		}
		if present {
			out = append(out, txID)
		}
	}
	return out
}

// buildSideChain constructs real contiguous DetailedMomentums extending forkH.
func (n *srChainNode) buildSideChain(forkH uint64, specs []srSideBlkSpec, sideTag uint64) ([]*nom.DetailedMomentum, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	curH := n.mp.Height()
	var prevHash types.Hash
	var prevTs uint64
	var parentMS *chain.MomentumStore
	var releaseParent func()

	if forkH >= 1 && forkH <= curH {
		ms, rel := n.mp.GetFrontierMomentumStore()
		if ms == nil {
			return nil, chain.ErrMomentumPoolClosed
		}
		fm, err := ms.ByHeight(forkH)
		rel()
		if err != nil || fm == nil {
			return nil, fmt.Errorf("canonical momentum at forkH=%d unavailable: %v", forkH, err)
		}
		prevHash = fm.Hash
		prevTs = fm.TimestampUnix
		var msErr error
		parentMS, releaseParent, msErr = n.mp.GetMomentumStoreAt(fm.Identifier())
		if msErr != nil {
			return nil, msErr
		}
		defer releaseParent()
	} else {
		// Synthetic unlinked ancestor for misplaced forkH > curH or forkH == 0.
		if forkH > 0 {
			var h types.Hash
			binary.BigEndian.PutUint64(h[24:32], forkH+900_000)
			prevHash = h
		}
		prevTs = srGenesisTs + forkH*10
	}

	// Build a temporary staging overlay anchored at forkH using FrontierView + RollbackPatches
	// so we compute exact real ChangesHash for every side block without mutating n.nomStore.
	var stageOv *storage.FlatOverlay
	var stageMS *chain.MomentumStore
	if parentMS != nil {
		view := n.nomStore.AcquireView()
		if view != nil {
			defer view.Release()
			stageOv = storage.NewFlatOverlay(view, nil, nil)
			for h := curH; h > forkH; h-- {
				rb, rbErr := n.nomStore.GetRollbackPatch(h)
				if rbErr != nil {
					return nil, fmt.Errorf("GetRollbackPatch(%d): %w", h, rbErr)
				}
				applyPatchOnly(stageOv, rb)
			}
			stageMS = chain.NewMomentumStoreOverlay(stageOv, nil, nil)
		}
	}

	nowUnix := uint64(n.clock.Now().Unix())
	confirmedInBatch := make(map[uint64]bool)
	out := make([]*nom.DetailedMomentum, 0, len(specs))

	for i, sb := range specs {
		height := forkH + uint64(i) + 1
		// Distinct strictly-increasing timestamp (never colliding with canonical +100s grid
		// or earlier sideTag attempts) so every side block produces a unique Momentum.Hash!
		ts := prevTs + 11 + ((sideTag*7 + sb.bid) % 79)
		sProd := srGetEdKey("side-prod", sideTag*10_000+sb.bid*100+height)

		var blocks []*nom.AccountBlock
		if sb.txConfirm != 0 && !confirmedInBatch[sb.txConfirm] {
			if blk, ok := n.txBlocks[sb.txConfirm]; ok {
				// Include tx only if currently uncommitted in AccountPool.
				uncommitted := n.ap.GetUncommittedAccountBlocksByAddress(blk.Address)
				for _, u := range uncommitted {
					if u.Hash == blk.Hash {
						blocks = append(blocks, blk.Copy())
						confirmedInBatch[sb.txConfirm] = true
						break
					}
				}
			}
		}

		m := &nom.Momentum{
			Version:         1,
			ChainIdentifier: n.params.ChainIdentifier(),
			Height:          height,
			PreviousHash:    prevHash,
			TimestampUnix:   ts,
			Content:         nom.NewMomentumContent(blocks),
			ChangesHash:     storage.NewPatch().PatchHash(),
			PublicKey:       append([]byte(nil), sProd.pub...),
		}

		// Compute real ChangesHash over our staging MomentumStore when anchored to a real parent.
		if stageMS != nil && height > 1 {
			m.Hash = m.ComputeHash()
			m.Signature = ed25519.Sign(sProd.priv, m.Hash[:])
			dmDraft := &nom.DetailedMomentum{Momentum: m, AccountBlocks: blocks}
			tx, applyErr := n.mvm.ApplyMomentum(stageMS, dmDraft, supervisor.ApplyMomentumOptions{
				NowUnix:          nowUnix,
				StoreLoader:      n.mp.GetMomentumStoreAt,
				BuildChangesHash: true,
			})
			if applyErr == nil {
				m.ChangesHash = tx.Detailed.Momentum.ChangesHash
				// Advance staging overlay with the real momentum changes + frontier keys for subsequent side blocks.
				if sb.valid {
					m.Hash = m.ComputeHash()
					m.Signature = ed25519.Sign(sProd.priv, m.Hash[:])
					applyPatchWithFrontier(stageOv, m, tx.Changes)
				}
			}
		}

		if !sb.valid {
			// Corrupt ChangesHash (passes VerifyMomentumStatic pre-check so ReorgManager
			// exercises real mid-batch rollback & AccountPool restore!).
			m.ChangesHash[0] ^= 0xff
		}
		m.Hash = m.ComputeHash()
		m.Signature = ed25519.Sign(sProd.priv, m.Hash[:])

		n.hashToBID[m.Hash] = sb.bid
		out = append(out, &nom.DetailedMomentum{
			Momentum:      m,
			AccountBlocks: blocks,
		})
		prevHash = m.Hash
		prevTs = ts
	}

	return out, nil
}

func applyPatchOnly(ov *storage.FlatOverlay, p *storage.Patch) {
	if p == nil {
		return
	}
	for _, op := range p.Entries() {
		if op.Deleted {
			ov.Delete(op.Key)
		} else {
			ov.Put(op.Key, op.Value)
		}
	}
}

func applyPatchWithFrontier(ov *storage.FlatOverlay, m *nom.Momentum, p *storage.Patch) {
	applyPatchOnly(ov, p)
	momBytes, err := m.SerializeProto()
	if err != nil {
		return
	}
	hhBytes := nom.SerializeHashHeightProto(m.Identifier())
	ov.Put([]byte{chain.KeyFrontierIdentifier}, hhBytes)

	var hKey [1 + types.HashSize]byte
	hKey[0] = chain.PrefixHeightByHash
	copy(hKey[1:], m.Hash[:])
	var hVal [8]byte
	binary.BigEndian.PutUint64(hVal[:], m.Height)
	ov.Put(hKey[:], hVal[:])

	var eKey [9]byte
	eKey[0] = chain.PrefixEntryByHeight
	binary.BigEndian.PutUint64(eKey[1:], m.Height)
	ov.Put(eKey[:], momBytes)
}

// -----------------------------------------------------------------------------
// Stage-2 Parallel Pre-Verify vs Serial Verification Runner (Real Pipeline & Verifier)
// -----------------------------------------------------------------------------

// buildVerifyBatch constructs a contiguous batch of real DetailedMomentums (each
// carrying 1 real signed UserSend AccountBlock with Difficulty=1 valid PoW or
// Difficulty=1<<20 invalid PoW) encoding the exact 5 boolean flags of MomItem.
func buildVerifyBatch(node *srChainNode, specs []srMomItemSpec) ([]*nom.DetailedMomentum, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	sender := srGetEdKey("verify-sender", 1)
	rcpt := node.recipient

	ms, rel := node.mp.GetFrontierMomentumStore()
	if ms == nil {
		return nil, chain.ErrMomentumPoolClosed
	}
	prevMom, err := ms.Frontier()
	rel()
	if err != nil {
		return nil, err
	}
	view := node.nomStore.AcquireView()
	if view == nil {
		return nil, storage.ErrClosed
	}
	defer view.Release()
	stageOv := storage.NewFlatOverlay(view, nil, nil)
	stageMS := chain.NewMomentumStoreOverlay(stageOv, nil, nil)

	nowUnix := uint64(node.clock.Now().Unix())
	prevBlkHash := types.ZeroHash
	prevBlkHeight := uint64(0)

	out := make([]*nom.DetailedMomentum, 0, len(specs))
	for i, sp := range specs {
		height := prevMom.Height + 1
		ts := prevMom.TimestampUnix + 10
		bHeight := prevBlkHeight + 1

		blk := &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      node.params.ChainIdentifier(),
			BlockType:            nom.BlockTypeUserSend,
			Height:               bHeight,
			PreviousHash:         prevBlkHash,
			MomentumAcknowledged: node.genesis.Identifier(),
			Address:              sender.addr,
			ToAddress:            rcpt.addr,
			Amount:               common.FromUint64(10 + uint64(i)),
			TokenStandard:        types.ZnnTokenStandard,
			FusedPlasma:          21_000,
			PublicKey:            append([]byte(nil), sender.pub...),
		}

		if sp.powOK {
			blk.Difficulty = 1
			nonce, err := pow.MinePoWNonce(context.Background(), blk.Address, blk.PreviousHash, blk.Difficulty)
			if err != nil {
				return nil, fmt.Errorf("MinePoWNonce: %w", err)
			}
			blk.Nonce = nonce
		} else {
			// Non-zero difficulty with zero nonce deterministically fails CheckPoWNonce.
			blk.Difficulty = 1 << 20
			blk.Nonce = nom.Nonce{}
		}
		blk.Hash = blk.ComputeHash()
		blk.Signature = ed25519.Sign(sender.priv, blk.Hash[:])

		blocks := []*nom.AccountBlock{blk}
		m := &nom.Momentum{
			Version:         1,
			ChainIdentifier: node.params.ChainIdentifier(),
			Height:          height,
			PreviousHash:    prevMom.Hash,
			TimestampUnix:   ts,
			Content:         nom.NewMomentumContent(blocks),
			ChangesHash:     storage.NewPatch().PatchHash(),
			PublicKey:       append([]byte(nil), node.producer.pub...),
		}

		// Compute real valid ChangesHash on staging overlay using SkipBlockVerify=true
		// (so even when powOK=false, ChangesHash reflects true execution unless stateOK=false).
		tx, applyErr := node.mvm.ApplyMomentum(stageMS, &nom.DetailedMomentum{
			Momentum:      m,
			AccountBlocks: blocks,
		}, supervisor.ApplyMomentumOptions{
			NowUnix:          nowUnix,
			StoreLoader:      node.mp.GetMomentumStoreAt,
			SkipBlockVerify:  true,
			BuildChangesHash: true,
		})
		if applyErr != nil {
			return nil, fmt.Errorf("buildVerifyBatch dry-run height %d: %w", height, applyErr)
		}
		m.ChangesHash = tx.Detailed.Momentum.ChangesHash

		if !sp.stateOK {
			m.ChangesHash[0] ^= 0xff
		}
		if !sp.ctxOK {
			m.Version = 99 // Triggers verifier.VerifyMomentum -> ErrMVersionInvalid (ErrContext)
		}

		m.Hash = m.ComputeHash()
		if !sp.hashOK {
			m.Hash[0] ^= 0xff
		}
		m.Signature = ed25519.Sign(node.producer.priv, m.Hash[:])
		if !sp.sigOK {
			m.Signature[0] ^= 0xff
		}

		out = append(out, &nom.DetailedMomentum{
			Momentum:      m,
			AccountBlocks: blocks,
		})

		// Advance staging state for subsequent contiguous items in batch.
		if sp.ctxOK && sp.hashOK && sp.sigOK && sp.powOK && sp.stateOK {
			applyPatchWithFrontier(stageOv, m, tx.Changes)
			prevMom = m
			prevBlkHash = blk.Hash
			prevBlkHeight = blk.Height
		} else {
			// Advance valid placeholder parent link so subsequent batch items stay structurally valid.
			validM := m.Copy()
			validM.Version = 1
			validM.ChangesHash = tx.Detailed.Momentum.ChangesHash
			validM.Hash = validM.ComputeHash()
			validM.Signature = ed25519.Sign(node.producer.priv, validM.Hash[:])
			applyPatchWithFrontier(stageOv, validM, tx.Changes)
			prevMom = validM
			prevBlkHash = blk.Hash
			prevBlkHeight = blk.Height
		}
	}

	return out, nil
}

// runVerifyOne executes Stage-4 deterministic check sequence on real verifier + MomentumVM,
// consulting Stage-2 PreverifiedMomentum when pv != nil, or running purely serially when pv == nil.
func runVerifyOne(node *srChainNode, dm *nom.DetailedMomentum, pv *verifier.PreverifiedMomentum, nowUnix uint64) (string, *chain.MomentumTransaction, error) {
	ms, rel := node.mp.GetFrontierMomentumStore()
	if ms == nil {
		return "", nil, chain.ErrMomentumPoolClosed
	}
	defer rel()

	vctx := verifier.NewStoreContext(ms, node.mp, nil, node.params).
		WithMomentumStoreLoader(node.mp.GetMomentumStoreAt)
	if pv != nil {
		vctx = vctx.WithPreverifiedMomentum(pv)
	}

	// 1. Context check (Version, ChainId, PreviousHash, Timestamp, Content)
	if err := verifier.VerifyMomentum(vctx, dm, nowUnix); err != nil {
		if errors.Is(err, vmerr.ErrMVersionInvalid) || errors.Is(err, vmerr.ErrMPreviousMissing) ||
			errors.Is(err, vmerr.ErrABChainIdentifierMismatch) || errors.Is(err, vmerr.ErrMTimestampNotIncreasing) {
			return "ErrContext", nil, nil
		}
		return "", nil, fmt.Errorf("unexpected VerifyMomentum error: %w", err)
	}

	// 2 & 3. Stateless Hash & Ed25519 Signature check (consulting Stage-2 PreverifiedMomentum when present!)
	if err := verifier.VerifyMomentumStaticWithPreverified(dm.Momentum, pv); err != nil {
		if errors.Is(err, vmerr.ErrMHashInvalid) {
			return "ErrHash", nil, nil
		}
		if errors.Is(err, vmerr.ErrMSignatureInvalid) {
			return "ErrSig", nil, nil
		}
		return "", nil, fmt.Errorf("unexpected VerifyMomentumStatic error: %w", err)
	}

	// 4. AccountBlock PoW check (consulting Stage-2 PreverifiedBlock.PoWOK when present!)
	for _, blk := range dm.AccountBlocks {
		if err := verifier.VerifyAccountBlock(vctx, blk, false); err != nil {
			if errors.Is(err, vmerr.ErrABPoWInvalid) {
				return "ErrPoW", nil, nil
			}
			return "", nil, fmt.Errorf("unexpected VerifyAccountBlock error: %w", err)
		}
	}

	// 5. Full VM execution & ChangesHash verification
	tx, err := node.mvm.ApplyMomentum(ms, dm, supervisor.ApplyMomentumOptions{
		NowUnix:     nowUnix,
		Preverified: pv,
		StoreLoader: node.mp.GetMomentumStoreAt,
	})
	if err != nil {
		if errors.Is(err, vmerr.ErrMChangesHashInvalid) {
			return "ErrState", nil, nil
		}
		return "", nil, fmt.Errorf("unexpected ApplyMomentum error: %w", err)
	}
	return "Ok", tx, nil
}

// evalVerifyBatchBoth runs BOTH Stage-2 parallel pre-verification + Stage-4 commit
// AND serial verification on fresh independent real nodes, also verifying full
// pipeline.ImportBatch vs pipeline.ImportBatchSerial parity when all items succeed!
func evalVerifyBatchBoth(specs []srMomItemSpec) (parIdx uint64, parErr string, serIdx uint64, serErr string, err error) {
	parNode, err := newSRChainNode(nil, []uint64{1}, 1, nil)
	if err != nil {
		return 0, "", 0, "", err
	}
	defer parNode.close()

	serNode, err := newSRChainNode(nil, []uint64{1}, 1, nil)
	if err != nil {
		return 0, "", 0, "", err
	}
	defer serNode.close()

	batchPar, err := buildVerifyBatch(parNode, specs)
	if err != nil {
		return 0, "", 0, "", err
	}
	batchSer, err := buildVerifyBatch(serNode, specs)
	if err != nil {
		return 0, "", 0, "", err
	}

	nowUnix := uint64(parNode.clock.Now().Unix())

	// Parallel path: real Stage-2 parallel worker pool (pipeline.PreverifyBatch) -> Stage-4 check sequence
	preverified, err := pipeline.PreverifyBatch(context.Background(), batchPar, max(2, runtime.GOMAXPROCS(0)), parNode.params)
	if err != nil {
		return 0, "", 0, "", err
	}
	parIdx = uint64(len(specs))
	parErr = "Ok"
	for i, pvd := range preverified {
		code, tx, vErr := runVerifyOne(parNode, pvd.Detailed, pvd.Preverified, nowUnix)
		if vErr != nil {
			return 0, "", 0, "", vErr
		}
		if code != "Ok" {
			parIdx = uint64(i)
			parErr = code
			break
		}
		if err := parNode.mp.AddMomentumTransaction(tx); err != nil {
			return 0, "", 0, "", err
		}
	}

	// Serial path: zero Stage-2 preverification (pv == nil)
	serIdx = uint64(len(specs))
	serErr = "Ok"
	for i, dm := range batchSer {
		code, tx, vErr := runVerifyOne(serNode, dm, nil, nowUnix)
		if vErr != nil {
			return 0, "", 0, "", vErr
		}
		if code != "Ok" {
			serIdx = uint64(i)
			serErr = code
			break
		}
		if err := serNode.mp.AddMomentumTransaction(tx); err != nil {
			return 0, "", 0, "", err
		}
	}

	// Cross-check full 4-stage pipeline.ImportBatch vs pipeline.ImportBatchSerial on all-valid batches!
	if parErr == "Ok" && serErr == "Ok" && len(specs) > 0 {
		pNodeA, err := newSRChainNode(nil, []uint64{1}, 1, nil)
		if err != nil {
			return 0, "", 0, "", err
		}
		defer pNodeA.close()
		pNodeB, err := newSRChainNode(nil, []uint64{1}, 1, nil)
		if err != nil {
			return 0, "", 0, "", err
		}
		defer pNodeB.close()

		bA, err := buildVerifyBatch(pNodeA, specs)
		if err != nil {
			return 0, "", 0, "", err
		}
		bB, err := buildVerifyBatch(pNodeB, specs)
		if err != nil {
			return 0, "", 0, "", err
		}
		resA, errA := pNodeA.pipe.ImportBatch(context.Background(), bA, pipeline.ImportOptions{NowUnix: nowUnix})
		resB, errB := pNodeB.pipe.ImportSerial(context.Background(), bB, pipeline.ImportOptions{NowUnix: nowUnix})
		if errA != nil || errB != nil || resA.Imported != resB.Imported || resA.LastHash != resB.LastHash {
			return 0, "", 0, "", fmt.Errorf("pipeline ImportBatch vs ImportBatchSerial mismatch: par=(%d,%s,%v) ser=(%d,%s,%v)",
				resA.Imported, resA.LastHash, errA, resB.Imported, resB.LastHash, errB)
		}
	}

	return parIdx, parErr, serIdx, serErr, nil
}

// -----------------------------------------------------------------------------
// Minimal SyncPeer Adapter for Real protocol.Downloader Registration
// -----------------------------------------------------------------------------

type srDummySyncPeer struct {
	id p2p.NodeID
}

func (p srDummySyncPeer) ID() p2p.NodeID                               { return p.id }
func (p srDummySyncPeer) Head() (types.Hash, uint64)                   { return types.ZeroHash, 1 }
func (p srDummySyncPeer) RequestHashesFromNumber(uint64, uint64) error { return nil }
func (p srDummySyncPeer) RequestHashes(types.Hash, uint64) error       { return nil }
func (p srDummySyncPeer) RequestBlocks([]types.Hash) error             { return nil }
func (p srDummySyncPeer) Disconnect(p2p.DiscReason)                    {}

// -----------------------------------------------------------------------------
// Live Production SyncReorg Trace Harness (All 20 Commands)
// -----------------------------------------------------------------------------

type srPeerEntry struct {
	id        uint64
	origin    uint64
	firstSeen uint64
	lastSeen  uint64
}

type syncReorgNodeState struct {
	chain      *srChainNode
	quarantine *protocol.PeerQuarantine
	quarOrder  []uint64
	downloader *protocol.Downloader
	connOrder  []uint64

	budgetDebt uint64
	peers      []srPeerEntry
	sideSeq    uint64
}

func newSyncReorgNodeState() (*syncReorgNodeState, error) {
	st := &syncReorgNodeState{}
	if err := st.resetAll(); err != nil {
		return nil, err
	}
	return st, nil
}

func (st *syncReorgNodeState) close() {
	if st.chain != nil {
		st.chain.close()
		st.chain = nil
	}
}

func (st *syncReorgNodeState) resetAll() error {
	st.close()
	clk := common.NewMockClock(time.Unix(int64(srGenesisTs)+1_000_000, 0).UTC())
	st.quarantine = protocol.NewPeerQuarantine(protocol.PeerQuarantineTTL, protocol.PeerQuarantineCap, clk)
	st.quarOrder = nil
	st.connOrder = nil
	st.budgetDebt = 0
	st.peers = nil
	st.sideSeq = 0

	ch, err := newSRChainNode(nil, nil, 0, st.quarantine)
	if err != nil {
		return err
	}
	st.chain = ch
	st.downloader = protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) {
			return st.chain.mp.Hash(), st.chain.mp.Height()
		},
		Quarantine: st.quarantine,
		Clock:      clk,
	})
	return nil
}

func (st *syncReorgNodeState) evalCommand(line string) (string, error) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return "", nil
	}
	toks := strings.Split(trimmed, " ")
	cmd := toks[0]
	args := toks[1:]

	switch cmd {
	case "reset_all":
		if err := st.resetAll(); err != nil {
			return "", err
		}
		return "reset_all ok", nil
	case "verify_item":
		return st.evalVerifyItem(args)
	case "verify_batch":
		return st.evalVerifyBatch(args)
	case "verify_batch_drop":
		return st.evalVerifyBatchDrop(args)
	case "chain_set":
		return st.evalChainSet(args)
	case "chain_state":
		return st.evalChainState()
	case "reorg_import":
		return st.evalReorgImport(args)
	case "quarantine_set":
		return st.evalQuarantineSet(args)
	case "quarantine_check":
		return st.evalQuarantineCheck(args)
	case "connected_set":
		return st.evalConnectedSet(args)
	case "connected_check":
		return st.evalConnectedCheck(args)
	case "budget_set":
		return st.evalBudgetSet(args)
	case "budget_cost":
		return st.evalBudgetCost(args)
	case "budget_refill":
		return st.evalBudgetRefill(args)
	case "budget_charge":
		return st.evalBudgetCharge(args)
	case "peer_clear":
		st.peers = nil
		return "peer_clear count=0", nil
	case "peer_add":
		return st.evalPeerAdd(args)
	case "peer_evict":
		return st.evalPeerEvict(args)
	case "broadcast_fanout":
		return st.evalBroadcastFanout(args)
	case "story":
		return st.evalStory()
	default:
		return "err unknown " + cmd, nil
	}
}

func (st *syncReorgNodeState) evalVerifyItem(args []string) (string, error) {
	if len(args) != 5 {
		return "err verify_item", nil
	}
	sp := srMomItemSpec{
		ctxOK:   srParseBool(args[0]),
		hashOK:  srParseBool(args[1]),
		sigOK:   srParseBool(args[2]),
		powOK:   srParseBool(args[3]),
		stateOK: srParseBool(args[4]),
	}
	_, parErr, _, serErr, err := evalVerifyBatchBoth([]srMomItemSpec{sp})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("verify_item par=%s ser=%s", parErr, serErr), nil
}

func (st *syncReorgNodeState) evalVerifyBatch(args []string) (string, error) {
	if len(args) != 1 {
		return "err verify_batch", nil
	}
	specs, err := srParseMomBatch(args[0])
	if err != nil {
		return "", err
	}
	parIdx, parErr, serIdx, serErr, err := evalVerifyBatchBoth(specs)
	if err != nil {
		return "", err
	}
	eq := parIdx == serIdx && parErr == serErr
	return fmt.Sprintf("verify_batch par_idx=%d par_err=%s ser_idx=%d ser_err=%s eq=%s",
		parIdx, parErr, serIdx, serErr, bendBool(eq)), nil
}

func (st *syncReorgNodeState) evalVerifyBatchDrop(args []string) (string, error) {
	if len(args) != 2 {
		return "err verify_batch_drop", nil
	}
	origID, err := srParseU64(args[0])
	if err != nil {
		return "", err
	}
	specs, err := srParseMomBatch(args[1])
	if err != nil {
		return "", err
	}
	idx, vErr, _, _, err := evalVerifyBatchBoth(specs)
	if err != nil {
		return "", err
	}
	if vErr != "Ok" {
		st.downloader.UnregisterPeer(srNodeID(origID))
		kept := st.connOrder[:0]
		for _, id := range st.connOrder {
			if id != origID {
				kept = append(kept, id)
			}
		}
		st.connOrder = kept
	}
	return fmt.Sprintf("verify_batch_drop idx=%d err=%s connected=%s",
		idx, vErr, srFormatNatCSV(st.connOrder)), nil
}

func (st *syncReorgNodeState) evalChainSet(args []string) (string, error) {
	if len(args) != 3 {
		return "err chain_set", nil
	}
	canon, err := srParseNatCSV(args[0])
	if err != nil {
		return "", err
	}
	mpIDs, err := srParseNatCSV(args[1])
	if err != nil {
		return "", err
	}
	fin, err := srParseU64(args[2])
	if err != nil {
		return "", err
	}

	if st.chain != nil {
		st.chain.close()
	}
	ch, err := newSRChainNode(mpIDs, canon, fin, st.quarantine)
	if err != nil {
		return "", err
	}
	st.chain = ch

	h := ch.mp.Height()
	capDepth := ch.rm.EffectiveMaxReorgDepth(h, fin)
	liveMP := ch.readMempoolIDs()
	return fmt.Sprintf("chain_set height=%d finalized=%d cap=%d mp=%s",
		h, fin, capDepth, srFormatNatCSV(liveMP)), nil
}

func (st *syncReorgNodeState) evalChainState() (string, error) {
	h := st.chain.mp.Height()
	fin := st.chain.mp.FinalizedHeight()
	capDepth := st.chain.rm.EffectiveMaxReorgDepth(h, fin)
	canon, err := st.chain.readCanonicalIDsNewestFirst()
	if err != nil {
		return "", err
	}
	liveMP := st.chain.readMempoolIDs()
	return fmt.Sprintf("chain_state height=%d finalized=%d cap=%d canon=%s mp=%s",
		h, fin, capDepth, srFormatNatCSV(canon), srFormatNatCSV(liveMP)), nil
}

func (st *syncReorgNodeState) evalReorgImport(args []string) (string, error) {
	if len(args) != 3 {
		return "err reorg_import", nil
	}
	forkH, err := srParseU64(args[0])
	if err != nil {
		return "", err
	}
	origID, err := srParseU64(args[1])
	if err != nil {
		return "", err
	}
	sideSpecs, err := srParseSideBatch(args[2])
	if err != nil {
		return "", err
	}

	st.sideSeq++
	originNID := srNodeID(origID)

	var statusStr string
	if len(sideSpecs) == 0 {
		// Empty batch: evaluate exact depth vs inconclusive checks via ReorgManager.
		h := st.chain.mp.Height()
		fin := st.chain.mp.FinalizedHeight()
		capDepth := st.chain.rm.EffectiveMaxReorgDepth(h, fin)
		if forkH > h || (h-forkH) > capDepth {
			statusStr = "ErrMisplaced"
		} else {
			statusStr = "ErrInconclusive"
		}
	} else {
		batch, err := st.chain.buildSideChain(forkH, sideSpecs, st.sideSeq)
		if err != nil {
			return "", err
		}
		_, applyErr := st.chain.rm.ApplyBatch(context.Background(), originNID, batch)
		switch {
		case applyErr == nil:
			statusStr = "Ok"
		case errors.Is(applyErr, protocol.ErrBatchMisplaced):
			statusStr = "ErrMisplaced"
		case errors.Is(applyErr, protocol.ErrBatchInconclusive):
			statusStr = "ErrInconclusive"
		case errors.Is(applyErr, storage.ErrBelowFinalizedHeight):
			statusStr = "ErrBelowFinalized"
		default:
			if scr, ok := protocol.IsSideChainRejected(applyErr); ok {
				if scr.OriginPeer != originNID || !st.quarantine.IsQuarantined(originNID) {
					return "", fmt.Errorf("SideChainRejected origin quarantine mismatch for peer %d", origID)
				}
				statusStr = fmt.Sprintf("ErrSideInvalid(%d)", origID)
				// Prepend origin peer matching model.bend quarantine_add_origin (peer <> qs).
				st.quarOrder = append([]uint64{origID}, st.quarOrder...)
			} else {
				return "", fmt.Errorf("unexpected ReorgManager.ApplyBatch error: %w", applyErr)
			}
		}
	}

	h := st.chain.mp.Height()
	canon, err := st.chain.readCanonicalIDsNewestFirst()
	if err != nil {
		return "", err
	}
	liveMP := st.chain.readMempoolIDs()
	return fmt.Sprintf("reorg_import status=%s height=%d canon=%s mp=%s quarantined=%s",
		statusStr, h, srFormatNatCSV(canon), srFormatNatCSV(liveMP), srFormatNatCSV(st.quarOrder)), nil
}

func (st *syncReorgNodeState) evalQuarantineSet(args []string) (string, error) {
	if len(args) != 1 {
		return "err quarantine_set", nil
	}
	ids, err := srParseNatCSV(args[0])
	if err != nil {
		return "", err
	}
	clk := common.NewMockClock(time.Unix(int64(srGenesisTs)+1_000_000, 0).UTC())
	st.quarantine = protocol.NewPeerQuarantine(protocol.PeerQuarantineTTL, protocol.PeerQuarantineCap, clk)
	st.quarOrder = append([]uint64(nil), ids...)
	for _, id := range ids {
		st.quarantine.Quarantine(srNodeID(id), "seed")
	}
	// Re-bind ReorgManager's quarantine reference if chain exists.
	if st.chain != nil {
		rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
			MomentumPool: st.chain.mp,
			NomStore:     st.chain.nomStore,
			AccountPool:  st.chain.ap,
			MomentumVM:   st.chain.mvm,
			Pipeline:     st.chain.pipe,
			Quarantine:   st.quarantine,
			Params:       st.chain.params,
			Clock:        st.chain.clock,

			SealVerifier: nopSealVerifier{},
		})
		if err != nil {
			return "", err
		}
		st.chain.rm = rm
	}
	return fmt.Sprintf("quarantine_set qs=%s", srFormatNatCSV(st.quarOrder)), nil
}

func (st *syncReorgNodeState) evalQuarantineCheck(args []string) (string, error) {
	if len(args) != 1 {
		return "err quarantine_check", nil
	}
	id, err := srParseU64(args[0])
	if err != nil {
		return "", err
	}
	mem := st.quarantine.IsQuarantined(srNodeID(id))
	return fmt.Sprintf("quarantine_check peer=%d mem=%s", id, bendBool(mem)), nil
}

func (st *syncReorgNodeState) evalConnectedSet(args []string) (string, error) {
	if len(args) != 1 {
		return "err connected_set", nil
	}
	ids, err := srParseNatCSV(args[0])
	if err != nil {
		return "", err
	}
	clk := common.NewMockClock(time.Unix(int64(srGenesisTs)+1_000_000, 0).UTC())
	st.downloader = protocol.NewDownloader(protocol.DownloaderConfig{
		CurrentHead: func() (types.Hash, uint64) {
			return st.chain.mp.Hash(), st.chain.mp.Height()
		},
		Quarantine: st.quarantine,
		Clock:      clk,
	})
	st.connOrder = append([]uint64(nil), ids...)
	for _, id := range ids {
		st.downloader.RegisterPeer(srDummySyncPeer{id: srNodeID(id)})
	}
	return fmt.Sprintf("connected_set cs=%s", srFormatNatCSV(st.connOrder)), nil
}

func (st *syncReorgNodeState) evalConnectedCheck(args []string) (string, error) {
	if len(args) != 1 {
		return "err connected_check", nil
	}
	id, err := srParseU64(args[0])
	if err != nil {
		return "", err
	}
	mem := false
	for _, cid := range st.connOrder {
		if cid == id {
			mem = true
			break
		}
	}
	return fmt.Sprintf("connected_check peer=%d mem=%s", id, bendBool(mem)), nil
}

// srChargeBudgetViaProduction drives REAL protocol.RequestBudget.ChargeGetBlocks so
// LookupMissPenalty / LookupMissExtraCost (8x miss penalty) are ALWAYS executed directly!
func srChargeBudgetViaProduction(rb *protocol.RequestBudget, baseCost, misses uint64) error {
	switch {
	case baseCost >= 1:
		// ChargeGetBlocks computes: 1 + uniqueCount + LookupMissExtraCost*misses.
		// With uniqueCount = (baseCost - 1) + misses:
		//   1 + (baseCost - 1 + misses) + 7*misses = baseCost + 8*misses!
		return rb.ChargeGetBlocks((baseCost-1)+misses, misses, 0)
	case misses >= 1:
		// With uniqueCount = misses - 1:
		//   1 + (misses - 1) + 7*misses = 8*misses!
		return rb.ChargeGetBlocks(misses-1, misses, 0)
	default:
		return rb.Charge(0, 0)
	}
}

func (st *syncReorgNodeState) evalBudgetSet(args []string) (string, error) {
	if len(args) != 1 {
		return "err budget_set", nil
	}
	d, err := srParseU64(args[0])
	if err != nil {
		return "", err
	}
	st.budgetDebt = d
	return fmt.Sprintf("budget_set debt=%d", st.budgetDebt), nil
}

func (st *syncReorgNodeState) evalBudgetCost(args []string) (string, error) {
	if len(args) != 2 {
		return "err budget_cost", nil
	}
	base, err := srParseU64(args[0])
	if err != nil {
		return "", err
	}
	misses, err := srParseU64(args[1])
	if err != nil {
		return "", err
	}
	clk := common.NewMockClock(time.Unix(int64(srGenesisTs), 0).UTC())
	const capVal = uint64(1_000_000_000)
	rb := protocol.NewRequestBudget(protocol.BudgetConfig{
		LookupRatePerSec: 1,
		LookupBurst:      capVal,
		LookupMaxDebt:    capVal,
		Clock:            clk,
	})
	before := rb.Snapshot().LookupTokens
	if err := srChargeBudgetViaProduction(rb, base, misses); err != nil {
		return "", err
	}
	after := rb.Snapshot().LookupTokens
	cost := uint64(before - after)
	return fmt.Sprintf("budget_cost cost=%d", cost), nil
}

func (st *syncReorgNodeState) evalBudgetRefill(args []string) (string, error) {
	if len(args) != 2 {
		return "err budget_refill", nil
	}
	elapsed, err := srParseU64(args[0])
	if err != nil {
		return "", err
	}
	rate, err := srParseU64(args[1])
	if err != nil {
		return "", err
	}
	if rate == 0 || elapsed == 0 || st.budgetDebt == 0 {
		return fmt.Sprintf("budget_refill debt=%d", st.budgetDebt), nil
	}
	clk := common.NewMockClock(time.Unix(int64(srGenesisTs), 0).UTC())
	maxDebt := st.budgetDebt + 1
	rb := protocol.NewRequestBudget(protocol.BudgetConfig{
		LookupRatePerSec: rate,
		LookupBurst:      1,
		LookupMaxDebt:    maxDebt,
		Clock:            clk,
	})
	// Set tokens = -int64(st.budgetDebt) via real RequestBudget.Charge.
	if err := rb.Charge(1+st.budgetDebt, 0); err != nil {
		return "", err
	}
	clk.Advance(time.Duration(elapsed) * time.Second)
	toks := rb.Snapshot().LookupTokens
	if toks >= 0 {
		st.budgetDebt = 0
	} else {
		st.budgetDebt = uint64(-toks)
	}
	return fmt.Sprintf("budget_refill debt=%d", st.budgetDebt), nil
}

func (st *syncReorgNodeState) evalBudgetCharge(args []string) (string, error) {
	if len(args) != 3 {
		return "err budget_charge", nil
	}
	base, err := srParseU64(args[0])
	if err != nil {
		return "", err
	}
	misses, err := srParseU64(args[1])
	if err != nil {
		return "", err
	}
	burst, err := srParseU64(args[2])
	if err != nil {
		return "", err
	}

	clk := common.NewMockClock(time.Unix(int64(srGenesisTs), 0).UTC())
	if burst == 0 {
		// burst == 0: use LookupBurst=1, LookupMaxDebt=1, pre-charge 1+debt; tokens=-1 at debt=0.
		rb := protocol.NewRequestBudget(protocol.BudgetConfig{
			LookupRatePerSec: 1,
			LookupBurst:      1,
			LookupMaxDebt:    1,
			Clock:            clk,
		})
		_ = rb.Charge(2, 0) // tokens = -1
		cErr := srChargeBudgetViaProduction(rb, base, misses)
		allowed := cErr == nil && st.budgetDebt == 0
		st.budgetDebt = 0
		return fmt.Sprintf("budget_charge allowed=%s debt=%d", bendBool(allowed), st.budgetDebt), nil
	}

	maxDebt := burst
	if st.budgetDebt > maxDebt {
		// Already above burst -> any charge exceeds burst and clamps to burst.
		st.budgetDebt = burst
		return fmt.Sprintf("budget_charge allowed=False debt=%d", burst), nil
	}
	rb := protocol.NewRequestBudget(protocol.BudgetConfig{
		LookupRatePerSec: 1,
		LookupBurst:      1,
		LookupMaxDebt:    maxDebt,
		Clock:            clk,
	})
	// Position real token bucket at tokens = -int64(st.budgetDebt) (debt = st.budgetDebt).
	if err := rb.Charge(1+st.budgetDebt, 0); err != nil {
		return "", err
	}
	cErr := srChargeBudgetViaProduction(rb, base, misses)
	snap := rb.Snapshot()
	allowed := cErr == nil
	if snap.LookupTokens >= 0 {
		st.budgetDebt = 0
	} else {
		st.budgetDebt = uint64(-snap.LookupTokens)
	}
	return fmt.Sprintf("budget_charge allowed=%s debt=%d", bendBool(allowed), st.budgetDebt), nil
}

func (st *syncReorgNodeState) evalPeerAdd(args []string) (string, error) {
	if len(args) != 4 {
		return "err peer_add", nil
	}
	id, err := srParseU64(args[0])
	if err != nil {
		return "", err
	}
	orig, err := srParseU64(args[1])
	if err != nil {
		return "", err
	}
	fs, err := srParseU64(args[2])
	if err != nil {
		return "", err
	}
	ls, err := srParseU64(args[3])
	if err != nil {
		return "", err
	}
	st.peers = append(st.peers, srPeerEntry{
		id:        id,
		origin:    orig,
		firstSeen: fs,
		lastSeen:  ls,
	})
	return fmt.Sprintf("peer_add count=%d", len(st.peers)), nil
}

// srMapPeerTime maps logical (t, estAge) strictly monotonically into Unix seconds so that
// real libp2p.PeerDB's 24h (86400s) tenure threshold holds iff (now - firstSeen) < estAge.
func srMapPeerTime(t uint64, estAge uint64, isNow bool) time.Time {
	if estAge == 0 {
		sec := srPeerDBBaseSec + int64(t)
		if isNow {
			sec += srTenureSec
		}
		return time.Unix(sec, 0).UTC()
	}
	// Exact floor scaling: for all 1 <= estAge <= 86400, f(x+estAge) - f(x) == 86400
	// identically and f is strictly increasing!
	scaled := (int64(t) * srTenureSec) / int64(estAge)
	return time.Unix(srPeerDBBaseSec+scaled, 0).UTC()
}

func (st *syncReorgNodeState) evalPeerEvict(args []string) (string, error) {
	if len(args) != 2 {
		return "err peer_evict", nil
	}
	nowVal, err := srParseU64(args[0])
	if err != nil {
		return "", err
	}
	estAge, err := srParseU64(args[1])
	if err != nil {
		return "", err
	}
	if len(st.peers) == 0 {
		return "peer_evict empty", nil
	}

	nowTime := srMapPeerTime(nowVal, estAge, true)
	clk := common.NewMockClock(nowTime)
	db, err := libp2p.NewPeerDB(libp2p.PeerDBConfig{
		Clock:      clk,
		MaxRecords: max(len(st.peers)+2, 16),
	})
	if err != nil {
		return "", err
	}
	defer db.Close()

	byID := make(map[uint64]srPeerEntry, len(st.peers))
	for _, p := range st.peers {
		pid := srPeerID(p.id)
		byID[p.id] = p
		fsTime := srMapPeerTime(p.firstSeen, estAge, false)
		lsTime := srMapPeerTime(p.lastSeen, estAge, false)
		addr := fmt.Sprintf("/ip4/198.%d.0.1/tcp/35995", (p.origin%250)+1)
		if _, _, err := db.UpsertAt(pid, []string{addr}, srOriginString(p.origin), fsTime, lsTime); err != nil {
			return "", err
		}
	}

	victimPID, ok := db.SelectEvictionVictim(nowTime)
	if !ok {
		return "peer_evict empty", nil
	}
	srKeyMu.RLock()
	vid := srPeerIDToUint[victimPID]
	srKeyMu.RUnlock()

	victimRec := byID[vid]
	isNewcomer := nowVal < victimRec.firstSeen+estAge
	_ = db.Delete(victimPID)

	kept := st.peers[:0]
	for _, p := range st.peers {
		if p.id != vid {
			kept = append(kept, p)
		}
	}
	st.peers = kept

	return fmt.Sprintf("peer_evict victim_id=%d victim_origin=%d newcomer=%s remaining=%d",
		vid, victimRec.origin, bendBool(isNewcomer), len(st.peers)), nil
}

func (st *syncReorgNodeState) evalBroadcastFanout(args []string) (string, error) {
	if len(args) != 1 {
		return "err broadcast_fanout", nil
	}
	n, err := srParseU64(args[0])
	if err != nil {
		return "", err
	}
	full := protocol.MomentumBroadcastFanout(int(n))
	return fmt.Sprintf("broadcast_fanout n=%d full=%d isqrt=%d", n, full, srIsqrt(n)), nil
}

func (st *syncReorgNodeState) evalStory() (string, error) {
	sub, err := newSyncReorgNodeState()
	if err != nil {
		return "", err
	}
	defer sub.close()

	steps := []struct {
		cmd  string
		want string
	}{
		{"verify_batch 1,1,1,1,1;0,0,1,1,1", "verify_batch par_idx=1 par_err=ErrContext ser_idx=1 ser_err=ErrContext eq=True"},
		{"connected_set 5,7,9", "connected_set cs=5,7,9"},
		{"verify_batch_drop 7 1,1,1,1,1;0,0,1,1,1", "verify_batch_drop idx=1 err=ErrContext connected=5,9"},
		{"quarantine_set 3", "quarantine_set qs=3"},
		{"chain_set 2,1 10,20 1", "chain_set height=2 finalized=1 cap=1 mp=10,20"},
		{"reorg_import 1 7 3,1,10", "reorg_import status=ErrInconclusive height=2 canon=2,1 mp=10,20 quarantined=3"},
		{"reorg_import 1 7 3,1,10;4,0,20", "reorg_import status=ErrSideInvalid(7) height=2 canon=2,1 mp=10,20 quarantined=7,3"},
		{"reorg_import 1 8 3,1,10;4,1,30", "reorg_import status=Ok height=3 canon=4,3,1 mp=20 quarantined=7,3"},
		{"quarantine_check 7", "quarantine_check peer=7 mem=True"},
		{"quarantine_check 8", "quarantine_check peer=8 mem=False"},
		{"budget_set 0", "budget_set debt=0"},
		{"budget_charge 2 3 30", "budget_charge allowed=True debt=26"},
		{"budget_charge 1 1 30", "budget_charge allowed=False debt=30"},
		{"peer_clear", "peer_clear count=0"},
		{"peer_add 1 1 0 2", "peer_add count=1"},
		{"peer_add 2 2 10 12", "peer_add count=2"},
		{"peer_add 3 3 14 15", "peer_add count=3"},
		{"peer_evict 16 8", "peer_evict victim_id=3 victim_origin=3 newcomer=True remaining=2"},
		{"peer_clear", "peer_clear count=0"},
		{"peer_add 4 1 0 12", "peer_add count=1"},
		{"peer_add 5 2 0 10", "peer_add count=2"},
		{"peer_add 6 2 0 5", "peer_add count=3"},
		{"peer_evict 16 8", "peer_evict victim_id=6 victim_origin=2 newcomer=False remaining=2"},
	}

	for _, tc := range steps {
		got, err := sub.evalCommand(tc.cmd)
		if err != nil {
			return "", err
		}
		if got != tc.want {
			return "story ok=False", nil
		}
	}
	return "story ok=True", nil
}

// -----------------------------------------------------------------------------
// Scenario Runner, Written Scenarios & Seeded Random Generator
// -----------------------------------------------------------------------------

type syncReorgScenario struct {
	name  string
	lines []string
}

func runSyncReorgScenarios(t *testing.T, runner *bendRunner, scenarios []syncReorgScenario) (totalSteps int, different int) {
	t.Helper()

	type batchEntry struct {
		scenario syncReorgScenario
		startIdx int
	}

	var batchLines []string
	var entries []batchEntry

	flush := func() {
		if len(batchLines) == 0 {
			return
		}
		modelLines, err := runner.runSyncReorgTraceBatch(batchLines)
		if err != nil {
			emitUnreadable(t, entries[0].scenario.name, err.Error())
			batchLines = nil
			entries = nil
			return
		}

		node, err := newSyncReorgNodeState()
		if err != nil {
			emitUnreadable(t, entries[0].scenario.name, err.Error())
			batchLines = nil
			entries = nil
			return
		}
		defer node.close()

		for _, ent := range entries {
			if _, err := node.evalCommand("reset_all"); err != nil {
				emitUnreadable(t, ent.scenario.name, err.Error())
				continue
			}
			for i, cmdLine := range ent.scenario.lines {
				totalSteps++
				modelLine := modelLines[ent.startIdx+1+i]
				nodeLine, err := node.evalCommand(cmdLine)
				if err != nil {
					emitUnreadable(t, ent.scenario.name, fmt.Sprintf("step %d (%s): %v", i, cmdLine, err))
					break
				}
				if nodeLine != modelLine {
					different++
					emitDiff(t, fmt.Sprintf("%s[%d] (%s)", ent.scenario.name, i, cmdLine), nodeLine, modelLine)
					break
				}
			}
		}

		batchLines = nil
		entries = nil
	}

	for _, sc := range scenarios {
		needed := 1 + len(sc.lines)
		if len(batchLines) > 0 && len(batchLines)+needed > srMaxBatchLines {
			flush()
		}
		entries = append(entries, batchEntry{scenario: sc, startIdx: len(batchLines)})
		batchLines = append(batchLines, "reset_all")
		batchLines = append(batchLines, sc.lines...)
	}
	flush()
	return totalSteps, different
}

// buildDepth32CSV builds "32,31,...,1" and a 32-block valid side chain for testing >30 rollback refusal.
func buildDepth31RefusalCommands() []string {
	canonParts := make([]string, 32)
	for i := 0; i < 32; i++ {
		canonParts[i] = strconv.Itoa(32 - i)
	}
	sideParts := make([]string, 32)
	for i := 0; i < 32; i++ {
		sideParts[i] = fmt.Sprintf("%d,1,0", 101+i)
	}
	return []string{
		fmt.Sprintf("chain_set %s - 1", strings.Join(canonParts, ",")),
		"chain_state",
		// fork_h=1, frontier=32 -> depth=31 > 30, tail=33 > 32: MUST return ErrMisplaced!
		// Directly triggers Go -overlay fault `reorg-allows-depth-above-30`!
		fmt.Sprintf("reorg_import 1 9 %s", strings.Join(sideParts, ";")),
		"chain_state",
	}
}

// syncReorgWrittenScenarios covers all 18 laws and directly triggers ALL 4
// sync_reorg Go -overlay faults at BEND_RANDOM=0.
func syncReorgWrittenScenarios() []syncReorgScenario {
	return []syncReorgScenario{
		{
			name: "written-stage2-parallel-vs-serial-precedence",
			lines: []string{
				// All 6 error precedence tiers: Context > Hash > Sig > PoW > State > Ok
				"verify_item 0 0 0 0 0",
				"verify_item 0 1 1 1 1",
				"verify_item 1 0 0 0 0",
				"verify_item 1 1 0 0 0",
				"verify_item 1 1 1 0 0",
				"verify_item 1 1 1 1 0",
				"verify_item 1 1 1 1 1",
				// Multi-item batches + exact session origin drop on rejection
				"verify_batch -",
				"verify_batch 1,1,1,1,1;1,1,1,1,1",
				"verify_batch 1,1,1,1,1;0,0,0,0,0;1,1,1,1,1",
				"verify_batch 1,1,1,1,1;1,1,1,0,0",
				"connected_set 10,20,30",
				"verify_batch_drop 20 1,1,1,1,1;1,1,1,1,1",
				"connected_check 20",
				"verify_batch_drop 20 1,1,1,1,1;1,0,1,1,1",
				"connected_check 20",
				"connected_check 10",
				"connected_check 30",
			},
		},
		{
			name:  "written-reorg-depth-above-30-refused",
			lines: buildDepth31RefusalCommands(),
		},
		{
			name: "written-reorg-strict-gt-rollback-restore-and-quarantine",
			lines: []string{
				"quarantine_set 3",
				"chain_set 3,2,1 10,20,30 1",
				"chain_state",
				// Equal-height side chain (fork=2, depth=1, tail=3 == frontier=3) -> ErrInconclusive!
				// Directly triggers Go -overlay fault `reorg-allows-equal-height`!
				"reorg_import 2 7 31,1,10",
				// Shorter side chain (fork=1, depth=2, tail=2 < frontier=3) -> ErrInconclusive!
				"reorg_import 1 7 21,1,10",
				// Failed mid-batch longer side chain (fork=1, depth=2, tail=4 > 3):
				// block 1 confirms tx 10, block 2 invalid -> restores canonical 3,2,1 AND mempool 10,20,30
				// AND quarantines ONLY origin peer 7!
				"reorg_import 1 7 22,1,10;23,1,20;24,0,30",
				"quarantine_check 7",
				"quarantine_check 8",
				// Valid longer side chain from innocent peer 8 commits and advances height to 4!
				"reorg_import 1 8 41,1,10;42,1,0;43,1,20",
				"chain_state",
				"quarantine_check 8",
				// FinalityWatermark clamping: frontier=6, finalized=4 -> cap=2!
				"chain_set 6,5,4,3,2,1 50,60 4",
				// Depth 3 > cap 2 -> ErrMisplaced!
				"reorg_import 3 11 71,1,50;72,1,0;73,1,0;74,1,0",
				// Depth 2 == cap 2, tail=7 > 6 -> Ok!
				"reorg_import 4 12 81,1,50;82,1,0;83,1,0",
				"chain_state",
			},
		},
		{
			name: "written-request-budget-8x-miss-penalty-and-refill",
			lines: []string{
				// Directly triggers Go -overlay fault `budget-drops-8x-miss-penalty`!
				"budget_cost 1 0",
				"budget_cost 1 1",
				"budget_cost 2 3",
				"budget_cost 0 4",
				"budget_set 0",
				"budget_charge 2 3 30",
				"budget_refill 2 5",
				"budget_charge 1 2 30",
				"budget_refill 100 10",
				"budget_charge 5 0 30",
				"budget_charge 1 4 30",
			},
		},
		{
			name: "written-peerdb-two-tier-eviction-fanout-and-story",
			lines: []string{
				// Tier 1: Mix of established (>=24h) and newcomers (<24h) -> evicts youngest newcomer (id=3)!
				// Directly triggers Go -overlay fault `peerdb-evicts-established-before-newcomer`!
				"peer_clear",
				"peer_add 1 1 0 1",
				"peer_add 2 1 0 2",
				"peer_add 3 2 14 15",
				"peer_add 4 3 10 12",
				"peer_evict 16 8",
				// Still one newcomer (id=4) left -> must evict id=4 before established origin-1 peers!
				"peer_evict 16 8",
				// Now all remaining are established -> origin 1 has count=2, oldest lastSeen is id=1!
				"peer_add 5 4 0 0",
				"peer_evict 16 8",
				// Exact 24h boundary: est_age=86400, now=100000 -> first=13600 (age=86400, established) vs first=13601 (age=86399, newcomer)!
				"peer_clear",
				"peer_add 10 1 13600 13600",
				"peer_add 11 2 13601 99999",
				"peer_evict 100000 86400",
				// Broadcast fanout min(N, 10 + floor(sqrt(N - 10)))
				"broadcast_fanout 0",
				"broadcast_fanout 1",
				"broadcast_fanout 10",
				"broadcast_fanout 11",
				"broadcast_fanout 14",
				"broadcast_fanout 26",
				"broadcast_fanout 60",
				"broadcast_fanout 110",
				"story",
			},
		},
	}
}

func buildSyncReorgRandomScenario(rng *rand.Rand, idx int) syncReorgScenario {
	var lines []string
	// 1. Random Stage-2 verify_item + verify_batch + drop
	c := rng.Intn(2)
	h := rng.Intn(2)
	s := rng.Intn(2)
	p := rng.Intn(2)
	st := rng.Intn(2)
	lines = append(lines, fmt.Sprintf("verify_item %d %d %d %d %d", c, h, s, p, st))

	bLen := 1 + rng.Intn(3)
	items := make([]string, bLen)
	for i := 0; i < bLen; i++ {
		if rng.Intn(3) != 0 {
			items[i] = "1,1,1,1,1"
		} else {
			items[i] = fmt.Sprintf("%d,%d,%d,%d,%d", rng.Intn(2), rng.Intn(2), rng.Intn(2), rng.Intn(2), rng.Intn(2))
		}
	}
	lines = append(lines, "connected_set 1,2,3")
	lines = append(lines, fmt.Sprintf("verify_batch_drop %d %s", 1+rng.Intn(3), strings.Join(items, ";")))

	// 2. Random reorg scenario with frontier in [2..5], finalized in [1..frontier-1]
	frontier := 2 + rng.Intn(4)
	canonParts := make([]string, frontier)
	for i := 0; i < frontier; i++ {
		canonParts[i] = strconv.Itoa(frontier - i)
	}
	fin := 1 + rng.Intn(frontier-1)
	lines = append(lines, fmt.Sprintf("chain_set %s 10,20 %d", strings.Join(canonParts, ","), fin))

	forkH := 1 + rng.Intn(frontier-1) // always < frontier so mid-batch failures test atomic reorg!
	sideLen := 1 + rng.Intn(frontier-forkH+2)
	sideParts := make([]string, sideLen)
	for i := 0; i < sideLen; i++ {
		valid := 1
		if i == sideLen-1 && rng.Intn(2) == 0 {
			valid = 0
		}
		txC := 0
		if i == 0 {
			txC = 10
		} else if i == 1 {
			txC = 20
		}
		sideParts[i] = fmt.Sprintf("%d,%d,%d", 50+i+idx*10, valid, txC)
	}
	origPeer := 4 + rng.Intn(4)
	lines = append(lines, fmt.Sprintf("reorg_import %d %d %s", forkH, origPeer, strings.Join(sideParts, ";")))
	lines = append(lines, fmt.Sprintf("quarantine_check %d", origPeer))

	// 3. Random RequestBudget sequence
	burst := 20 + rng.Intn(40)
	lines = append(lines, fmt.Sprintf("budget_set %d", rng.Intn(10)))
	lines = append(lines, fmt.Sprintf("budget_cost %d %d", 1+rng.Intn(5), rng.Intn(4)))
	lines = append(lines, fmt.Sprintf("budget_charge %d %d %d", 1+rng.Intn(4), rng.Intn(4), burst))
	lines = append(lines, fmt.Sprintf("budget_refill %d %d", 1+rng.Intn(4), 1+rng.Intn(6)))
	lines = append(lines, fmt.Sprintf("budget_charge %d %d %d", 1+rng.Intn(4), rng.Intn(5), burst))

	// 4. Random PeerDB eviction with distinct firstSeen/lastSeen (no ambiguous tie-breaks)
	lines = append(lines, "peer_clear")
	estAge := 8
	nowVal := 30
	numPeers := 3 + rng.Intn(3)
	for j := 0; j < numPeers; j++ {
		pid := j + 1
		orig := 1 + rng.Intn(2)
		var fs int
		if j < 2 {
			// Established peers with distinct lastSeen
			fs = 1 + j*2
		} else if rng.Intn(2) == 0 {
			// Newcomer with unique firstSeen > nowVal - estAge
			fs = nowVal - estAge + 1 + j
		} else {
			fs = 1 + j*2
		}
		ls := fs + 1 + (numPeers-j)*2
		lines = append(lines, fmt.Sprintf("peer_add %d %d %d %d", pid, orig, fs, ls))
	}
	lines = append(lines, fmt.Sprintf("peer_evict %d %d", nowVal, estAge))
	lines = append(lines, fmt.Sprintf("broadcast_fanout %d", rng.Intn(120)))

	return syncReorgScenario{
		name:  fmt.Sprintf("random-%03d", idx),
		lines: lines,
	}
}

// TestBendSyncReorg runs Phase 6 Steps 4 & 5 differential verification against
// test/bend/sync_reorg/trace.bend using real production pipeline, ReorgManager,
// PeerQuarantine, Downloader, RequestBudget, PeerDB, and MomentumBroadcastFanout.
func TestBendSyncReorg(t *testing.T) {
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
	seed, err := parseEnvInt64("BEND_SEED", 20260408)
	if err != nil {
		emitUnreadable(t, "setup", fmt.Sprintf("invalid BEND_SEED: %v", err))
		return
	}

	scenarios := syncReorgWrittenScenarios()
	rng := rand.New(rand.NewSource(seed))
	for i := 0; i < randomCount; i++ {
		scenarios = append(scenarios, buildSyncReorgRandomScenario(rng, i))
	}

	steps, diff := runSyncReorgScenarios(t, runner, scenarios)
	t.Logf("sync_reorg: scenarios=%d steps=%d different=%d (mode=%s random=%d seed=%d)",
		len(scenarios), steps, diff, runner.mode, randomCount, seed)
}

// -----------------------------------------------------------------------------
// Step 6: Sharded Deterministic Exhaustive Enumeration
// -----------------------------------------------------------------------------

type srExState struct {
	seq int
}

type srExAction struct {
	name  string
	build func(st srExState) ([]string, srExState)
}

func srExhaustiveAlphabet() []srExAction {
	return []srExAction{
		{
			name: "stage2_precedence_and_drop",
			build: func(st srExState) ([]string, srExState) {
				st.seq++
				lines := []string{
					"verify_item 0 0 1 1 1",
					"verify_item 1 1 1 0 0",
					"connected_set 1,2,3",
					"verify_batch_drop 2 1,1,1,1,1;1,0,1,1,1",
					"connected_check 2",
				}
				return lines, st
			},
		},
		{
			name: "reorg_equal_and_midfail_restore",
			build: func(st srExState) ([]string, srExState) {
				st.seq++
				b := 20 + st.seq*10
				lines := []string{
					"chain_set 2,1 10,20 1",
					fmt.Sprintf("reorg_import 1 7 %d,1,10", b),
					fmt.Sprintf("reorg_import 1 7 %d,1,10;%d,0,20", b+1, b+2),
					"quarantine_check 7",
					"chain_state",
				}
				return lines, st
			},
		},
		{
			name: "reorg_watermark_and_commit",
			build: func(st srExState) ([]string, srExState) {
				st.seq++
				b := 60 + st.seq*10
				lines := []string{
					"chain_set 4,3,2,1 10,20 3",
					fmt.Sprintf("reorg_import 2 9 %d,1,10;%d,1,0;%d,1,0", b, b+1, b+2),
					fmt.Sprintf("reorg_import 3 8 %d,1,10;%d,1,0", b+3, b+4),
					"chain_state",
				}
				return lines, st
			},
		},
		{
			name: "budget_8x_miss_refill_burst",
			build: func(st srExState) ([]string, srExState) {
				st.seq++
				lines := []string{
					"budget_set 0",
					"budget_cost 2 3",
					"budget_charge 2 3 30",
					"budget_refill 1 6",
					"budget_charge 1 2 30",
				}
				return lines, st
			},
		},
		{
			name: "peerdb_two_tier_and_fanout",
			build: func(st srExState) ([]string, srExState) {
				st.seq++
				lines := []string{
					"peer_clear",
					"peer_add 1 1 0 2",
					"peer_add 2 1 0 5",
					"peer_add 3 2 14 15",
					"peer_evict 16 8",
					"peer_evict 16 8",
					"broadcast_fanout 60",
				}
				return lines, st
			},
		},
	}
}

func buildSyncReorgExhaustiveShard(alphabet []srExAction, depth, totalShards, shard int) ([]syncReorgScenario, string) {
	var scenarios []syncReorgScenario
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
			st := srExState{}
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
			scenarios = append(scenarios, syncReorgScenario{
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

// TestBendSyncReorgExhaustive runs Step 6 sharded exhaustive sequence comparison
// up to BEND_DEPTH across BEND_SHARDS shards, emitting the exact summary line
// validated by test/bend/summary.py. Returns cleanly without skipping when
// BEND_DEPTH is unset or 0.
func TestBendSyncReorgExhaustive(t *testing.T) {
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

	alphabet := srExhaustiveAlphabet()
	scenarios, namesDigest := buildSyncReorgExhaustiveShard(alphabet, depth, totalShards, shard)
	steps, diff := runSyncReorgScenarios(t, runner, scenarios)

	fmt.Printf("exhaustive: test=%s shard=%d/%d depth=%d steps=%d compared=%d names=%s different=%d\n",
		t.Name(), shard, totalShards, depth, steps, len(scenarios), namesDigest, diff)
}

// nopSealVerifier is a test-only engine.SealVerifier that accepts any producer
// seal for synthetic fixtures not produced by an elected pillar, while still
// enforcing momentum hash and Ed25519 signature verification in MomentumVM.
type nopSealVerifier struct{}

func (nopSealVerifier) VerifySeal(_ *chain.MomentumStore, _ *nom.Momentum) error { return nil }
func (nopSealVerifier) MaxReorgDepth(frontier, finalized uint64) uint64 {
	return engine.EffectiveMaxReorgDepth(frontier, finalized)
}
