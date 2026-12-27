package verifier

import (
	"context"
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

type testKeypair struct {
	priv ed25519.PrivateKey
	pub  ed25519.PublicKey
	addr types.Address
}

func makeKeypair(seedByte byte) testKeypair {
	var seed [ed25519.SeedSize]byte
	for i := range seed {
		seed[i] = seedByte + byte(i*7)
	}
	priv := ed25519.NewKeyFromSeed(seed[:])
	pub := priv.Public().(ed25519.PublicKey)
	return testKeypair{
		priv: priv,
		pub:  pub,
		addr: types.PubKeyToAddress(pub),
	}
}

func signAccountBlock(blk *nom.AccountBlock, kp testKeypair) {
	blk.Hash = blk.ComputeHash()
	blk.PublicKey = append([]byte(nil), kp.pub...)
	blk.Signature = ed25519.Sign(kp.priv, blk.Hash[:])
}

func signMomentum(m *nom.Momentum, kp testKeypair) {
	m.Hash = m.ComputeHash()
	m.PublicKey = append([]byte(nil), kp.pub...)
	m.Signature = ed25519.Sign(kp.priv, m.Hash[:])
}

type testHarness struct {
	t        *testing.T
	nomStore *storage.VersionedStore
	mp       *chain.MomentumPool
	ap       *chain.AccountPool
	params   *common.ProtocolParams
	producer testKeypair
}

func newHarness(t *testing.T, params *common.ProtocolParams) *testHarness {
	t.Helper()
	if params == nil {
		params = common.AlphanetParams()
	}
	mem := storage.NewMemEngine()
	opts := storage.DefaultVersionedOptions()
	vs, err := storage.NewVersionedStore(mem, opts)
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	t.Cleanup(func() { _ = vs.Close() })

	ap := chain.NewAccountPool(vs)
	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{
		NomStore:    vs,
		AccountPool: ap,
		Params:      params,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	t.Cleanup(func() { _ = mp.Close() })

	h := &testHarness{
		t:        t,
		nomStore: vs,
		mp:       mp,
		ap:       ap,
		params:   params,
		producer: makeKeypair(0x55),
	}
	h.commitGenesis(1_700_000_000)
	return h
}

func (h *testHarness) ctx() *Context {
	return NewPoolContext(h.mp, h.ap, h.params)
}

func (h *testHarness) commitGenesis(ts uint64) *nom.Momentum {
	h.t.Helper()
	m := &nom.Momentum{
		Version:         1,
		ChainIdentifier: h.params.ChainIdentifier(),
		Height:          1,
		TimestampUnix:   ts,
		ChangesHash:     storage.NewPatch().PatchHash(),
	}
	signMomentum(m, h.producer)
	tx := &chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m},
		Changes:  storage.NewPatch(),
	}
	if err := h.mp.AddMomentumTransaction(tx); err != nil {
		h.t.Fatalf("commitGenesis: %v", err)
	}
	return m
}

// commitNextMomentum builds and commits height = frontier+1, optionally running
// mutate(overlayStore) to inject sporks, plasma vars, or confirmed blocks.
func (h *testHarness) commitNextMomentum(
	ts uint64,
	version uint64,
	nextFusion, nextWork uint64,
	blocks []*nom.AccountBlock,
	mutate func(ms *chain.MomentumStore),
) *nom.Momentum {
	h.t.Helper()
	prev, err := h.mp.Frontier()
	if err != nil || prev == nil {
		h.t.Fatalf("Frontier: %v", err)
	}
	view := h.nomStore.AcquireView()
	defer view.Release()

	ov := storage.NewFlatOverlay(view, nil, nil)
	ms := chain.NewMomentumStoreOverlay(ov, nil, nil)

	nextH := prev.Height + 1
	for _, blk := range blocks {
		acctOv := storage.NewFlatOverlay(view, nil, func() []byte { p := chain.AccountStorePrefix(blk.Address); return p[:] }())
		as := chain.NewAccountStoreOverlay(blk.Address, acctOv)
		for _, desc := range blk.DescendantBlocks {
			if err := as.SetFrontier(desc); err != nil {
				h.t.Fatalf("SetFrontier desc: %v", err)
			}
		}
		if blk.BlockType == nom.BlockTypeUserReceive || blk.BlockType == nom.BlockTypeContractReceive {
			if err := as.MarkAsReceived(blk.FromBlockHash); err != nil {
				h.t.Fatalf("MarkAsReceived: %v", err)
			}
		}
		if err := as.SetFrontier(blk); err != nil {
			h.t.Fatalf("SetFrontier blk: %v", err)
		}
		if err := ms.ApplyAccountBlockCommit(blk, acctOv.Changes(), nextH); err != nil {
			h.t.Fatalf("ApplyAccountBlockCommit: %v", err)
		}
	}
	if mutate != nil {
		mutate(ms)
	}

	changes := ms.MomentumChanges()
	m := &nom.Momentum{
		Version:         version,
		ChainIdentifier: h.params.ChainIdentifier(),
		PreviousHash:    prev.Hash,
		Height:          nextH,
		TimestampUnix:   ts,
		Content:         nom.NewMomentumContent(blocks),
		ChangesHash:     changes.PatchHash(),
		NextFusionPrice: nextFusion,
		NextWorkPrice:   nextWork,
	}
	signMomentum(m, h.producer)

	if err := h.mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m, AccountBlocks: blocks},
		Changes:  changes,
	}); err != nil {
		h.t.Fatalf("AddMomentumTransaction(h=%d): %v", nextH, err)
	}
	return m
}

func writeSpork(t *testing.T, ms *chain.MomentumStore, id types.Hash, name string, activated bool, enfHeight uint64) {
	t.Helper()
	rec := chain.SporkRecord{
		ID:                id,
		Name:              name,
		Description:       name,
		Activated:         activated,
		EnforcementHeight: enfHeight,
	}
	raw, err := rec.EncodeABI()
	if err != nil {
		t.Fatalf("EncodeABI spork: %v", err)
	}
	var key [1 + types.HashSize]byte
	key[0] = sporkInfoStoragePrefix
	copy(key[1:], id[:])
	if err := ms.GetAccountStore(types.SporkContract).SetStorage(key[:], raw); err != nil {
		t.Fatalf("SetStorage spork: %v", err)
	}
}

func makeUserSend(
	kp testKeypair,
	to types.Address,
	height uint64,
	prevHash types.Hash,
	ma types.HashHeight,
	amount uint64,
	zts types.ZenonTokenStandard,
	data []byte,
) *nom.AccountBlock {
	blk := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeUserSend,
		PreviousHash:         prevHash,
		Height:               height,
		MomentumAcknowledged: ma,
		Address:              kp.addr,
		ToAddress:            to,
		Amount:               common.FromUint64(amount),
		TokenStandard:        zts,
		Data:                 data,
	}
	signAccountBlock(blk, kp)
	return blk
}

// -----------------------------------------------------------------------------
// 1. AccountBlock §3.1 Tests: Context, Exact Order 1..12, Historical Swap, Gates
// -----------------------------------------------------------------------------

