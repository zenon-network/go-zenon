package protocol_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"sync/atomic"
	"testing"

	"github.com/zenon-network/go-zenon/internal/chain"
	"github.com/zenon-network/go-zenon/internal/common"
	"github.com/zenon-network/go-zenon/internal/nom"
	"github.com/zenon-network/go-zenon/internal/protocol"
	"github.com/zenon-network/go-zenon/internal/storage"
	"github.com/zenon-network/go-zenon/internal/types"
	"github.com/zenon-network/go-zenon/internal/vm/contracts/token"
	"github.com/zenon-network/go-zenon/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon/internal/vm/verifier"
	"github.com/zenon-network/go-zenon/internal/vm/vmerr"
)

// armedFaultEngine fails reads (Get, GetPrefixed, snapshot reads and
// iterators) across both engines while armed, and never faults writes. When
// onlySuffix is set, only reads whose key ends with that suffix fault — this
// targets a single contract-record read (e.g. the token info read during
// ReceiveBlock) instead of every read on the import path. faults counts how
// many read faults were actually injected, so a test can prove its fault
// fired.
type armedFaultEngine struct {
	storage.KVEngine
	armed      atomic.Bool
	faultErr   error
	onlySuffix []byte
	faults     atomic.Int32
}

func (e *armedFaultEngine) match(key []byte) bool {
	return e.armed.Load() && (e.onlySuffix == nil || bytes.HasSuffix(key, e.onlySuffix))
}

func (e *armedFaultEngine) Get(key []byte) ([]byte, io.Closer, error) {
	if e.match(key) {
		e.faults.Add(1)
		return nil, nil, e.faultErr
	}
	return e.KVEngine.Get(key)
}

func (e *armedFaultEngine) GetPrefixed(prefix byte, key []byte) ([]byte, io.Closer, error) {
	full := append([]byte{prefix}, key...)
	if e.match(full) {
		e.faults.Add(1)
		return nil, nil, e.faultErr
	}
	if inner, ok := e.KVEngine.(storage.PrefixedKVReader); ok {
		return inner.GetPrefixed(prefix, key)
	}
	return e.KVEngine.Get(full)
}

func (e *armedFaultEngine) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	// A selective (onlySuffix) fault targets one record read and leaves
	// iterators alone, so the import path can still reach the receive that
	// performs the faulted read.
	if e.armed.Load() && e.onlySuffix == nil {
		return nil, e.faultErr
	}
	return e.KVEngine.NewIter(lower, upper)
}

func (e *armedFaultEngine) NewSnapshot() storage.KVSnapshot {
	return &armedFaultSnapshot{KVSnapshot: e.KVEngine.NewSnapshot(), eng: e}
}

type armedFaultSnapshot struct {
	storage.KVSnapshot
	eng *armedFaultEngine
}

func (s *armedFaultSnapshot) Get(key []byte) ([]byte, io.Closer, error) {
	if s.eng.match(key) {
		s.eng.faults.Add(1)
		return nil, nil, s.eng.faultErr
	}
	return s.KVSnapshot.Get(key)
}

func (s *armedFaultSnapshot) GetPrefixed(prefix byte, key []byte) ([]byte, io.Closer, error) {
	full := append([]byte{prefix}, key...)
	if s.eng.match(full) {
		s.eng.faults.Add(1)
		return nil, nil, s.eng.faultErr
	}
	if inner, ok := s.KVSnapshot.(storage.PrefixedKVReader); ok {
		return inner.GetPrefixed(prefix, key)
	}
	return s.KVSnapshot.Get(full)
}

func (s *armedFaultSnapshot) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	if s.eng.armed.Load() && s.eng.onlySuffix == nil {
		return nil, s.eng.faultErr
	}
	return s.KVSnapshot.NewIter(lower, upper)
}

// znnTokenInfoStoreKey returns the engine-level key of the ZNN TokenInfo
// record: account-store prefix for the token contract || [0x04] || tokenInfo.
func znnTokenInfoStoreKey() []byte {
	key := token.TokenInfoKey(types.ZnnTokenStandard)
	tokPref := chain.AccountStorePrefix(types.TokenContract)
	full := make([]byte, 0, len(tokPref)+1+len(key))
	full = append(full, tokPref[:]...)
	full = append(full, chain.PrefixAccountContractStorage)
	full = append(full, key[:]...)
	return full
}