func TestAccountBlockGetContextAndOrderPrecedence(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	m2 := h.commitNextMomentum(1_700_000_010, 1, 0, 0, nil, nil)

	alice := makeKeypair(0x01)
	bob := makeKeypair(0x02)

	// Step 1: external ContractSend rejected BEFORE getContext even if Height == 0!
	extCS := &nom.AccountBlock{BlockType: nom.BlockTypeContractSend}
	if err := VerifyAccountBlock(h.ctx(), extCS, true); !errors.Is(err, vmerr.ErrABTypeInvalidExternal) {
		t.Fatalf("external ContractSend: got %v, want ErrABTypeInvalidExternal", err)
	}

	// Step 2: getContext exact ordering.
	blk := makeUserSend(alice, bob.addr, 1, types.ZeroHash, m2.Identifier(), 100, types.ZnnTokenStandard, nil)

	b0 := blk.Copy()
	b0.Height = 0
	if err := VerifyAccountBlock(h.ctx(), b0, true); !errors.Is(err, vmerr.ErrABMHeightMissing) {
		t.Fatalf("Height==0: got %v, want ErrABMHeightMissing", err)
	}

	bPrevNonZero := blk.Copy()
	bPrevNonZero.PreviousHash = m2.Hash
	if err := VerifyAccountBlock(h.ctx(), bPrevNonZero, true); !errors.Is(err, vmerr.ErrABPrevHashMustBeZero) {
		t.Fatalf("Height==1 && Prev!=0: got %v, want ErrABPrevHashMustBeZero", err)
	}

	bPrevZero := blk.Copy()
	bPrevZero.Height = 2
	bPrevZero.PreviousHash = types.ZeroHash
	if err := VerifyAccountBlock(h.ctx(), bPrevZero, true); !errors.Is(err, vmerr.ErrABPrevHashMissing) {
		t.Fatalf("Height==2 && Prev==0: got %v, want ErrABPrevHashMissing", err)
	}

	bZeroMA := blk.Copy()
	bZeroMA.MomentumAcknowledged = types.ZeroHashHeight
	if err := VerifyAccountBlock(h.ctx(), bZeroMA, true); !errors.Is(err, vmerr.ErrABMAMustNotBeZero) {
		t.Fatalf("MA==0: got %v, want ErrABMAMustNotBeZero", err)
	}

	// Embedded address checks MA canonicality inside getContext (even if Version==0!).
	embBadMA := &nom.AccountBlock{
		Version:              0,
		BlockType:            nom.BlockTypeContractReceive,
		Height:               1,
		Address:              types.PlasmaContract,
		MomentumAcknowledged: types.HashHeight{Hash: types.Hash{0xaa}, Height: 99},
	}
	if err := VerifyAccountBlock(h.ctx(), embBadMA, true); !errors.Is(err, vmerr.ErrABMAMissing) {
		t.Fatalf("embedded non-canonical MA: got %v, want ErrABMAMissing", err)
	}

	// Missing previous block (height 3 when account is empty).
	bGap := blk.Copy()
	bGap.Height = 3
	bGap.PreviousHash = types.Hash{0xbb}
	if err := VerifyAccountBlock(h.ctx(), bGap, true); !errors.Is(err, vmerr.ErrABPreviousMissing) {
		t.Fatalf("gap height 3: got %v, want ErrABPreviousMissing", err)
	}

	// Valid height 1 send passes!
	if err := VerifyAccountBlock(h.ctx(), blk, true); err != nil {
		t.Fatalf("valid user send h=1 failed: %v", err)
	}

	// Commit h=1 and h=2 for alice to test cemented prev errors.
	blk2 := makeUserSend(alice, bob.addr, 2, blk.Hash, m2.Identifier(), 50, types.ZnnTokenStandard, nil)
	h.commitNextMomentum(1_700_000_020, 1, 0, 0, []*nom.AccountBlock{blk, blk2}, nil)

	// Competing h=2 pointing to cemented h=1 (which has cemented h=2 on top) -> ErrABPrevHasCementedOnTop!
	compOnTop := makeUserSend(alice, bob.addr, 2, blk.Hash, m2.Identifier(), 99, types.ZnnTokenStandard, nil)
	if err := VerifyAccountBlock(h.ctx(), compOnTop, true); !errors.Is(err, vmerr.ErrABPrevHasCementedOnTop) {
		t.Fatalf("cemented on top: got %v, want ErrABPrevHasCementedOnTop", err)
	}

	// Competing h=2 pointing to unknown hash at cemented height 1 -> ErrABPrevHeightExists!
	compDiffHash := makeUserSend(alice, bob.addr, 2, types.Hash{0xcc}, m2.Identifier(), 99, types.ZnnTokenStandard, nil)
	if err := VerifyAccountBlock(h.ctx(), compDiffHash, true); !errors.Is(err, vmerr.ErrABPrevHeightExists) {
		t.Fatalf("prevHeight cemented diff hash: got %v, want ErrABPrevHeightExists", err)
	}

	// Exact all() order 1..4 + historical ChainIdentifier sentinel swap.
	blk3 := makeUserSend(alice, bob.addr, 3, blk2.Hash, m2.Identifier(), 10, types.ZnnTokenStandard, nil)

	// Step 1 beats Step 2: Version==0 AND ChainIdentifier==0 -> ErrABVersionMissing!
	b12 := blk3.Copy()
	b12.Version = 0
	b12.ChainIdentifier = 0
	if err := VerifyAccountBlock(h.ctx(), b12, true); !errors.Is(err, vmerr.ErrABVersionMissing) {
		t.Fatalf("Version=0 + ChainId=0: got %v, want ErrABVersionMissing", err)
	}
	bVerBad := blk3.Copy()
	bVerBad.Version = 2
	if err := VerifyAccountBlock(h.ctx(), bVerBad, true); !errors.Is(err, vmerr.ErrABVersionInvalid) {
		t.Fatalf("Version=2: got %v, want ErrABVersionInvalid", err)
	}

	// Step 2 historical swap: AccountBlock emits ErrMChainIdentifierMissing / ErrMChainIdentifierMismatch!
	bChain0 := blk3.Copy()
	bChain0.ChainIdentifier = 0
	if err := VerifyAccountBlock(h.ctx(), bChain0, true); !errors.Is(err, vmerr.ErrMChainIdentifierMissing) {
		t.Fatalf("ChainId=0: got %v, want ErrMChainIdentifierMissing (historical swap)", err)
	}
	bChainBad := blk3.Copy()
	bChainBad.ChainIdentifier = 999
	if err := VerifyAccountBlock(h.ctx(), bChainBad, true); !errors.Is(err, vmerr.ErrMChainIdentifierMismatch) {
		t.Fatalf("ChainId=999: got %v, want ErrMChainIdentifierMismatch (historical swap)", err)
	}

	// Step 3: blockType.
	for _, tc := range []struct {
		name string
		typ  uint64
		want error
	}{
		{"missing", 0, vmerr.ErrABTypeMissing},
		{"genesis", nom.BlockTypeGenesisReceive, vmerr.ErrABTypeMustNotBeGenesis},
		{"unsupported", 9, vmerr.ErrABTypeUnsupported},
		{"user_contract_receive", nom.BlockTypeContractReceive, vmerr.ErrABTypeMustBeUser},
	} {
		bt := blk3.Copy()
		bt.BlockType = tc.typ
		if err := VerifyAccountBlock(h.ctx(), bt, true); !errors.Is(err, tc.want) {
			t.Fatalf("blockType %s: got %v, want %v", tc.name, err, tc.want)
		}
	}

	// Step 4: amounts (send).
	bMaxOK := blk3.Copy()
	bMaxOK.Amount = common.Uint256{^uint64(0), ^uint64(0), ^uint64(0), (uint64(1) << 63) - 1} // 2^255 - 1
	if err := VerifyAccountBlock(h.ctx(), bMaxOK, true); err != nil {
		t.Fatalf("Amount = 2^255 - 1 should pass, got %v", err)
	}
	bTooBig := blk3.Copy()
	bTooBig.Amount = common.Uint256{0, 0, 0, uint64(1) << 63} // 2^255
	if err := VerifyAccountBlock(h.ctx(), bTooBig, true); !errors.Is(err, vmerr.ErrABAmountTooBig) {
		t.Fatalf("Amount = 2^255: got %v, want ErrABAmountTooBig", err)
	}
	bZtsMiss := blk3.Copy()
	bZtsMiss.TokenStandard = types.ZeroTokenStandard
	if err := VerifyAccountBlock(h.ctx(), bZtsMiss, true); !errors.Is(err, vmerr.ErrABZtsMissing) {
		t.Fatalf("non-zero amount with zero ZTS: got %v, want ErrABZtsMissing", err)
	}
	bSendFrom := blk3.Copy()
	bSendFrom.FromBlockHash = blk.Hash
	if err := VerifyAccountBlock(h.ctx(), bSendFrom, true); !errors.Is(err, vmerr.ErrABFromBlockHashMustBeZero) {
		t.Fatalf("send with FromBlockHash: got %v, want ErrABFromBlockHashMustBeZero", err)
	}

	// Step 7: MA gap on user block Height > 1 (prev MA was height 2, try height 1).
	m1, err := h.mp.SporkIndex().Height(), error(nil)
	_ = m1
	ms, rel := h.mp.GetFrontierMomentumStore()
	genM, err := ms.ByHeight(1)
	rel()
	if err != nil || genM == nil {
		t.Fatalf("ByHeight(1): %v", err)
	}
	bMAGap := blk3.Copy()
	bMAGap.MomentumAcknowledged = genM.Identifier()
	if err := VerifyAccountBlock(h.ctx(), bMAGap, true); !errors.Is(err, vmerr.ErrABMAGap) {
		t.Fatalf("MA gap: got %v, want ErrABMAGap", err)
	}
}

func TestAccountBlockPoWAndPR346(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	// Commit m2 and m3 BEFORE DynamicPlasmaSpork enforces at height 4 so frontier
	// is still pre-DP (acknowledgementRecency inactive).
	m2 := h.commitNextMomentum(1_700_000_010, 1, 0, 0, nil, func(ms *chain.MomentumStore) {
		// Activate DynamicPlasmaSpork with EnforcementHeight = 4.
		writeSpork(t, ms, types.DynamicPlasmaSpork, "DynamicPlasmaSpork", true, 4)
	})
	_ = h.commitNextMomentum(1_700_000_020, 1, 0, 0, nil, nil)

	alice := makeKeypair(0x11)
	bob := makeKeypair(0x12)

	// Standard mined PoW passes both strictPoW=true and false.
	blk := makeUserSend(alice, bob.addr, 1, types.ZeroHash, m2.Identifier(), 10, types.ZnnTokenStandard, nil)
	blk.Difficulty = 16
	nonce, err := pow.MinePoWNonce(context.Background(), blk.Address, blk.PreviousHash, blk.Difficulty)
	if err != nil {
		t.Fatalf("MinePoWNonce: %v", err)
	}
	blk.Nonce = nonce
	signAccountBlock(blk, alice)
	if err := VerifyAccountBlock(h.ctx(), blk, true); err != nil {
		t.Fatalf("valid mined PoW failed: %v", err)
	}

	// Bad nonce fails with ErrABPoWInvalid.
	badPoW := blk.Copy()
	badPoW.Difficulty = 1_000_000
	badPoW.Nonce = nom.Nonce{}
	if pow.CheckPoWNonce(badPoW) {
		badPoW.Nonce.Data[0] = 1
	}
	if err := VerifyAccountBlock(h.ctx(), badPoW, true); !errors.Is(err, vmerr.ErrABPoWInvalid) {
		t.Fatalf("bad PoW: got %v, want ErrABPoWInvalid", err)
	}

	// PR #346: Difficulty = 2^64 - 1 (T_legacy = 0, every nonce passes!).
	legacyAllPass := makeUserSend(alice, bob.addr, 1, types.ZeroHash, m2.Identifier(), 10, types.ZnnTokenStandard, nil)
	legacyAllPass.Difficulty = ^uint64(0)
	// strictPoW=true (mempool): REJECTED!
	if err := VerifyAccountBlock(h.ctx(), legacyAllPass, true); !errors.Is(err, vmerr.ErrABPoWInvalid) {
		t.Fatalf("PR #346 D=2^64-1 strictPoW=true: got %v, want ErrABPoWInvalid", err)
	}
	// strictPoW=false, pre-DP MA (m2, height 2 < 4) at pre-DP frontier (height 3): ACCEPTED!
	if err := VerifyAccountBlockInMomentum(h.ctx(), legacyAllPass); err != nil {
		t.Fatalf("PR #346 D=2^64-1 pre-DP in-momentum should pass, got %v", err)
	}

	// PR #346: Difficulty = 2^64 - 2 (T_legacy = 2^63): test both passing & failing nonces!
	legacyHalf := makeUserSend(alice, bob.addr, 1, types.ZeroHash, m2.Identifier(), 10, types.ZnnTokenStandard, nil)
	legacyHalf.Difficulty = ^uint64(0) - 1
	var passNonce, failNonce nom.Nonce
	var gotPass, gotFail bool
	dataHash := pow.GetDataHash(legacyHalf.Address, legacyHalf.PreviousHash)
	for ctr := uint64(0); !(gotPass && gotFail) && ctr < 10_000; ctr++ {
		var n nom.Nonce
		binary.LittleEndian.PutUint64(n.Data[:], ctr)
		d := pow.GetPoWDigest(n, dataHash)
		v := binary.LittleEndian.Uint64(d[:8])
		if v >= (uint64(1) << 63) {
			if !gotPass {
				passNonce, gotPass = n, true
			}
		} else if !gotFail {
			failNonce, gotFail = n, true
		}
	}
	if !gotPass || !gotFail {
		t.Fatalf("failed to find pass/fail nonces for D=2^64-2")
	}
	legacyHalf.Nonce = passNonce
	if err := VerifyAccountBlockInMomentum(h.ctx(), legacyHalf); err != nil {
		t.Fatalf("PR #346 D=2^64-2 passing nonce failed: %v", err)
	}
	legacyHalf.Nonce = failNonce
	if err := VerifyAccountBlockInMomentum(h.ctx(), legacyHalf); !errors.Is(err, vmerr.ErrABPoWInvalid) {
		t.Fatalf("PR #346 D=2^64-2 failing nonce: got %v, want ErrABPoWInvalid", err)
	}

	// Now advance to height 4 where DynamicPlasmaSpork IS enforced:
	// strictPoW=false with post-DP MA (m4) MUST reject D=2^64-1 with ErrABPoWInvalid!
	m4 := h.commitNextMomentum(1_700_000_030, 1, 0, 0, nil, nil)
	legacyPostDP := legacyAllPass.Copy()
	legacyPostDP.MomentumAcknowledged = m4.Identifier()
	if err := VerifyAccountBlockInMomentum(h.ctx(), legacyPostDP); !errors.Is(err, vmerr.ErrABPoWInvalid) {
		t.Fatalf("PR #346 D=2^64-1 post-DP in-momentum: got %v, want ErrABPoWInvalid", err)
	}
}

func TestAccountBlockReceiveGatesRecencyAndData(t *testing.T) {
	t.Parallel()

	// Use custom Params with ReceiverMismatchEnforcementHeight = 4 to exercise the
	// exact mainnet height boundary cleanly on a real MomentumPool.
	customParams, err := common.AlphanetParams().With(func(c *common.ProtocolParamsConfig) {
		c.ReceiverMismatchEnforcementHeight = 4
	})
	if err != nil {
		t.Fatalf("custom params: %v", err)
	}
	h := newHarness(t, customParams)

	alice := makeKeypair(0x21)
	bob := makeKeypair(0x22)
	mallory := makeKeypair(0x23)

	m1, _ := h.mp.Frontier()
	send := makeUserSend(alice, bob.addr, 1, types.ZeroHash, m1.Identifier(), 500, types.ZnnTokenStandard, nil)
	m2 := h.commitNextMomentum(1_700_000_010, 1, 0, 0, []*nom.AccountBlock{send}, nil)

	// Receive block field checks (Step 4).
	recv := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeUserReceive,
		Height:               1,
		MomentumAcknowledged: m2.Identifier(),
		Address:              bob.addr,
		FromBlockHash:        send.Hash,
	}
	signAccountBlock(recv, bob)

	rAmt := recv.Copy()
	rAmt.Amount = common.FromUint64(1)
	if err := VerifyAccountBlock(h.ctx(), rAmt, true); !errors.Is(err, vmerr.ErrABAmountMustBeZero) {
		t.Fatalf("receive with amount: got %v", err)
	}
	rZts := recv.Copy()
	rZts.TokenStandard = types.ZnnTokenStandard
	if err := VerifyAccountBlock(h.ctx(), rZts, true); !errors.Is(err, vmerr.ErrABZtsMustBeZero) {
		t.Fatalf("receive with ZTS: got %v", err)
	}
	rTo := recv.Copy()
	rTo.ToAddress = alice.addr
	if err := VerifyAccountBlock(h.ctx(), rTo, true); !errors.Is(err, vmerr.ErrABToAddressMustBeZero) {
		t.Fatalf("receive with ToAddress: got %v", err)
	}
	rNoFrom := recv.Copy()
	rNoFrom.FromBlockHash = types.ZeroHash
	if err := VerifyAccountBlock(h.ctx(), rNoFrom, true); !errors.Is(err, vmerr.ErrABFromBlockHashMissing) {
		t.Fatalf("receive without FromBlockHash: got %v", err)
	}

	// Send confirmed at height 2 cannot be received with MA at height 1 -> ErrABFromBlockMissing.
	rEarlyMA := recv.Copy()
	rEarlyMA.MomentumAcknowledged = m1.Identifier()
	if err := VerifyAccountBlock(h.ctx(), rEarlyMA, true); !errors.Is(err, vmerr.ErrABFromBlockMissing) {
		t.Fatalf("receive before send confHeight: got %v, want ErrABFromBlockMissing", err)
	}

	// Pre-DP UserReceive with non-empty Data passes!
	rWithData := recv.Copy()
	rWithData.Data = []byte("legacy note")
	if err := VerifyAccountBlock(h.ctx(), rWithData, true); err != nil {
		t.Fatalf("pre-DP UserReceive with Data should pass, got %v", err)
	}

	// Receiver mismatch at frontier height 2 (< 4) on ChainIdentifier==1 is TOLERATED!
	malloryRecv := recv.Copy()
	malloryRecv.Address = mallory.addr
	signAccountBlock(malloryRecv, mallory)
	if err := VerifyAccountBlock(h.ctx(), malloryRecv, true); err != nil {
		t.Fatalf("receiver mismatch below enforcement height on mainnet should be tolerated, got %v", err)
	}

	// Advance to height 3 (still < 4) -> still tolerated; activate DP at height 4.
	h.commitNextMomentum(1_700_000_020, 1, 0, 0, nil, func(ms *chain.MomentumStore) {
		writeSpork(t, ms, types.DynamicPlasmaSpork, "DynamicPlasmaSpork", true, 4)
	})
	if err := VerifyAccountBlock(h.ctx(), malloryRecv, true); err != nil {
		t.Fatalf("receiver mismatch at height 3 (< 4) should be tolerated, got %v", err)
	}

	// Advance to height 4 (== enforcement height AND DynamicPlasmaSpork active!).
	m4 := h.commitNextMomentum(1_700_000_030, 1, 0, 0, nil, nil)

	// Stale MA (height 2 < DP enforcement height 4) rejected with ErrABMAStale!
	if err := VerifyAccountBlock(h.ctx(), recv, true); !errors.Is(err, vmerr.ErrABMAStale) {
		t.Fatalf("stale MA post-DP: got %v, want ErrABMAStale", err)
	}

	// Receiver mismatch at height 4 (>= enforcement height) REJECTED!
	malloryRecv4 := malloryRecv.Copy()
	malloryRecv4.MomentumAcknowledged = m4.Identifier()
	if err := VerifyAccountBlock(h.ctx(), malloryRecv4, true); !errors.Is(err, vmerr.ErrABFromBlockReceiverMismatch) {
		t.Fatalf("receiver mismatch at height 4: got %v, want ErrABFromBlockReceiverMismatch", err)
	}

	// Post-DP UserReceive with non-empty Data REJECTED with ErrABDataMustBeEmpty!
	rDataPostDP := recv.Copy()
	rDataPostDP.MomentumAcknowledged = m4.Identifier()
	rDataPostDP.Data = []byte("forbidden post-DP")
	if err := VerifyAccountBlock(h.ctx(), rDataPostDP, true); !errors.Is(err, vmerr.ErrABDataMustBeEmpty) {
		t.Fatalf("post-DP UserReceive with Data: got %v, want ErrABDataMustBeEmpty", err)
	}

	// Clean post-DP receive passes; after committing it, duplicate receive returns ErrABFromBlockAlreadyReceived!
	recv4 := recv.Copy()
	recv4.MomentumAcknowledged = m4.Identifier()
	signAccountBlock(recv4, bob)
	if err := VerifyAccountBlock(h.ctx(), recv4, true); err != nil {
		t.Fatalf("valid post-DP receive failed: %v", err)
	}
	m5 := h.commitNextMomentum(1_700_000_040, 2, 1000, 1000, []*nom.AccountBlock{recv4}, nil)
	dupRecv := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeUserReceive,
		Height:               2,
		PreviousHash:         recv4.Hash,
		MomentumAcknowledged: m5.Identifier(),
		Address:              bob.addr,
		FromBlockHash:        send.Hash,
	}
	if err := VerifyAccountBlock(h.ctx(), dupRecv, true); !errors.Is(err, vmerr.ErrABFromBlockAlreadyReceived) {
		t.Fatalf("duplicate receive: got %v, want ErrABFromBlockAlreadyReceived", err)
	}

	// Non-mainnet chainID == 321 ALWAYS enforces receiver mismatch even at height 2!
	devParams, err := common.AlphanetParams().With(func(c *common.ProtocolParamsConfig) {
		c.ChainIdentifier = 321
	})
	if err != nil {
		t.Fatalf("devParams: %v", err)
	}
	dh := newHarness(t, devParams)
	dm1, _ := dh.mp.Frontier()
	dSend := makeUserSend(alice, bob.addr, 1, types.ZeroHash, dm1.Identifier(), 10, types.ZnnTokenStandard, nil)
	dSend.ChainIdentifier = 321
	signAccountBlock(dSend, alice)
	dm2 := dh.commitNextMomentum(1_700_000_010, 1, 0, 0, []*nom.AccountBlock{dSend}, nil)
	dBadRecv := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      321,
		BlockType:            nom.BlockTypeUserReceive,
		Height:               1,
		MomentumAcknowledged: dm2.Identifier(),
		Address:              mallory.addr,
		FromBlockHash:        dSend.Hash,
	}
	if err := VerifyAccountBlock(dh.ctx(), dBadRecv, true); !errors.Is(err, vmerr.ErrABFromBlockReceiverMismatch) {
		t.Fatalf("devnet receiver mismatch: got %v, want ErrABFromBlockReceiverMismatch", err)
	}
}

// -----------------------------------------------------------------------------
// 2. EmbeddedRefundRecoveryHeight Binary Search & ContractReceive Sequencer
// -----------------------------------------------------------------------------