// znnTokenInfoKeySuffix matches engine-level reads of the ZNN TokenInfo
// record regardless of the account-store prefix they are namespaced under.
func znnTokenInfoKeySuffix() []byte {
	key := token.TokenInfoKey(types.ZnnTokenStandard)
	suffix := make([]byte, 0, 1+len(key))
	suffix = append(suffix, chain.PrefixAccountContractStorage)
	suffix = append(suffix, key[:]...)
	return suffix
}

// seedZnnTokenInfo writes the ZNN TokenInfo needed by Token.Mint into a genesis
// patch or a store view.
func seedZnnTokenInfo(t *testing.T, put func(key, value []byte), owner types.Address) {
	t.Helper()
	packed, err := token.ABI().PackVariable(
		"tokenInfo",
		owner,
		"Zenon", "ZNN", "zenon.network",
		common.FromUint64(1_000_000_000_000),
		common.FromUint64(2_000_000_000_000),
		uint8(8), true, true, false,
	)
	if err != nil {
		t.Fatalf("PackVariable tokenInfo: %v", err)
	}
	put(znnTokenInfoStoreKey(), packed)
}

// issue373Scenario builds the shared issue #373 fixture on env: height 2
// commits alice's Token.Mint(ZNN) send (0 amount; the receive deterministically
// refuses with ErrPermissionDenied), and returns the honest failure-receipt
// momentum at height 3 (built, not committed) plus the honest receive tx.
func issue373Scenario(t *testing.T, env *protoTestEnv) (*nom.Momentum, *nom.DetailedMomentum, *chain.AccountBlockTransaction) {
	t.Helper()
	alice := makePKey(70)

	mintData, err := token.ABI().PackMethod("Mint", types.ZnnTokenStandard, common.FromUint64(100_000_000), alice.addr)
	if err != nil {
		t.Fatalf("PackMethod Mint: %v", err)
	}
	mintSend := signPUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      env.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: env.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            types.TokenContract,
		Amount:               common.ZeroUint256(),
		TokenStandard:        types.ZnnTokenStandard,
		Data:                 mintData,
		FusedPlasma:          105_000,
	})
	ms1, rel1 := env.mp.GetFrontierMomentumStore()
	cand2 := &nom.Momentum{
		Version:         1,
		ChainIdentifier: env.params.ChainIdentifier(),
		PreviousHash:    env.genesis.Hash,
		Height:          2,
		TimestampUnix:   env.genesis.TimestampUnix + 10,
		Content:         nom.NewMomentumContent([]*nom.AccountBlock{mintSend}),
		PublicKey:       append([]byte(nil), env.producer.pub...),
	}
	draft2, err := env.mvm.ApplyMomentum(ms1, &nom.DetailedMomentum{
		Momentum:      cand2,
		AccountBlocks: []*nom.AccountBlock{mintSend},
	}, supervisor.ApplyMomentumOptions{
		NowUnix:          uint64(env.clock.Now().Unix()),
		SkipHeaderVerify: true,
		BuildChangesHash: true,
		StoreLoader:      env.mp.GetMomentumStoreAt,
	})
	rel1()
	if err != nil {
		t.Fatalf("ApplyMomentum h=2: %v", err)
	}
	m2 := draft2.Detailed.Momentum
	m2.Hash = m2.ComputeHash()
	m2.Signature = ed25519.Sign(env.producer.priv, m2.Hash[:])
	if err := env.mp.AddMomentumTransaction(draft2); err != nil {
		t.Fatalf("commit h=2: %v", err)
	}

	// Honest local generation: refuses with ErrPermissionDenied and emits the
	// deterministic failure receipt (status be_u64(2)).
	ms2, rel2 := env.mp.GetFrontierMomentumStore()
	vctx := verifier.NewStoreContext(ms2, env.mp, env.ap, env.params).WithMomentumStoreLoader(env.mp.GetMomentumStoreAt)
	genTx, rbCause, genErr := env.sup.GenerateContractReceive(
		vctx,
		types.TokenContract,
		mintSend.Hash,
		m2.Identifier(),
		env.mp.GetMomentumStoreAt,
	)
	rel2()
	if genErr != nil || !errors.Is(rbCause, vmerr.ErrPermissionDenied) || genTx == nil {
		t.Fatalf("GenerateContractReceive: rbCause=%v err=%v", rbCause, genErr)
	}

	// Height 3 candidate (honest receive) — built but NOT committed; it is
	// offered through the ReorgManager below.
	ms3, rel3 := env.mp.GetFrontierMomentumStore()
	cand3 := &nom.Momentum{
		Version:         1,
		ChainIdentifier: env.params.ChainIdentifier(),
		PreviousHash:    m2.Hash,
		Height:          3,
		TimestampUnix:   m2.TimestampUnix + 10,
		Content:         nom.NewMomentumContent([]*nom.AccountBlock{genTx.Block}),
		PublicKey:       append([]byte(nil), env.producer.pub...),
	}
	draft3, err := env.mvm.ApplyMomentum(ms3, &nom.DetailedMomentum{
		Momentum:      cand3,
		AccountBlocks: []*nom.AccountBlock{genTx.Block},
	}, supervisor.ApplyMomentumOptions{
		NowUnix:          uint64(env.clock.Now().Unix()),
		SkipHeaderVerify: true,
		BuildChangesHash: true,
		StoreLoader:      env.mp.GetMomentumStoreAt,
	})
	rel3()
	if err != nil {
		t.Fatalf("ApplyMomentum h=3: %v", err)
	}
	honestM3 := draft3.Detailed.Momentum
	honestM3.Hash = honestM3.ComputeHash()
	honestM3.Signature = ed25519.Sign(env.producer.priv, honestM3.Hash[:])
	honestDM := &nom.DetailedMomentum{Momentum: honestM3, AccountBlocks: []*nom.AccountBlock{genTx.Block}}
	return honestM3, honestDM, genTx
}