func TestEmbeddedRefundRecoveryHeightAndContractReceive(t *testing.T) {
	t.Parallel()

	// Unit test O(log H) binary search probe count via EmbeddedRefundRecoveryHeightWithChecker.
	probes := 0
	gotH, ok, err := EmbeddedRefundRecoveryHeightWithChecker(10, 10_000, func(height uint64) (bool, error) {
		probes++
		return height >= 4_321, nil
	})
	if err != nil || !ok || gotH != 4_321 {
		t.Fatalf("binary search got (%d, %v, %v), want (4321, true, nil)", gotH, ok, err)
	}
	if probes > 16 {
		t.Fatalf("binary search did %d probes over 10,000 heights, expected <= 16", probes)
	}

	// Boundary cases.
	if h, ok, err := EmbeddedRefundRecoveryHeightWithChecker(0, 100, func(uint64) (bool, error) { return true, nil }); err != nil || ok || h != 0 {
		t.Fatalf("sendConfHeight=0: got (%d, %v, %v)", h, ok, err)
	}
	if h, ok, err := EmbeddedRefundRecoveryHeightWithChecker(101, 100, func(uint64) (bool, error) { return true, nil }); err != nil || ok || h != 0 {
		t.Fatalf("sendConfHeight>frontier: got (%d, %v, %v)", h, ok, err)
	}
	if h, ok, err := EmbeddedRefundRecoveryHeightWithChecker(10, 100, func(uint64) (bool, error) { return false, nil }); err != nil || ok || h != 0 {
		t.Fatalf("never active: got (%d, %v, %v)", h, ok, err)
	}

	// Integration test: embedded LiquidityContract calls Token.Burn() at height 2,
	// EmbeddedRefundSpork enforces at height 5, frontier reaches height 7.
	h := newHarness(t, nil)
	m1, _ := h.mp.Frontier()

	// Embedded ContractSend from LiquidityContract -> TokenContract calling Token.Burn() (0x3395ab94).
	burnCall := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeContractSend,
		Height:               1,
		MomentumAcknowledged: m1.Identifier(),
		Address:              types.LiquidityContract,
		ToAddress:            types.TokenContract,
		Amount:               common.FromUint64(1_000),
		TokenStandard:        types.ZnnTokenStandard,
		Data:                 append([]byte(nil), vmerr.TokenBurnSelector[:]...),
	}
	burnCall.Hash = burnCall.ComputeHash()

	// Also commit a second send to TokenContract at height 3 to test SequencerNotNext.
	alice := makeKeypair(0x31)
	userBurn := makeUserSend(alice, types.TokenContract, 1, types.ZeroHash, m1.Identifier(), 500, types.ZnnTokenStandard, vmerr.TokenBurnSelector[:])

	m2 := h.commitNextMomentum(1_700_000_010, 1, 0, 0, []*nom.AccountBlock{burnCall}, nil)
	m3 := h.commitNextMomentum(1_700_000_020, 1, 0, 0, []*nom.AccountBlock{userBurn}, func(ms *chain.MomentumStore) {
		writeSpork(t, ms, types.EmbeddedRefundSpork, "EmbeddedRefundSpork", true, 5)
	})
	m4 := h.commitNextMomentum(1_700_000_030, 1, 0, 0, nil, nil)
	m5 := h.commitNextMomentum(1_700_000_040, 1, 0, 0, nil, nil)
	m6 := h.commitNextMomentum(1_700_000_050, 1, 0, 0, nil, nil)

	ms, rel := h.mp.GetFrontierMomentumStore()
	defer rel()
	recH, found, err := EmbeddedRefundRecoveryHeight(ms, m2.Height)
	if err != nil || !found || recH != 5 {
		t.Fatalf("EmbeddedRefundRecoveryHeight(sendConf=2) = (%d, %v, %v), want (5, true, nil)", recH, found, err)
	}
	// If sendConfHeight >= 5, earliest height in [6..6] is 6.
	recH6, found6, err := EmbeddedRefundRecoveryHeight(ms, 6)
	if err != nil || !found6 || recH6 != 6 {
		t.Fatalf("EmbeddedRefundRecoveryHeight(sendConf=6) = (%d, %v, %v), want (6, true, nil)", recH6, found6, err)
	}

	// ContractReceive recovering burnCall:
	// - MA == m2 (normal confHeight): PASSES!
	crNormal := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeContractReceive,
		Height:               1,
		MomentumAcknowledged: m2.Identifier(),
		Address:              types.TokenContract,
		FromBlockHash:        burnCall.Hash,
	}
	if err := VerifyAccountBlockInMomentum(h.ctx(), crNormal); err != nil {
		t.Fatalf("normal ContractReceive at confHeight failed: %v", err)
	}

	// - MA == m5 (exact EmbeddedRefundRecoveryHeight == 5): PASSES!
	crRecov := crNormal.Copy()
	crRecov.MomentumAcknowledged = m5.Identifier()
	if err := VerifyAccountBlockInMomentum(h.ctx(), crRecov); err != nil {
		t.Fatalf("EmbeddedRefundRecovery ContractReceive at height 5 failed: %v", err)
	}

	// - MA == m4 (before spork enforcement) or m6 (after earliest recovery height): FAILS!
	for _, badM := range []*nom.Momentum{m3, m4, m6} {
		badCR := crNormal.Copy()
		badCR.MomentumAcknowledged = badM.Identifier()
		if err := VerifyAccountBlockInMomentum(h.ctx(), badCR); !errors.Is(err, vmerr.ErrABMAInvalidForAutoGenerated) {
			t.Fatalf("ContractReceive at bad MA height %d: got %v, want ErrABMAInvalidForAutoGenerated", badM.Height, err)
		}
	}

	// - User-originated Token.Burn() (NOT embedded) cannot use EmbeddedRefundRecoveryHeight!
	// Even if we put userBurn with MA==m5, it fails with ErrABMAInvalidForAutoGenerated (before sequencer)!
	crUserBurnRecov := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeContractReceive,
		Height:               1,
		MomentumAcknowledged: m5.Identifier(),
		Address:              types.TokenContract,
		FromBlockHash:        userBurn.Hash,
	}
	if err := VerifyAccountBlockInMomentum(h.ctx(), crUserBurnRecov); !errors.Is(err, vmerr.ErrABMAInvalidForAutoGenerated) {
		t.Fatalf("user Token.Burn recovery: got %v, want ErrABMAInvalidForAutoGenerated", err)
	}

	// - Trying to receive userBurn (second in FIFO queue) at its own confHeight m3 -> ErrABSequencerNotNext!
	crOutOfOrder := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeContractReceive,
		Height:               1,
		MomentumAcknowledged: m3.Identifier(),
		Address:              types.TokenContract,
		FromBlockHash:        userBurn.Hash,
	}
	if err := VerifyAccountBlockInMomentum(h.ctx(), crOutOfOrder); !errors.Is(err, vmerr.ErrABSequencerNotNext) {
		t.Fatalf("out-of-order ContractReceive: got %v, want ErrABSequencerNotNext", err)
	}
}

// -----------------------------------------------------------------------------
// 3. AccountBlockTransaction §3.2, 14_567_887 Gate, Descendants & PreverifiedBlock
// -----------------------------------------------------------------------------

func TestAccountBlockTransactionAndContractReceiveRulesGate(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	m1, _ := h.mp.Frontier()

	alice := makeKeypair(0x41)
	bob := makeKeypair(0x42)

	// User block sent to PlasmaContract to trigger a ContractReceive with 2 descendants.
	userCall := makeUserSend(alice, types.PlasmaContract, 1, types.ZeroHash, m1.Identifier(), 100, types.QsrTokenStandard, nil)
	m2 := h.commitNextMomentum(1_700_000_010, 1, 0, 0, []*nom.AccountBlock{userCall}, nil)

	// User transaction checks: hash, signature (incl. bad pubkey len without panic!), producer, descendants.
	uBlk := makeUserSend(bob, alice.addr, 1, types.ZeroHash, m2.Identifier(), 25, types.ZnnTokenStandard, nil)
	if err := VerifyAccountBlockTransaction(h.ctx(), &chain.AccountBlockTransaction{Block: uBlk}, true, true); err != nil {
		t.Fatalf("valid user tx failed: %v", err)
	}

	bZeroHash := uBlk.Copy()
	bZeroHash.Hash = types.ZeroHash
	if err := VerifyAccountBlockTransaction(h.ctx(), &chain.AccountBlockTransaction{Block: bZeroHash}, true, true); !errors.Is(err, vmerr.ErrABHashMissing) {
		t.Fatalf("zero hash: got %v, want ErrABHashMissing", err)
	}

	bBadHash := uBlk.Copy()
	bBadHash.Hash[0] ^= 0xff
	if err := VerifyAccountBlockTransaction(h.ctx(), &chain.AccountBlockTransaction{Block: bBadHash}, true, true); !errors.Is(err, vmerr.ErrABHashInvalid) {
		t.Fatalf("bad hash: got %v, want ErrABHashInvalid", err)
	}

	bNoSig := uBlk.Copy()
	bNoSig.Signature = nil
	if err := VerifyAccountBlockTransaction(h.ctx(), &chain.AccountBlockTransaction{Block: bNoSig}, true, true); !errors.Is(err, vmerr.ErrABSignatureMissing) {
		t.Fatalf("missing sig: got %v, want ErrABSignatureMissing", err)
	}

	bNoPub := uBlk.Copy()
	bNoPub.PublicKey = nil
	if err := VerifyAccountBlockTransaction(h.ctx(), &chain.AccountBlockTransaction{Block: bNoPub}, true, true); !errors.Is(err, vmerr.ErrABPublicKeyMissing) {
		t.Fatalf("missing pubkey: got %v, want ErrABPublicKeyMissing", err)
	}

	// Non-32-byte public key MUST return ErrABSignatureInvalid and NEVER panic!
	for _, badLen := range []int{1, 17, 31, 33, 64} {
		bBadPub := uBlk.Copy()
		bBadPub.PublicKey = make([]byte, badLen)
		if err := VerifyAccountBlockTransaction(h.ctx(), &chain.AccountBlockTransaction{Block: bBadPub}, true, true); !errors.Is(err, vmerr.ErrABSignatureInvalid) {
			t.Fatalf("bad pubkey len %d: got %v, want ErrABSignatureInvalid", badLen, err)
		}
	}

	// Valid signature by Alice on a block claiming Bob's address -> ErrABPublicKeyWrongAddress!
	bWrongProd := uBlk.Copy()
	bWrongProd.PublicKey = append([]byte(nil), alice.pub...)
	bWrongProd.Signature = ed25519.Sign(alice.priv, bWrongProd.Hash[:])
	if err := VerifyAccountBlockTransaction(h.ctx(), &chain.AccountBlockTransaction{Block: bWrongProd}, true, true); !errors.Is(err, vmerr.ErrABPublicKeyWrongAddress) {
		t.Fatalf("wrong producer: got %v, want ErrABPublicKeyWrongAddress", err)
	}

	// Non-ContractReceive carrying descendants -> ErrABDescendantMustBeZero.
	bWithDesc := uBlk.Copy()
	bWithDesc.DescendantBlocks = []*nom.AccountBlock{{Height: 1}}
	bWithDesc.Hash = bWithDesc.ComputeHash()
	bWithDesc.Signature = ed25519.Sign(bob.priv, bWithDesc.Hash[:])
	if err := VerifyAccountBlockTransaction(h.ctx(), &chain.AccountBlockTransaction{Block: bWithDesc}, true, true); !errors.Is(err, vmerr.ErrABDescendantMustBeZero) {
		t.Fatalf("user block with descendants: got %v, want ErrABDescendantMustBeZero", err)
	}

	// Build a valid ContractReceive with 2 chained ContractSend descendants:
	// d0 (height 1, prev 0) -> d1 (height 2, prev d0) -> parent (height 3, prev d1).
	d0 := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeContractSend,
		Height:               1,
		PreviousHash:         types.ZeroHash,
		MomentumAcknowledged: m2.Identifier(),
		Address:              types.PlasmaContract,
		ToAddress:            alice.addr,
		Amount:               common.FromUint64(40),
		TokenStandard:        types.QsrTokenStandard,
	}
	d0.Hash = d0.ComputeHash()

	d1 := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeContractSend,
		Height:               2,
		PreviousHash:         d0.Hash,
		MomentumAcknowledged: m2.Identifier(),
		Address:              types.PlasmaContract,
		ToAddress:            bob.addr,
		Amount:               common.FromUint64(60),
		TokenStandard:        types.QsrTokenStandard,
	}
	d1.Hash = d1.ComputeHash()

	cr := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeContractReceive,
		Height:               3,
		PreviousHash:         d1.Hash,
		MomentumAcknowledged: m2.Identifier(),
		Address:              types.PlasmaContract,
		FromBlockHash:        userCall.Hash,
		DescendantBlocks:     []*nom.AccountBlock{d0, d1},
		Data:                 []byte{0, 0, 0, 0, 0, 0, 0, 1},
	}
	cr.Hash = cr.ComputeHash()

	// Both VerifyAccountBlock and VerifyAccountBlockTransaction pass!
	if err := VerifyAccountBlockInMomentum(h.ctx(), cr); err != nil {
		t.Fatalf("valid ContractReceive with 2 descendants failed VerifyAccountBlock: %v", err)
	}
	if err := VerifyAccountBlockTransactionInMomentum(h.ctx(), &chain.AccountBlockTransaction{Block: cr}, vmerr.ContractReceiveRulesHeight); err != nil {
		t.Fatalf("valid ContractReceive with 2 descendants failed VerifyAccountBlockTransaction: %v", err)
	}

	// 14,567,887 Gate: non-zero BasePlasma on ContractReceive.
	crPlasma := cr.Copy()
	crPlasma.BasePlasma = 52_500
	if err := VerifyAccountBlockTransactionInMomentum(h.ctx(), &chain.AccountBlockTransaction{Block: crPlasma}, vmerr.ContractReceiveRulesHeight-1); err != nil {
		t.Fatalf("pre-14,567,887 non-zero BasePlasma on ContractReceive should pass, got %v", err)
	}
	if err := VerifyAccountBlockTransactionInMomentum(h.ctx(), &chain.AccountBlockTransaction{Block: crPlasma}, vmerr.ContractReceiveRulesHeight); !errors.Is(err, vmerr.ErrABPlasmaMustBeZero) {
		t.Fatalf("post-14,567,887 non-zero BasePlasma: got %v, want ErrABPlasmaMustBeZero", err)
	}

	// 14,567,887 Gate: descendant with non-zero ChangesHash / BasePlasma / grandchildren / bad Hash.
	for _, tc := range []struct {
		name      string
		mutate    func(d *nom.AccountBlock)
		wantInner error
	}{
		{"desc_nonzero_plasma", func(d *nom.AccountBlock) { d.BasePlasma = 10 }, vmerr.ErrABPlasmaMustBeZero},
		{"desc_nonzero_changesHash", func(d *nom.AccountBlock) { d.ChangesHash = types.Hash{0xaa} }, nil},
		{"desc_grandchildren", func(d *nom.AccountBlock) {
			d.DescendantBlocks = []*nom.AccountBlock{{Height: 99}}
			d.Hash = d.ComputeHash()
		}, vmerr.ErrABDescendantMustBeZero},
		{"desc_bad_hash", func(d *nom.AccountBlock) { d.Hash[0] ^= 0xff }, vmerr.ErrABHashInvalid},
	} {
		crMut := cr.Copy()
		tc.mutate(crMut.DescendantBlocks[1])
		// Maintain gap-free parent linkage to d1's identifier (Hash, Height) so
		// pre-gate tests isolate contractReceiveRules (hash/plasma/changesHash/grandchildren)
		// from descendant chain contiguity (which is always enforced).
		crMut.PreviousHash = crMut.DescendantBlocks[1].Hash
		crMut.Hash = crMut.ComputeHash()

		// Pre-14,567,887: PASSES!
		if err := VerifyAccountBlockTransactionInMomentum(h.ctx(), &chain.AccountBlockTransaction{Block: crMut}, vmerr.ContractReceiveRulesHeight-1); err != nil {
			t.Fatalf("%s pre-gate should pass, got %v", tc.name, err)
		}
		// Post-14,567,887: FAILS with DescendantVerifyError!
		err := VerifyAccountBlockTransactionInMomentum(h.ctx(), &chain.AccountBlockTransaction{Block: crMut}, vmerr.ContractReceiveRulesHeight)
		if !errors.Is(err, vmerr.ErrABDescendantVerify) || !vmerr.IsValidationError(err) {
			t.Fatalf("%s post-gate: got %v, want DescendantVerifyError", tc.name, err)
		}
		if tc.wantInner != nil && !errors.Is(err, tc.wantInner) {
			t.Fatalf("%s post-gate: expected dual unwrap to %v, got %v", tc.name, tc.wantInner, err)
		}
	}

	// Descendant failing all() (e.g. bad Version) fails under BOTH pre-gate and post-gate with dual unwrap!
	crBadDescVer := cr.Copy()
	crBadDescVer.DescendantBlocks[0].Version = 99
	crBadDescVer.DescendantBlocks[0].Hash = crBadDescVer.DescendantBlocks[0].ComputeHash()
	crBadDescVer.DescendantBlocks[1].PreviousHash = crBadDescVer.DescendantBlocks[0].Hash
	crBadDescVer.DescendantBlocks[1].Hash = crBadDescVer.DescendantBlocks[1].ComputeHash()
	crBadDescVer.PreviousHash = crBadDescVer.DescendantBlocks[1].Hash
	crBadDescVer.Hash = crBadDescVer.ComputeHash()
	err := VerifyAccountBlockTransactionInMomentum(h.ctx(), &chain.AccountBlockTransaction{Block: crBadDescVer}, vmerr.ContractReceiveRulesHeight-1)
	if !errors.Is(err, vmerr.ErrABDescendantVerify) || !errors.Is(err, vmerr.ErrABVersionInvalid) {
		t.Fatalf("descendant bad version: got %v, want DescendantVerifyError(ErrABVersionInvalid)", err)
	}

	// Pre-gate / standalone VerifyAccountBlock matches go-zenon (skips embedded previous()),
	// while post-ContractReceiveRulesHeight VerifyAccountBlockTransaction rejects!
	crGapDesc := cr.Copy()
	crGapDesc.DescendantBlocks[1].Height = 999
	crGapDesc.DescendantBlocks[1].PreviousHash = types.Hash{0xde, 0xad}
	crGapDesc.DescendantBlocks[1].Hash = crGapDesc.DescendantBlocks[1].ComputeHash()
	crGapDesc.Height = 1000
	crGapDesc.PreviousHash = types.Hash{0xbe, 0xef}
	crGapDesc.Hash = crGapDesc.ComputeHash()
	if err := VerifyAccountBlockInMomentum(h.ctx(), crGapDesc); err != nil {
		t.Fatalf("non-contiguous descendants VerifyAccountBlock (go-zenon parity): got %v, want nil", err)
	}
	if err := VerifyAccountBlockTransactionInMomentum(h.ctx(), &chain.AccountBlockTransaction{Block: crGapDesc}, vmerr.ContractReceiveRulesHeight-1); err != nil {
		t.Fatalf("non-contiguous descendants pre-gate VerifyAccountBlockTransaction: got %v, want nil", err)
	}
	if err := VerifyAccountBlockTransactionInMomentum(h.ctx(), &chain.AccountBlockTransaction{Block: crGapDesc}, vmerr.ContractReceiveRulesHeight); !errors.Is(err, vmerr.ErrABDescendantVerify) || !errors.Is(err, vmerr.ErrABPreviousMissing) {
		t.Fatalf("non-contiguous descendants VerifyAccountBlockTransaction: got %v, want DescendantVerifyError(ErrABPreviousMissing)", err)
	}

	// Contiguous d0->d1, but parent PreviousHash does not link to d1 -> post-gate ErrABPreviousMissing!
	crBrokenParentLink := cr.Copy()
	crBrokenParentLink.PreviousHash = types.Hash{0xfa, 0xce}
	crBrokenParentLink.Hash = crBrokenParentLink.ComputeHash()
	if err := VerifyAccountBlockInMomentum(h.ctx(), crBrokenParentLink); err != nil {
		t.Fatalf("broken parent->lastDesc link VerifyAccountBlock (go-zenon parity): got %v, want nil", err)
	}
	if err := VerifyAccountBlockTransactionInMomentum(h.ctx(), &chain.AccountBlockTransaction{Block: crBrokenParentLink}, vmerr.ContractReceiveRulesHeight); !errors.Is(err, vmerr.ErrABPreviousMissing) {
		t.Fatalf("broken parent->lastDesc link VerifyAccountBlockTransaction: got %v, want ErrABPreviousMissing", err)
	}

	// Parent spoofing block.Previous() == frontier (Height=1, Prev=0) while carrying attached descendants:
	crSpoofFrontier := cr.Copy()
	crSpoofFrontier.Height = 1
	crSpoofFrontier.PreviousHash = types.ZeroHash
	crSpoofFrontier.DescendantBlocks = []*nom.AccountBlock{
		{
			Version:              1,
			ChainIdentifier:      1,
			BlockType:            nom.BlockTypeContractSend,
			Height:               50,
			PreviousHash:         types.Hash{0xaa},
			MomentumAcknowledged: m2.Identifier(),
			Address:              types.PlasmaContract,
			ToAddress:            alice.addr,
		},
	}
	crSpoofFrontier.DescendantBlocks[0].Hash = crSpoofFrontier.DescendantBlocks[0].ComputeHash()
	crSpoofFrontier.Hash = crSpoofFrontier.ComputeHash()
	if err := VerifyAccountBlockInMomentum(h.ctx(), crSpoofFrontier); !errors.Is(err, vmerr.ErrABPreviousMissing) {
		t.Fatalf("parent-frontier spoof with unlinked descendant VerifyAccountBlock: got %v, want ErrABPreviousMissing", err)
	}
	if err := VerifyAccountBlockTransactionInMomentum(h.ctx(), &chain.AccountBlockTransaction{Block: crSpoofFrontier}, vmerr.ContractReceiveRulesHeight); !errors.Is(err, vmerr.ErrABPreviousMissing) {
		t.Fatalf("parent-frontier spoof with unlinked descendant VerifyAccountBlockTransaction: got %v, want ErrABPreviousMissing", err)
	}

	// Parent spoofing Height=1, Prev=0 with d0 at Height=1, Prev=0 (d0 links to frontier,
	// so getContext finds store, then contiguity catches parent.Previous() != d0.Identifier())!
	crSpoofLinkedD0 := cr.Copy()
	crSpoofLinkedD0.Height = 1
	crSpoofLinkedD0.PreviousHash = types.ZeroHash
	crSpoofLinkedD0.DescendantBlocks = []*nom.AccountBlock{d0.Copy()}
	crSpoofLinkedD0.Hash = crSpoofLinkedD0.ComputeHash()
	if err := VerifyAccountBlockInMomentum(h.ctx(), crSpoofLinkedD0); err != nil {
		t.Fatalf("parent-frontier spoof with linked d0 VerifyAccountBlock (go-zenon parity): got %v, want nil", err)
	}
	if err := VerifyAccountBlockTransactionInMomentum(h.ctx(), &chain.AccountBlockTransaction{Block: crSpoofLinkedD0}, vmerr.ContractReceiveRulesHeight); !errors.Is(err, vmerr.ErrABPreviousMissing) {
		t.Fatalf("parent-frontier spoof with linked d0 VerifyAccountBlockTransaction: got %v, want ErrABPreviousMissing", err)
	}
}