// lyingReceiptMomentumOf builds the issue #373 attack from the honest receive:
// same momentum, but the receive claims success (Data = be_u64(1)) with a
// recomputed, hash-authentic Hash — and a claimed ChangesHash that differs
// from the local rollback changes, proving the refusal verdict fires before
// the unauthenticated ChangesHash comparison.
func lyingReceiptMomentumOf(t *testing.T, env *protoTestEnv, honestM3 *nom.Momentum, genTx *chain.AccountBlockTransaction) *nom.DetailedMomentum {
	t.Helper()
	lying := genTx.Block.Copy()
	lying.Data = []byte{0, 0, 0, 0, 0, 0, 0, 1}
	lying.ChangesHash = types.Hash{0xab}
	lying.Hash = lying.ComputeHash()
	tamperedMom := honestM3.Copy()
	tamperedMom.Content = nom.NewMomentumContent([]*nom.AccountBlock{lying})
	tamperedMom.Hash = tamperedMom.ComputeHash()
	tamperedMom.Signature = ed25519.Sign(env.producer.priv, tamperedMom.Hash[:])
	return &nom.DetailedMomentum{Momentum: tamperedMom, AccountBlocks: []*nom.AccountBlock{lying}}
}

// newIssue373ReorgManager builds a ReorgManager over the env with a nop seal.
func newIssue373ReorgManager(t *testing.T, env *protoTestEnv) *protocol.ReorgManager {
	t.Helper()
	rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
		MomentumPool: env.mp,
		NomStore:     env.nomStore,
		AccountPool:  env.ap,
		MomentumVM:   env.mvm,
		Params:       env.params,
		Clock:        env.clock,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("NewReorgManager: %v", err)
	}
	return rm
}