func TestPreverifiedBlockParityAndPrecedence(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	m2 := h.commitNextMomentum(1_700_000_010, 1, 0, 0, nil, nil)

	alice := makeKeypair(0x61)
	bob := makeKeypair(0x62)

	validBlk := makeUserSend(alice, bob.addr, 1, types.ZeroHash, m2.Identifier(), 10, types.ZnnTokenStandard, nil)
	validBlk.Difficulty = 8
	nonce, err := pow.MinePoWNonce(context.Background(), validBlk.Address, validBlk.PreviousHash, validBlk.Difficulty)
	if err != nil {
		t.Fatalf("MinePoWNonce: %v", err)
	}
	validBlk.Nonce = nonce
	signAccountBlock(validBlk, alice)

	// Multi-fault scenarios: Stage-2 PreverifiedBlock MUST yield 100% identical
	// error verdicts and precedence to direct uncached verification!
	cases := []struct {
		name  string
		build func() *nom.AccountBlock
	}{
		{"valid", func() *nom.AccountBlock { return validBlk.Copy() }},
		{"bad_version_and_bad_pow", func() *nom.AccountBlock {
			b := validBlk.Copy()
			b.Version = 0
			b.Difficulty = 1_000_000
			b.Nonce = nom.Nonce{}
			return b
		}},
		{"bad_hash_and_missing_sig", func() *nom.AccountBlock {
			b := validBlk.Copy()
			b.Hash[0] ^= 1
			b.Signature = nil
			return b
		}},
		{"bad_sig_only", func() *nom.AccountBlock {
			b := validBlk.Copy()
			b.Signature[0] ^= 0xff
			return b
		}},
		{"valid_sig_wrong_producer", func() *nom.AccountBlock {
			b := validBlk.Copy()
			b.PublicKey = append([]byte(nil), bob.pub...)
			b.Signature = ed25519.Sign(bob.priv, b.Hash[:])
			return b
		}},
		{"bad_pow_only", func() *nom.AccountBlock {
			b := validBlk.Copy()
			b.Difficulty = 1_000_000
			b.Nonce = nom.Nonce{}
			return b
		}},
	}

	for _, tc := range cases {
		blk := tc.build()
		pv := PreverifyAccountBlock(blk)
		baseCtx := h.ctx()
		pvCtx := baseCtx.WithPreverified(pv)

		gotDirectAB := VerifyAccountBlock(baseCtx, blk, true)
		gotCachedAB := VerifyAccountBlock(pvCtx, blk, true)
		if !errorsEqual(gotDirectAB, gotCachedAB) {
			t.Fatalf("%s VerifyAccountBlock parity mismatch: direct=%v cached=%v", tc.name, gotDirectAB, gotCachedAB)
		}

		tx := &chain.AccountBlockTransaction{Block: blk}
		gotDirectTx := VerifyAccountBlockTransaction(baseCtx, tx, true, true)
		gotCachedTx := VerifyAccountBlockTransaction(pvCtx, tx, true, true)
		if !errorsEqual(gotDirectTx, gotCachedTx) {
			t.Fatalf("%s VerifyAccountBlockTransaction parity mismatch: direct=%v cached=%v", tc.name, gotDirectTx, gotCachedTx)
		}
	}

	// Prove cache is actually consulted on the exact bound *AccountBlock pointer & matching snapshots.
	tampered := validBlk.Copy()
	tampered.Signature[0] ^= 0xff
	if err := VerifyAccountBlockTransaction(h.ctx(), &chain.AccountBlockTransaction{Block: tampered}, true, true); !errors.Is(err, vmerr.ErrABSignatureInvalid) {
		t.Fatalf("expected tampered sig to fail without cache, got %v", err)
	}
	syntheticPV := &PreverifiedBlock{
		Block:        tampered,
		BlockHash:    tampered.Hash,
		ValidMask:    PreverifyHash | PreverifySig | PreverifyPoW,
		HashOK:       true,
		SigOK:        true,
		PoWOK:        true,
		hashSnap:     newAccountBlockHashSnapshot(tampered),
		pubKeySnap:   append([]byte(nil), tampered.PublicKey...),
		sigSnap:      append([]byte(nil), tampered.Signature...),
		addrSnap:     tampered.Address,
		prevHashSnap: tampered.PreviousHash,
		diffSnap:     tampered.Difficulty,
		nonceSnap:    tampered.Nonce,
	}
	if err := VerifyAccountBlockTransaction(h.ctx().WithPreverified(syntheticPV), &chain.AccountBlockTransaction{Block: tampered}, true, true); err != nil {
		t.Fatalf("expected bound synthetic PreverifiedBlock to short-circuit sig check, got %v", err)
	}

	// Regression #121-2: PreverifiedBlock MUST NOT be reused on a .Copy() carrying
	// the same Hash with a forged Signature, forged PublicKey, or tampered Nonce/Difficulty,
	// NOR after in-place mutation of Signature/Nonce!
	origPV := PreverifyAccountBlock(validBlk)
	pvCtx := h.ctx().WithPreverified(origPV)

	copyBadSig := validBlk.Copy()
	copyBadSig.Signature[0] ^= 0xff
	if err := VerifyAccountBlockTransaction(pvCtx, &chain.AccountBlockTransaction{Block: copyBadSig}, true, true); !errors.Is(err, vmerr.ErrABSignatureInvalid) {
		t.Fatalf("copy with flipped Signature must NOT reuse PreverifiedBlock: got %v, want ErrABSignatureInvalid", err)
	}

	copyBadPub := validBlk.Copy()
	copyBadPub.PublicKey = make([]byte, 17)
	if err := VerifyAccountBlockTransaction(pvCtx, &chain.AccountBlockTransaction{Block: copyBadPub}, true, true); !errors.Is(err, vmerr.ErrABSignatureInvalid) {
		t.Fatalf("copy with forged 17B PublicKey must NOT reuse PreverifiedBlock: got %v, want ErrABSignatureInvalid", err)
	}

	// Same Hash, tampered Difficulty/Nonce in VerifyAccountBlock (which does not check Hash):
	copyBadPoW := validBlk.Copy()
	copyBadPoW.Difficulty = 1_000_000
	copyBadPoW.Nonce = nom.Nonce{}
	if pow.CheckPoWNonce(copyBadPoW) {
		copyBadPoW.Nonce.Data[0] = 1
	}
	if err := VerifyAccountBlock(pvCtx, copyBadPoW, true); !errors.Is(err, vmerr.ErrABPoWInvalid) {
		t.Fatalf("copy with tampered Difficulty/Nonce and same Hash must NOT reuse PreverifiedBlock: got %v, want ErrABPoWInvalid", err)
	}

	// In-place mutation of Signature/PoW on the SAME pointer after PreverifyAccountBlock:
	inPlace := validBlk.Copy()
	inPlacePV := PreverifyAccountBlock(inPlace)
	inPlaceCtx := h.ctx().WithPreverified(inPlacePV)
	inPlace.Signature[0] ^= 0xff
	if err := VerifyAccountBlockTransaction(inPlaceCtx, &chain.AccountBlockTransaction{Block: inPlace}, true, true); !errors.Is(err, vmerr.ErrABSignatureInvalid) {
		t.Fatalf("in-place Signature flip after PreverifyAccountBlock must fail: got %v, want ErrABSignatureInvalid", err)
	}
	inPlace.Difficulty = 1_000_000
	inPlace.Nonce = nom.Nonce{}
	if pow.CheckPoWNonce(inPlace) {
		inPlace.Nonce.Data[0] = 1
	}
	if err := VerifyAccountBlock(inPlaceCtx, inPlace, true); !errors.Is(err, vmerr.ErrABPoWInvalid) {
		t.Fatalf("in-place PoW tamper after PreverifyAccountBlock must fail: got %v, want ErrABPoWInvalid", err)
	}
}

func errorsEqual(a, b error) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Error() == b.Error()
}

// -----------------------------------------------------------------------------
// 4. MomentumStatic (PR #350), Momentum (1..10, DP Pricing, Forged BasePlasma)
//    & MomentumTransaction
// -----------------------------------------------------------------------------

func TestMomentumStaticPR350(t *testing.T) {
	t.Parallel()
	kp := makeKeypair(0x71)
	m := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		Height:          2,
		PreviousHash:    types.Hash{1},
		TimestampUnix:   1_700_000_010,
		ChangesHash:     storage.NewPatch().PatchHash(),
	}
	signMomentum(m, kp)

	if err := VerifyMomentumStatic(m); err != nil {
		t.Fatalf("valid MomentumStatic failed: %v", err)
	}
	if err := VerifyMomentumStatic(nil); !errors.Is(err, vmerr.ErrMMissing) || !vmerr.IsValidationError(err) {
		t.Fatalf("nil momentum: got %v, want ErrMMissing", err)
	}

	mBadHash := m.Copy()
	mBadHash.Hash[0] ^= 1
	if err := VerifyMomentumStatic(mBadHash); !errors.Is(err, vmerr.ErrMHashInvalid) {
		t.Fatalf("bad hash: got %v, want ErrMHashInvalid", err)
	}

	mNoSig := m.Copy()
	mNoSig.Signature = nil
	if err := VerifyMomentumStatic(mNoSig); !errors.Is(err, vmerr.ErrMSignatureMissing) {
		t.Fatalf("missing sig: got %v, want ErrMSignatureMissing", err)
	}

	mNoPub := m.Copy()
	mNoPub.PublicKey = nil
	if err := VerifyMomentumStatic(mNoPub); !errors.Is(err, vmerr.ErrMPublicKeyMissing) {
		t.Fatalf("missing pubkey: got %v, want ErrMPublicKeyMissing", err)
	}

	// PR #350: ANY non-32-byte PublicKey MUST return ErrMSignatureInvalid (NEVER ErrVerifierInternal or panic!).
	for _, badLen := range []int{1, 15, 31, 33, 64, 128} {
		mBadPub := m.Copy()
		mBadPub.PublicKey = make([]byte, badLen)
		err := VerifyMomentumStatic(mBadPub)
		if !errors.Is(err, vmerr.ErrMSignatureInvalid) {
			t.Fatalf("PR #350 pubkey len %d: got %v, want ErrMSignatureInvalid", badLen, err)
		}
		if errors.Is(err, vmerr.ErrVerifierInternal) || !vmerr.IsValidationError(err) {
			t.Fatalf("PR #350 pubkey len %d MUST be a validation verdict, never ErrVerifierInternal", badLen)
		}
	}

	// PreverifiedMomentum parity & cache-poisoning regression (#121-2).
	pm := PreverifyMomentum(m)
	if err := VerifyMomentumStaticWithPreverified(m, pm); err != nil {
		t.Fatalf("PreverifiedMomentum valid failed: %v", err)
	}
	mBadSig := m.Copy()
	mBadSig.Signature[0] ^= 0xff
	if err := VerifyMomentumStaticWithPreverified(mBadSig, PreverifyMomentum(mBadSig)); !errors.Is(err, vmerr.ErrMSignatureInvalid) {
		t.Fatalf("PreverifiedMomentum bad sig: got %v", err)
	}
	// Passing original m's PreverifiedMomentum to a .Copy() with flipped Signature or bad PublicKey MUST NOT bypass!
	if err := VerifyMomentumStaticWithPreverified(mBadSig, pm); !errors.Is(err, vmerr.ErrMSignatureInvalid) {
		t.Fatalf("PreverifiedMomentum reused on .Copy() with flipped Signature: got %v, want ErrMSignatureInvalid", err)
	}
	mCopyBadPub := m.Copy()
	mCopyBadPub.PublicKey = []byte{1, 2, 3}
	if err := VerifyMomentumStaticWithPreverified(mCopyBadPub, pm); !errors.Is(err, vmerr.ErrMSignatureInvalid) {
		t.Fatalf("PreverifiedMomentum reused on .Copy() with bad PublicKey: got %v, want ErrMSignatureInvalid", err)
	}
	// In-place mutation of m.Signature after PreverifyMomentum MUST NOT bypass!
	mInPlace := m.Copy()
	pmInPlace := PreverifyMomentum(mInPlace)
	mInPlace.Signature[0] ^= 0xff
	if err := VerifyMomentumStaticWithPreverified(mInPlace, pmInPlace); !errors.Is(err, vmerr.ErrMSignatureInvalid) {
		t.Fatalf("PreverifiedMomentum after in-place Signature flip: got %v, want ErrMSignatureInvalid", err)
	}
}

func TestVerifyMomentumPreDPAndPostDPDynamicPlasma(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	m1, _ := h.mp.Frontier()
	now := uint64(1_700_000_020)

	// Step 1..8 basic checks on pre-DP candidate height 2.
	cand := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		PreviousHash:    m1.Hash,
		Height:          2,
		TimestampUnix:   1_700_000_010,
		ChangesHash:     storage.NewPatch().PatchHash(),
	}
	signMomentum(cand, h.producer)
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: cand}, now); err != nil {
		t.Fatalf("valid pre-DP empty momentum failed: %v", err)
	}

	// Height == 1 -> ErrMNotGenesis.
	cGen := cand.Copy()
	cGen.Height = 1
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: cGen}, now); !errors.Is(err, vmerr.ErrMNotGenesis) {
		t.Fatalf("Height==1: got %v, want ErrMNotGenesis", err)
	}

	// PreviousHash == Zero -> ErrMPrevHashMissing.
	cZeroPrev := cand.Copy()
	cZeroPrev.PreviousHash = types.ZeroHash
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: cZeroPrev}, now); !errors.Is(err, vmerr.ErrMPrevHashMissing) {
		t.Fatalf("PrevHash==0: got %v, want ErrMPrevHashMissing", err)
	}

	// Missing parent -> ErrMPreviousMissing.
	cMissPrev := cand.Copy()
	cMissPrev.PreviousHash = types.Hash{0xee}
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: cMissPrev}, now); !errors.Is(err, vmerr.ErrMPreviousMissing) {
		t.Fatalf("missing parent: got %v, want ErrMPreviousMissing", err)
	}

	// Historical swap: Momentum emits ErrABChainIdentifierMissing / ErrABChainIdentifierMismatch!
	cChain0 := cand.Copy()
	cChain0.ChainIdentifier = 0
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: cChain0}, now); !errors.Is(err, vmerr.ErrABChainIdentifierMissing) {
		t.Fatalf("ChainId==0: got %v, want ErrABChainIdentifierMissing (historical swap)", err)
	}
	cChainBad := cand.Copy()
	cChainBad.ChainIdentifier = 42
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: cChainBad}, now); !errors.Is(err, vmerr.ErrABChainIdentifierMismatch) {
		t.Fatalf("ChainId==42: got %v, want ErrABChainIdentifierMismatch (historical swap)", err)
	}

	// Version checks.
	cVer0 := cand.Copy()
	cVer0.Version = 0
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: cVer0}, now); !errors.Is(err, vmerr.ErrMVersionMissing) {
		t.Fatalf("Version==0: got %v, want ErrMVersionMissing", err)
	}
	cVer2PreDP := cand.Copy()
	cVer2PreDP.Version = 2
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: cVer2PreDP}, now); !errors.Is(err, vmerr.ErrMVersionInvalid) {
		t.Fatalf("Version==2 pre-DP: got %v, want ErrMVersionInvalid", err)
	}

	// Timestamp checks (missing, > now+10s, == now+10s ok, <= prev).
	cTs0 := cand.Copy()
	cTs0.TimestampUnix = 0
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: cTs0}, now); !errors.Is(err, vmerr.ErrMTimestampMissing) {
		t.Fatalf("Timestamp==0: got %v, want ErrMTimestampMissing", err)
	}
	cTsFuture := cand.Copy()
	cTsFuture.TimestampUnix = now + 11
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: cTsFuture}, now); !errors.Is(err, vmerr.ErrMTimestampInTheFuture) {
		t.Fatalf("Timestamp==now+11: got %v, want ErrMTimestampInTheFuture", err)
	}
	cTsEdge := cand.Copy()
	cTsEdge.TimestampUnix = now + 10
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: cTsEdge}, now); err != nil {
		t.Fatalf("Timestamp==now+10 should pass, got %v", err)
	}
	cTsOld := cand.Copy()
	cTsOld.TimestampUnix = m1.TimestampUnix
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: cTsOld}, now); !errors.Is(err, vmerr.ErrMTimestampNotIncreasing) {
		t.Fatalf("Timestamp==prev: got %v, want ErrMTimestampNotIncreasing", err)
	}

	// Non-empty Data or v1 non-zero prices -> ErrMDataMustBeZero.
	cData := cand.Copy()
	cData.Data = []byte{1}
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: cData}, now); !errors.Is(err, vmerr.ErrMDataMustBeZero) {
		t.Fatalf("Data!=empty: got %v, want ErrMDataMustBeZero", err)
	}
	cV1Price := cand.Copy()
	cV1Price.NextFusionPrice = 1000
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: cV1Price}, now); !errors.Is(err, vmerr.ErrMDataMustBeZero) {
		t.Fatalf("v1 NextFusionPrice!=0: got %v, want ErrMDataMustBeZero", err)
	}

	// Pre-DP maxContent = 100: 101 headers rejected with ErrMContentTooBig!
	cTooManyPreDP := cand.Copy()
	cTooManyPreDP.Content = make(nom.MomentumContent, 101)
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: cTooManyPreDP}, now); !errors.Is(err, vmerr.ErrMContentTooBig) {
		t.Fatalf("pre-DP 101 headers: got %v, want ErrMContentTooBig", err)
	}

	// Activate DynamicPlasmaSpork at height 3 with custom PlasmaVariables stored at [0x03].
	customVars := pow.PlasmaVariables{
		MaxBasePlasmaInMomentum: 210_000, // maxContent = 10, maxContractBlocks = 4
		FusedPlasmaTarget:       105_000,
		PowPlasmaTarget:         105_000,
		MaxPriceChangePercent:   10,
		PriceChangeDenominator:  20,
	}
	h.commitNextMomentum(1_700_000_010, 1, 0, 0, nil, func(ms *chain.MomentumStore) {
		writeSpork(t, ms, types.DynamicPlasmaSpork, "DynamicPlasmaSpork", true, 3)
		if err := ms.GetAccountStore(types.PlasmaContract).SetStorage(plasmaVariablesStorageKey, customVars.EncodeABI()); err != nil {
			t.Fatalf("SetStorage PlasmaVariables: %v", err)
		}
	})
	// Height 3 is first DP-enforced momentum (v2) with elevated prices pF=2000, pW=1500.
	m3 := h.commitNextMomentum(1_700_000_020, 2, 2_000, 1_500, nil, nil)

	alice := makeKeypair(0x81)
	bob := makeKeypair(0x82)

	// Build 2 contiguous user blocks for alice acknowledging m3:
	// - b1: user-to-user send, empty Data -> canonicalBase = 21,000.
	//   At pF=2000, pW=1500: required FusedPlasma if pure fusion = 21,000 * 2000 / 1000 = 42,000.
	//   Set FusedPlasma = 42,000, Difficulty = 0 -> (bf=21,000, bw=0).
	b1 := makeUserSend(alice, bob.addr, 1, types.ZeroHash, m3.Identifier(), 100, types.ZnnTokenStandard, nil)
	b1.FusedPlasma = 42_000
	signAccountBlock(b1, alice)

	// - b2: user-to-user send, empty Data -> canonicalBase = 21,000.
	//   Pure PoW: required PoW plasma = 21,000 * 1500 / 1000 = 31,500 -> Difficulty = 31,500 * 1,500 = 47,250,000.
	b2 := makeUserSend(alice, bob.addr, 2, b1.Hash, m3.Identifier(), 200, types.ZnnTokenStandard, nil)
	b2.Difficulty = 31_500 * pow.PoWDifficultyPerPlasma
	signAccountBlock(b2, alice)

	wantNextF := pow.NextResourcePrice(2_000, 21_000, customVars.FusedPlasmaTarget, customVars)
	wantNextW := pow.NextResourcePrice(1_500, 21_000, customVars.PowPlasmaTarget, customVars)

	dpBlocks := []*nom.AccountBlock{b1, b2}
	dpMom := &nom.Momentum{
		Version:         2,
		ChainIdentifier: 1,
		PreviousHash:    m3.Hash,
		Height:          4,
		TimestampUnix:   1_700_000_030,
		Content:         nom.NewMomentumContent(dpBlocks),
		ChangesHash:     storage.NewPatch().PatchHash(),
		NextFusionPrice: wantNextF,
		NextWorkPrice:   wantNextW,
	}
	signMomentum(dpMom, h.producer)
	dpNow := uint64(1_700_000_035)

	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: dpMom, AccountBlocks: dpBlocks}, dpNow); err != nil {
		t.Fatalf("valid post-DP momentum failed: %v", err)
	}

	// Post-DP Version == 1 -> ErrMVersionInvalid.
	mBadVer := dpMom.Copy()
	mBadVer.Version = 1
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: mBadVer, AccountBlocks: dpBlocks}, dpNow); !errors.Is(err, vmerr.ErrMVersionInvalid) {
		t.Fatalf("post-DP v1: got %v, want ErrMVersionInvalid", err)
	}

	// Post-DP price < 1000 -> ErrMMinimumValueInvalid.
	mLowPrice := dpMom.Copy()
	mLowPrice.NextFusionPrice = 999
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: mLowPrice, AccountBlocks: dpBlocks}, dpNow); !errors.Is(err, vmerr.ErrMMinimumValueInvalid) {
		t.Fatalf("post-DP price 999: got %v, want ErrMMinimumValueInvalid", err)
	}

	// CRITICAL SECURITY TEST: Forged wire BasePlasma = 1 CANNOT bypass ValidPrice!
	forgedB1 := b1.Copy()
	forgedB1.BasePlasma = 1       // forged tiny wire BasePlasma!
	forgedB1.FusedPlasma = 41_999 // 1 unit below required 42,000 for canonicalBase=21,000!
	signAccountBlock(forgedB1, alice)
	forgedB2 := b2.Copy()
	forgedB2.PreviousHash = forgedB1.Hash
	signAccountBlock(forgedB2, alice)
	forgedBlocks := []*nom.AccountBlock{forgedB1, forgedB2}
	forgedMom := dpMom.Copy()
	forgedMom.Content = nom.NewMomentumContent(forgedBlocks)
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: forgedMom, AccountBlocks: forgedBlocks}, dpNow); !errors.Is(err, vmerr.ErrMBlockPriceTooSmall) {
		t.Fatalf("forged wire BasePlasma=1 must be rejected with ErrMBlockPriceTooSmall, got %v", err)
	}

	// Wrong NextFusionPrice -> ErrMFusionPriceMismatch; wrong NextWorkPrice -> ErrMWorkPriceMismatch.
	mBadFusion := dpMom.Copy()
	mBadFusion.NextFusionPrice = wantNextF + 1
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: mBadFusion, AccountBlocks: dpBlocks}, dpNow); !errors.Is(err, vmerr.ErrMFusionPriceMismatch) {
		t.Fatalf("bad NextFusionPrice: got %v, want ErrMFusionPriceMismatch", err)
	}
	mBadWork := dpMom.Copy()
	mBadWork.NextWorkPrice = wantNextW + 1
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: mBadWork, AccountBlocks: dpBlocks}, dpNow); !errors.Is(err, vmerr.ErrMWorkPriceMismatch) {
		t.Fatalf("bad NextWorkPrice: got %v, want ErrMWorkPriceMismatch", err)
	}

	// Exceeding MaxContractBlocks (210_000 / 52_500 = 4) with 5 contract blocks -> ErrMContractBlocksTooMany!
	var contractBlks []*nom.AccountBlock
	prevCHash := types.ZeroHash
	for i := uint64(1); i <= 5; i++ {
		cb := &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      1,
			BlockType:            nom.BlockTypeContractReceive,
			Height:               i,
			PreviousHash:         prevCHash,
			MomentumAcknowledged: m3.Identifier(),
			Address:              types.PlasmaContract,
			FromBlockHash:        types.Hash{byte(i)},
		}
		cb.Hash = cb.ComputeHash()
		prevCHash = cb.Hash
		contractBlks = append(contractBlks, cb)
	}
	mTooManyContracts := dpMom.Copy()
	mTooManyContracts.Content = nom.NewMomentumContent(contractBlks)
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: mTooManyContracts, AccountBlocks: contractBlks}, dpNow); !errors.Is(err, vmerr.ErrMContractBlocksTooMany) {
		t.Fatalf("5 contract blocks (max 4): got %v, want ErrMContractBlocksTooMany", err)
	}

	// Exceeding MaxBasePlasmaInMomentum (210_000) with 5 user blocks * 52,500 (Token.Burn) = 262,500 > 210,000 -> ErrMContentTooBig!
	var heavyBlks []*nom.AccountBlock
	prevUHash := types.ZeroHash
	for i := uint64(1); i <= 5; i++ {
		ub := makeUserSend(alice, types.TokenContract, i, prevUHash, m3.Identifier(), 10, types.ZnnTokenStandard, vmerr.TokenBurnSelector[:])
		ub.FusedPlasma = 52_500 * 2 // valid price at pF=2000
		signAccountBlock(ub, alice)
		prevUHash = ub.Hash
		heavyBlks = append(heavyBlks, ub)
	}
	mOverPlasma := dpMom.Copy()
	mOverPlasma.Content = nom.NewMomentumContent(heavyBlks)
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: mOverPlasma, AccountBlocks: heavyBlks}, dpNow); !errors.Is(err, vmerr.ErrMContentTooBig) {
		t.Fatalf("total base plasma 262,500 > 210,000: got %v, want ErrMContentTooBig", err)
	}

	// Per-address contiguity gap (b2 skips b1) -> ErrABPreviousMissing!
	gapBlocks := []*nom.AccountBlock{b2}
	gapMom := dpMom.Copy()
	gapMom.Content = nom.NewMomentumContent(gapBlocks)
	gapMom.NextFusionPrice = pow.NextResourcePrice(2_000, 0, customVars.FusedPlasmaTarget, customVars)
	gapMom.NextWorkPrice = pow.NextResourcePrice(1_500, 21_000, customVars.PowPlasmaTarget, customVars)
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: gapMom, AccountBlocks: gapBlocks}, dpNow); !errors.Is(err, vmerr.ErrABPreviousMissing) {
		t.Fatalf("per-address gap: got %v, want ErrABPreviousMissing", err)
	}

	// Step 10: Stale acknowledgement inside momentum -> ErrMStaleAcknowledgement!
	staleBlk := makeUserSend(alice, bob.addr, 1, types.ZeroHash, m1.Identifier(), 10, types.ZnnTokenStandard, nil)
	staleBlk.FusedPlasma = 42_000
	signAccountBlock(staleBlk, alice)
	staleBlocks := []*nom.AccountBlock{staleBlk}
	staleMom := dpMom.Copy()
	staleMom.Content = nom.NewMomentumContent(staleBlocks)
	staleMom.NextFusionPrice = pow.NextResourcePrice(2_000, 21_000, customVars.FusedPlasmaTarget, customVars)
	staleMom.NextWorkPrice = pow.NextResourcePrice(1_500, 0, customVars.PowPlasmaTarget, customVars)
	if err := VerifyMomentum(h.ctx(), &nom.DetailedMomentum{Momentum: staleMom, AccountBlocks: staleBlocks}, dpNow); !errors.Is(err, vmerr.ErrMStaleAcknowledgement) {
		t.Fatalf("stale MA in momentum: got %v, want ErrMStaleAcknowledgement", err)
	}

	// Cumulative Protobuf size cap boundary (exact MaxMomentumContentBytes check; default 8_388_608).
	if h.params.Config().MaxMomentumContentBytes != 8_388_608 {
		t.Fatalf("default MaxMomentumContentBytes = %d, want 8388608", h.params.Config().MaxMomentumContentBytes)
	}
	raw1, err := b1.SerializeProto()
	if err != nil {
		t.Fatalf("SerializeProto b1: %v", err)
	}
	raw2, err := b2.SerializeProto()
	if err != nil {
		t.Fatalf("SerializeProto b2: %v", err)
	}
	exactLen := len(raw1) + len(raw2)
	exactParams, err := h.params.With(func(c *common.ProtocolParamsConfig) {
		c.MaxMomentumContentBytes = exactLen
	})
	if err != nil {
		t.Fatalf("exactParams: %v", err)
	}
	if err := VerifyMomentum(NewPoolContext(h.mp, h.ap, exactParams), &nom.DetailedMomentum{Momentum: dpMom, AccountBlocks: dpBlocks}, dpNow); err != nil {
		t.Fatalf("exact cumulative Protobuf cap (%d B) should pass, got %v", exactLen, err)
	}
	tightParams, err := h.params.With(func(c *common.ProtocolParamsConfig) {
		c.MaxMomentumContentBytes = exactLen - 1
	})
	if err != nil {
		t.Fatalf("tightParams: %v", err)
	}
	if err := VerifyMomentum(NewPoolContext(h.mp, h.ap, tightParams), &nom.DetailedMomentum{Momentum: dpMom, AccountBlocks: dpBlocks}, dpNow); !errors.Is(err, vmerr.ErrMContentTooBig) {
		t.Fatalf("exceeding cumulative Protobuf cap (%d > %d): got %v, want ErrMContentTooBig", exactLen, exactLen-1, err)
	}
}