// TestReorgRefusedContractReceiveIsRememberedAndQuarantinesIssue373 is the
// issue #373 end-to-end proof on the ReorgManager import path:
//
//   - a momentum whose hash-authentic ContractReceive claims success while
//     the deterministic local re-execution refuses (Token.Mint(ZNN) from a
//     user — ErrPermissionDenied) is rejected with the validation refusal
//     mismatch, the serving peer is quarantined and the momentum hash is
//     remembered;
//   - a second offer of the same momentum is refused from memory before any
//     execution;
//   - the honest receive (the deterministic failure receipt) still imports
//     afterwards.
func TestReorgRefusedContractReceiveIsRememberedAndQuarantinesIssue373(t *testing.T) {
	alice := makePKey(70)
	tokenOwner := makePKey(71)
	env := newProtoTestEnvWith(t, []pKey{alice}, protoTestEnvOptions{extraGenesis: func(patch *storage.Patch) {
		seedZnnTokenInfo(t, patch.Put, tokenOwner.addr)
	}})
	defer env.close()

	honestM3, honestDM, genTx := issue373Scenario(t, env)
	tamperedDM := lyingReceiptMomentumOf(t, env, honestM3, genTx)
	tamperedMom := tamperedDM.Momentum

	rm := newIssue373ReorgManager(t, env)

	// First offer: refused, remembered, quarantined.
	badPeer := makeNodeID(999)
	_, err := rm.ApplyBatch(context.Background(), badPeer, []*nom.DetailedMomentum{tamperedDM})
	rej, ok := protocol.IsSideChainRejected(err)
	if !ok {
		t.Fatalf("first offer: expected *SideChainRejected, got %v", err)
	}
	if rej.OriginPeer != badPeer {
		t.Fatalf("OriginPeer = %s, want badPeer %s", rej.OriginPeer, badPeer)
	}
	if !errors.Is(rej.Cause, vmerr.ErrAutoReceiveHashMismatch) || !vmerr.IsValidationError(rej.Cause) ||
		!vmerr.IsDeterministicRefusalMismatch(rej.Cause) {
		t.Fatalf("first offer cause = %v, want deterministic refusal mismatch (ErrAutoReceiveHashMismatch, validation)", rej.Cause)
	}
	if !rm.Quarantine().IsQuarantined(badPeer) {
		t.Fatalf("serving peer MUST be quarantined")
	}
	if !rm.Rejected().Contains(tamperedMom.Hash) {
		t.Fatalf("tampered momentum hash MUST be recorded in RejectedCandidates")
	}
	if env.mp.Height() != 2 {
		t.Fatalf("frontier height = %d, want 2 (rejection must not import)", env.mp.Height())
	}

	// Second offer of the same bytes: refused from memory before execution.
	secondPeer := makeNodeID(1000)
	_, err = rm.ApplyBatch(context.Background(), secondPeer, []*nom.DetailedMomentum{tamperedDM})
	rej, ok = protocol.IsSideChainRejected(err)
	if !ok || !errors.Is(rej.Cause, protocol.ErrBatchRejectedCandidate) {
		t.Fatalf("second offer: want SideChainRejected(ErrBatchRejectedCandidate), got %v", err)
	}
	if env.mp.Height() != 2 {
		t.Fatalf("frontier height = %d, want 2 after second offer", env.mp.Height())
	}

	// The genuine failure receipt still imports afterwards.
	outcome, err := rm.ApplyBatch(context.Background(), makeNodeID(555), []*nom.DetailedMomentum{honestDM})
	if err != nil {
		t.Fatalf("honest receipt import: %v", err)
	}
	if outcome.Imported != 1 || env.mp.Height() != 3 {
		t.Fatalf("honest receipt: imported=%d height=%d, want 1/3", outcome.Imported, env.mp.Height())
	}
}