type stubSealVerifier struct {
	err error
}

func (s stubSealVerifier) VerifySeal(*chain.MomentumStore, *nom.Momentum) error { return s.err }
func (s stubSealVerifier) MaxReorgDepth(uint64, uint64) uint64                  { return 30 }

func TestVerifyMomentumTransaction(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	m1, _ := h.mp.Frontier()

	patch := storage.NewPatch()
	patch.Put([]byte{0x08, 0x01}, make([]byte, 32))

	m2 := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		PreviousHash:    m1.Hash,
		Height:          2,
		TimestampUnix:   1_700_000_010,
		ChangesHash:     patch.PatchHash(),
	}
	signMomentum(m2, h.producer)

	tx := &chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m2},
		Changes:  patch,
	}

	// Valid transaction passes.
	if err := VerifyMomentumTransaction(h.ctx(), tx, stubSealVerifier{err: nil}); err != nil {
		t.Fatalf("valid MomentumTransaction failed: %v", err)
	}

	// Step 1: ChangesHash mismatch takes precedence over bad signature!
	badChangesM := m2.Copy()
	badChangesM.ChangesHash[0] ^= 0xff
	badChangesM.Signature = nil
	if err := VerifyMomentumTransaction(h.ctx(), &chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: badChangesM},
		Changes:  patch,
	}, stubSealVerifier{err: nil}); !errors.Is(err, vmerr.ErrMChangesHashInvalid) {
		t.Fatalf("bad ChangesHash: got %v, want ErrMChangesHashInvalid", err)
	}

	// Step 2: MomentumStatic bad pubkey length -> ErrMSignatureInvalid (PR #350).
	badPubM := m2.Copy()
	badPubM.PublicKey = []byte{1, 2, 3}
	if err := VerifyMomentumTransaction(h.ctx(), &chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: badPubM},
		Changes:  patch,
	}, stubSealVerifier{err: nil}); !errors.Is(err, vmerr.ErrMSignatureInvalid) {
		t.Fatalf("PR #350 MomentumTransaction: got %v, want ErrMSignatureInvalid", err)
	}

	// Step 3: SealVerifier rejects producer -> vmerr.ErrMProducerInvalid (validation == true).
	if err := VerifyMomentumTransaction(h.ctx(), tx, stubSealVerifier{err: engine.ErrMProducerInvalid}); !errors.Is(err, vmerr.ErrMProducerInvalid) || !vmerr.IsValidationError(err) {
		t.Fatalf("producer invalid: got %v, want vmerr.ErrMProducerInvalid", err)
	}

	// Step 3: SealVerifier internal DB fault -> ErrVerifierInternal (validation == false).
	dbFault := errors.New("storage read error")
	err := VerifyMomentumTransaction(h.ctx(), tx, stubSealVerifier{err: dbFault})
	if !errors.Is(err, vmerr.ErrVerifierInternal) || vmerr.IsValidationError(err) {
		t.Fatalf("seal internal error: got %v, want non-validation ErrVerifierInternal", err)
	}
}