// TestReorgSelectiveStorageFaultAtRefusedReceiveIsNotBlamedIssue373 is the
// issue #373 control: a local storage fault at the SAME point where the
// refusal verdict fires — the token info read made during ReceiveBlock —
// fails closed. The fault is selective (only the ZNN TokenInfo record) and
// counted, so the test proves the import reached the receive's execution and
// the contract actually ran into the fault, rather than failing earlier on
// the import path. Both the genuine receipt and the tampered (success-
// claiming) momentum stay soft under the fault: no quarantine, no rejection
// memory. Once the fault is gone, the genuine receipt imports.
func TestReorgSelectiveStorageFaultAtRefusedReceiveIsNotBlamedIssue373(t *testing.T) {
	alice := makePKey(70)
	tokenOwner := makePKey(71)
	suffix := znnTokenInfoKeySuffix()
	faultEng := &armedFaultEngine{KVEngine: storage.NewMemEngine(), faultErr: errors.New("test: injected store read fault"), onlySuffix: suffix}
	cacheFaultEng := &armedFaultEngine{KVEngine: storage.NewMemEngine(), faultErr: faultEng.faultErr, onlySuffix: suffix}
	env := newProtoTestEnvWith(t, []pKey{alice}, protoTestEnvOptions{
		nomEngine:   faultEng,
		cacheEngine: cacheFaultEng,
		noHotCache:  true, // let the engine-level read fault reach execution
		extraGenesis: func(patch *storage.Patch) {
			seedZnnTokenInfo(t, patch.Put, tokenOwner.addr)
		},
	})
	defer env.close()

	honestM3, honestDM, genTx := issue373Scenario(t, env)
	tamperedDM := lyingReceiptMomentumOf(t, env, honestM3, genTx)
	tamperedMom := tamperedDM.Momentum
	rm := newIssue373ReorgManager(t, env)

	// Offer the GENUINE receipt while the token info read fails: the import
	// must reach the receive's execution (the fault counter proves the
	// contract ran into the faulted read) and fail closed — no quarantine, no
	// rejection memory.
	honestPeer := makeNodeID(555)
	faultEng.armed.Store(true)
	cacheFaultEng.armed.Store(true)
	_, err := rm.ApplyBatch(context.Background(), honestPeer, []*nom.DetailedMomentum{honestDM})
	faultEng.armed.Store(false)
	cacheFaultEng.armed.Store(false)
	if n := faultEng.faults.Load() + cacheFaultEng.faults.Load(); n == 0 {
		t.Fatalf("selective fault never fired: the import did not reach the token info read")
	}
	if err == nil {
		t.Fatalf("faulted import must fail")
	}
	if _, isRej := protocol.IsSideChainRejected(err); isRej {
		t.Fatalf("faulted import must not be a peer rejection: %v", err)
	}
	if rm.Quarantine().IsQuarantined(honestPeer) {
		t.Fatalf("honest peer MUST NOT be quarantined for a local storage fault")
	}
	if rm.Rejected().Contains(honestM3.Hash) {
		t.Fatalf("honest momentum hash MUST NOT be remembered for a local storage fault")
	}
	if env.mp.Height() != 2 {
		t.Fatalf("frontier height = %d, want 2 after faulted import", env.mp.Height())
	}

	// The same is true for the tampered momentum: under the local fault the
	// lying block cannot reach the mismatch verdict either — it must stay
	// soft as well (no quarantine of its server, no remembering of its hash).
	lyingPeer := makeNodeID(999)
	faultEng.armed.Store(true)
	cacheFaultEng.armed.Store(true)
	_, err = rm.ApplyBatch(context.Background(), lyingPeer, []*nom.DetailedMomentum{tamperedDM})
	faultEng.armed.Store(false)
	cacheFaultEng.armed.Store(false)
	if err == nil {
		t.Fatalf("faulted import of the tampered momentum must fail")
	}
	if _, isRej := protocol.IsSideChainRejected(err); isRej {
		t.Fatalf("faulted import of the tampered momentum must not be a peer rejection: %v", err)
	}
	if rm.Quarantine().IsQuarantined(lyingPeer) {
		t.Fatalf("peer serving the tampered momentum MUST NOT be quarantined under a local storage fault")
	}
	if rm.Rejected().Contains(tamperedMom.Hash) {
		t.Fatalf("tampered momentum hash MUST NOT be remembered under a local storage fault")
	}
	if env.mp.Height() != 2 {
		t.Fatalf("frontier height = %d, want 2 after faulted tampered import", env.mp.Height())
	}

	// The same genuine block imports once the fault is gone.
	outcome, err := rm.ApplyBatch(context.Background(), honestPeer, []*nom.DetailedMomentum{honestDM})
	if err != nil {
		t.Fatalf("import after fault cleared: %v", err)
	}
	if outcome.Imported != 1 || env.mp.Height() != 3 {
		t.Fatalf("import after fault cleared: imported=%d height=%d, want 1/3", outcome.Imported, env.mp.Height())
	}
}
