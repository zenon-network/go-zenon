package pipeline_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/points"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/protocol/pipeline"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

const testGenesisTs uint64 = 1_700_000_000

type testKey struct {
	pub  ed25519.PublicKey
	priv ed25519.PrivateKey
	addr types.Address
}

func makeKey(seedByte byte) testKey {
	var seed [ed25519.SeedSize]byte
	seed[0] = 0x42
	seed[31] = seedByte
	priv := ed25519.NewKeyFromSeed(seed[:])
	pub := priv.Public().(ed25519.PublicKey)
	return testKey{
		pub:  pub,
		priv: priv,
		addr: types.PubKeyToAddress(pub),
	}
}

type testNode struct {
	nomEng   storage.KVEngine
	nomStore *storage.VersionedStore
	hotCache *storage.HotStateCache
	cacheEng storage.KVEngine
	cc       *cache.ChainCache
	ap       *chain.AccountPool
	mp       *chain.MomentumPool
	sup      *supervisor.Supervisor
	mvm      *supervisor.MomentumVM
	params   *common.ProtocolParams
	clock    *common.MockClock
	genesis  *nom.Momentum
	producer testKey
	sporkKey testKey
}

func newTestNode(t testing.TB, funded []testKey) *testNode {
	t.Helper()
	return newTestNodeWithEngines(t, funded, storage.NewMemEngine(), storage.NewMemEngine())
}

// newTestNodeWithEngines is newTestNode over caller-supplied NomStore and
// ChainCache engines (for example fault-injecting wrappers). The node takes
// ownership of both engines and closes them in close().
func newTestNodeWithEngines(t testing.TB, funded []testKey, nomEng, cacheEng storage.KVEngine) *testNode {
	t.Helper()

	prod := makeKey(1)
	sporkK := makeKey(2)
	params := common.AlphanetParams().WithGenesis(int64(testGenesisTs), sporkK.addr)

	hot := storage.NewHotStateCache(4 << 20)
	opts := storage.DefaultVersionedOptions()
	opts.HotCache = hot
	nomStore, err := storage.NewVersionedStore(nomEng, opts)
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	cc, err := cache.NewChainCache(cacheEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	ap := chain.NewAccountPool(nomStore)
	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{
		NomStore:    nomStore,
		ChainCache:  cc,
		AccountPool: ap,
		Params:      params,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}

	reg := supervisor.NewFullRegistry(params)
	sup := supervisor.NewSupervisor(supervisor.SupervisorConfig{
		Registry: reg,
		Params:   params,
	})
	mvm := supervisor.NewMomentumVM(sup)

	// Commit synthetic genesis momentum at height 1 funding test accounts with ZNN
	// and 10,000 fused QSR on PlasmaContract so transactions have instant fused plasma.
	genPatch := storage.NewPatch()
	plasmaPref := chain.AccountStorePrefix(types.PlasmaContract)
	for _, k := range funded {
		pref := chain.AccountStorePrefix(k.addr)
		balKey := make([]byte, len(pref)+1+types.ZTSSize)
		copy(balKey, pref[:])
		balKey[len(pref)] = chain.PrefixAccountBalance
		copy(balKey[len(pref)+1:], types.ZnnTokenStandard[:])
		bal32 := common.FromUint64(1_000_000_000_000).ToBytes32()
		genPatch.Put(balKey, bal32[:])

		zKey := chain.NomZnnBalanceKey(k.addr)
		genPatch.Put(zKey[:], bal32[:])

		fusedKey := make([]byte, len(plasmaPref)+2+types.AddressSize)
		copy(fusedKey, plasmaPref[:])
		fusedKey[len(plasmaPref)] = chain.PrefixAccountContractStorage
		fusedKey[len(plasmaPref)+1] = 0x02 // PlasmaContract PrefixFusedAmount
		copy(fusedKey[len(plasmaPref)+2:], k.addr[:])
		genPatch.Put(fusedKey, bal32[:])
	}
	genMom := &nom.Momentum{
		Version:         1,
		ChainIdentifier: params.ChainIdentifier(),
		Height:          1,
		TimestampUnix:   testGenesisTs,
		ChangesHash:     genPatch.PatchHash(),
		PublicKey:       append([]byte(nil), prod.pub...),
	}
	genMom.Hash = genMom.ComputeHash()
	genMom.Signature = ed25519.Sign(prod.priv, genMom.Hash[:])

	if err := mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: genMom},
		Changes:  genPatch,
	}); err != nil {
		t.Fatalf("commit genesis: %v", err)
	}

	clk := common.NewMockClock(time.Unix(int64(testGenesisTs)+10_000, 0).UTC())
	return &testNode{
		nomEng:   nomEng,
		nomStore: nomStore,
		hotCache: hot,
		cacheEng: cacheEng,
		cc:       cc,
		ap:       ap,
		mp:       mp,
		sup:      sup,
		mvm:      mvm,
		params:   params,
		clock:    clk,
		genesis:  genMom,
		producer: prod,
		sporkKey: sporkK,
	}
}

func (n *testNode) close() {
	_ = n.mp.Close()
	_ = n.cacheEng.Close()
	_ = n.nomEng.Close()
}

func signUserBlock(t testing.TB, k testKey, blk *nom.AccountBlock) *nom.AccountBlock {
	t.Helper()
	blk.PublicKey = append([]byte(nil), k.pub...)
	if blk.Difficulty > 0 {
		nonce, err := pow.MinePoWNonce(context.Background(), blk.Address, blk.PreviousHash, blk.Difficulty)
		if err != nil {
			t.Fatalf("MinePoWNonce: %v", err)
		}
		blk.Nonce = nonce
	}
	blk.Hash = blk.ComputeHash()
	blk.Signature = ed25519.Sign(k.priv, blk.Hash[:])
	return blk
}

// buildSyntheticChain constructs count valid DetailedMomentums starting at
// height 2 on an isolated builder node, exercising user sends, user receives,
// and cross-height dependencies within the batch.
func buildSyntheticChain(t testing.TB, count int, funded []testKey) []*nom.DetailedMomentum {
	t.Helper()
	builder := newTestNode(t, funded)
	defer builder.close()

	alice := funded[0]
	bob := funded[1]

	type pendingSend struct {
		hash types.Hash
	}
	var bobPending []pendingSend
	out := make([]*nom.DetailedMomentum, 0, count)

	for i := 0; i < count; i++ {
		ms, release := builder.mp.GetFrontierMomentumStore()
		prevM, err := ms.Frontier()
		if err != nil {
			release()
			t.Fatalf("frontier: %v", err)
		}

		var blocks []*nom.AccountBlock
		if i%2 == 0 {
			// Alice sends 100 ZNN to Bob using PoW plasma.
			aliceHH, err := ms.GetAccountStore(alice.addr).Identifier()
			if err != nil {
				release()
				t.Fatalf("alice frontier: %v", err)
			}
			sendBlk := &nom.AccountBlock{
				Version:              1,
				ChainIdentifier:      builder.params.ChainIdentifier(),
				BlockType:            nom.BlockTypeUserSend,
				PreviousHash:         aliceHH.Hash,
				Height:               aliceHH.Height + 1,
				MomentumAcknowledged: prevM.Identifier(),
				Address:              alice.addr,
				ToAddress:            bob.addr,
				Amount:               common.FromUint64(100),
				TokenStandard:        types.ZnnTokenStandard,
				FusedPlasma:          21_000,
				Difficulty:           64,
			}
			signUserBlock(t, alice, sendBlk)
			blocks = append(blocks, sendBlk)
			bobPending = append(bobPending, pendingSend{hash: sendBlk.Hash})
		} else if len(bobPending) > 0 {
			// Bob receives Alice's send from an earlier momentum in the batch!
			pend := bobPending[0]
			bobPending = bobPending[1:]
			bobHH, err := ms.GetAccountStore(bob.addr).Identifier()
			if err != nil {
				release()
				t.Fatalf("bob frontier: %v", err)
			}
			recvBlk := &nom.AccountBlock{
				Version:              1,
				ChainIdentifier:      builder.params.ChainIdentifier(),
				BlockType:            nom.BlockTypeUserReceive,
				PreviousHash:         bobHH.Hash,
				Height:               bobHH.Height + 1,
				MomentumAcknowledged: prevM.Identifier(),
				Address:              bob.addr,
				FromBlockHash:        pend.hash,
				FusedPlasma:          21_000,
				Difficulty:           64,
			}
			signUserBlock(t, bob, recvBlk)
			blocks = append(blocks, recvBlk)
		}

		candM := &nom.Momentum{
			Version:         1,
			ChainIdentifier: builder.params.ChainIdentifier(),
			PreviousHash:    prevM.Hash,
			Height:          prevM.Height + 1,
			TimestampUnix:   prevM.TimestampUnix + 10,
			Content:         nom.NewMomentumContent(blocks),
			PublicKey:       append([]byte(nil), builder.producer.pub...),
		}
		candDM := &nom.DetailedMomentum{
			Momentum:      candM,
			AccountBlocks: blocks,
		}
		tx, err := builder.mvm.ApplyMomentum(ms, candDM, supervisor.ApplyMomentumOptions{
			NowUnix:          uint64(builder.clock.Now().Unix()),
			BuildChangesHash: true,
			StoreLoader:      builder.mp.GetMomentumStoreAt,
		})
		release()
		if err != nil {
			t.Fatalf("build momentum %d: %v", i+2, err)
		}

		// Finalize canonical Hash and Ed25519 signature over computed ChangesHash.
		builtM := tx.Detailed.Momentum
		builtM.Hash = builtM.ComputeHash()
		builtM.Signature = ed25519.Sign(builder.producer.priv, builtM.Hash[:])

		if err := builder.mp.AddMomentumTransaction(tx); err != nil {
			t.Fatalf("commit builder momentum %d: %v", builtM.Height, err)
		}

		// Wire-form DetailedMomentum copy (with zeroed ChangesHash on user blocks,
		// as transmitted over the network).
		wireBlocks := make([]*nom.AccountBlock, len(blocks))
		for j, b := range blocks {
			wireBlocks[j] = b.Copy()
		}
		out = append(out, &nom.DetailedMomentum{
			Momentum:      builtM.Copy(),
			AccountBlocks: wireBlocks,
		})
	}
	return out
}

func TestPipelineMatchesSerialBitForBit(t *testing.T) {
	alice := makeKey(10)
	bob := makeKey(11)
	funded := []testKey{alice, bob}

	const chainLen = 24
	batch := buildSyntheticChain(t, chainLen, funded)

	serialNode := newTestNode(t, funded)
	defer serialNode.close()
	pipeNode := newTestNode(t, funded)
	defer pipeNode.close()

	serialPipe, err := pipeline.New(pipeline.Config{
		MomentumPool: serialNode.mp,
		NomStore:     serialNode.nomStore,
		HotCache:     serialNode.hotCache,
		MomentumVM:   serialNode.mvm,
		Params:       serialNode.params,
		Clock:        serialNode.clock,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("pipeline.New serial: %v", err)
	}

	var committedByCallback []uint64
	fastPipe, err := pipeline.New(pipeline.Config{
		MomentumPool:     pipeNode.mp,
		NomStore:         pipeNode.nomStore,
		HotCache:         pipeNode.hotCache,
		MomentumVM:       pipeNode.mvm,
		Params:           pipeNode.params,
		Clock:            pipeNode.clock,
		MaxBatchSize:     10, // force multiple pipelined Stage-1..4 chunks!
		PreverifyWorkers: 4,
		PrefetchWorkers:  4,
		OnMomentumCommitted: func(m *nom.Momentum) {
			committedByCallback = append(committedByCallback, m.Height)
		},

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("pipeline.New fast: %v", err)
	}

	nowUnix := uint64(serialNode.clock.Now().Unix())
	sRes, err := serialPipe.ImportSerial(context.Background(), batch, pipeline.ImportOptions{NowUnix: nowUnix})
	if err != nil {
		t.Fatalf("ImportSerial failed: %v", err)
	}
	pRes, err := fastPipe.ImportBatch(context.Background(), batch, pipeline.ImportOptions{NowUnix: nowUnix})
	if err != nil {
		t.Fatalf("ImportBatch failed: %v", err)
	}

	if sRes.Imported != chainLen || pRes.Imported != chainLen {
		t.Fatalf("imported mismatch: serial=%d pipe=%d want=%d", sRes.Imported, pRes.Imported, chainLen)
	}
	if sRes.LastHeight != pRes.LastHeight || sRes.LastHash != pRes.LastHash {
		t.Fatalf("frontier mismatch: serial=(%d,%s) pipe=(%d,%s)", sRes.LastHeight, sRes.LastHash, pRes.LastHeight, pRes.LastHash)
	}
	if pRes.CoalescedCommits != 3 {
		t.Fatalf("CoalescedCommits = %d, want 3 chunks for 24 momentums at MaxBatchSize=10", pRes.CoalescedCommits)
	}
	if pRes.PrefetchedKeys == 0 {
		t.Fatalf("expected Stage-3 PrefetchedKeys > 0")
	}
	if len(committedByCallback) != chainLen {
		t.Fatalf("OnMomentumCommitted fired %d times, want %d", len(committedByCallback), chainLen)
	}

	// Assert bit-for-bit DB parity on every height's forward patch, rollback patch,
	// Momentum ChangesHash, account balances, and TimestampIndex!
	for h := uint64(1); h <= uint64(chainLen+1); h++ {
		sf, err := serialNode.nomStore.GetForwardPatch(h)
		if err != nil {
			t.Fatalf("serial forward patch %d: %v", h, err)
		}
		pf, err := pipeNode.nomStore.GetForwardPatch(h)
		if err != nil {
			t.Fatalf("pipe forward patch %d: %v", h, err)
		}
		if !bytes.Equal(sf.Dump(), pf.Dump()) {
			t.Fatalf("height %d forward patch mismatch between serial and 4-stage pipeline", h)
		}

		sr, err := serialNode.nomStore.GetRollbackPatch(h)
		if err != nil {
			t.Fatalf("serial rollback patch %d: %v", h, err)
		}
		pr, err := pipeNode.nomStore.GetRollbackPatch(h)
		if err != nil {
			t.Fatalf("pipe rollback patch %d: %v", h, err)
		}
		if !bytes.Equal(sr.Dump(), pr.Dump()) {
			t.Fatalf("height %d rollback patch mismatch between serial and 4-stage pipeline", h)
		}

		sts, sok := serialNode.mp.TimestampIndex().TimestampAt(h)
		pts, pok := pipeNode.mp.TimestampIndex().TimestampAt(h)
		if sok != pok || sts != pts {
			t.Fatalf("height %d timestamp index mismatch: serial=(%d,%v) pipe=(%d,%v)", h, sts, sok, pts, pok)
		}
	}

	sms, srel := serialNode.mp.GetFrontierMomentumStore()
	defer srel()
	pms, prel := pipeNode.mp.GetFrontierMomentumStore()
	defer prel()
	for _, k := range funded {
		sb, err := sms.GetZnnBalance(k.addr)
		if err != nil {
			t.Fatalf("serial balance: %v", err)
		}
		pb, err := pms.GetZnnBalance(k.addr)
		if err != nil {
			t.Fatalf("pipe balance: %v", err)
		}
		if sb != pb {
			t.Fatalf("ZNN balance mismatch for %s: serial=%s pipe=%s", k.addr, sb, pb)
		}
	}
}

func TestPipelineErrorPrecedenceMatchesSerial(t *testing.T) {
	alice := makeKey(20)
	bob := makeKey(21)
	funded := []testKey{alice, bob}

	cloneBatch := func(src []*nom.DetailedMomentum) []*nom.DetailedMomentum {
		cp := make([]*nom.DetailedMomentum, len(src))
		for i, dm := range src {
			blks := make([]*nom.AccountBlock, len(dm.AccountBlocks))
			for j, b := range dm.AccountBlocks {
				blks[j] = b.Copy()
			}
			cp[i] = &nom.DetailedMomentum{
				Momentum:      dm.Momentum.Copy(),
				AccountBlocks: blks,
			}
		}
		return cp
	}

	base := buildSyntheticChain(t, 6, funded)

	cases := []struct {
		name      string
		mutate    func(b []*nom.DetailedMomentum)
		wantErr   error
		wantIdx   int
		wantCount int
	}{
		{
			name: "version-precedes-bad-sig-and-later-bad-hash",
			mutate: func(b []*nom.DetailedMomentum) {
				// Momentum 2 (index 2, height 4): BOTH bad version AND bad sig;
				// Momentum 3 (index 3, height 5): bad hash!
				// Stage 4 MUST fail at index 2 with ErrMVersionInvalid (NOT sig or later hash!).
				b[2].Momentum.Version = 99
				b[2].Momentum.Signature[0] ^= 0xff
				b[3].Momentum.Hash[0] ^= 0xff
			},
			wantErr:   vmerr.ErrMVersionInvalid,
			wantIdx:   2,
			wantCount: 2,
		},
		{
			name: "pr350-bad-pubkey-length-maps-to-sig-invalid",
			mutate: func(b []*nom.DetailedMomentum) {
				// Recompute hash with truncated 17-byte pubkey so hash passes and
				// MomentumStatic hits PR #350 bad pubkey len -> ErrMSignatureInvalid!
				b[1].Momentum.PublicKey = make([]byte, 17)
				b[1].Momentum.Hash = b[1].Momentum.ComputeHash()
			},
			wantErr:   vmerr.ErrMSignatureInvalid,
			wantIdx:   1,
			wantCount: 1,
		},
		{
			name: "bad-momentum-hash-in-stage2-caught-in-order",
			mutate: func(b []*nom.DetailedMomentum) {
				b[3].Momentum.Hash[0] ^= 0x01
			},
			wantErr:   vmerr.ErrMHashInvalid,
			wantIdx:   3,
			wantCount: 3,
		},
		{
			name: "bad-account-block-signature",
			mutate: func(b []*nom.DetailedMomentum) {
				b[2].AccountBlocks[0].Signature[0] ^= 0xff
			},
			wantErr:   vmerr.ErrABSignatureInvalid,
			wantIdx:   2,
			wantCount: 2,
		},
		{
			name: "bad-changes-hash",
			mutate: func(b []*nom.DetailedMomentum) {
				b[4].Momentum.ChangesHash[0] ^= 0xff
				b[4].Momentum.Hash = b[4].Momentum.ComputeHash()
				// Notice: ChangesHash check runs BEFORE Seal/MomentumStatic!
			},
			wantErr:   vmerr.ErrMChangesHashInvalid,
			wantIdx:   4,
			wantCount: 4,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sBatch := cloneBatch(base)
			pBatch := cloneBatch(base)
			tc.mutate(sBatch)
			tc.mutate(pBatch)

			sNode := newTestNode(t, funded)
			defer sNode.close()
			pNode := newTestNode(t, funded)
			defer pNode.close()

			// Attach a pass-through SealVerifier so MomentumVM invokes
			// VerifyMomentumTransaction -> MomentumStatic (testing hash/sig precedence).
			passSeal := nopSealVerifier{}
			sPipe, _ := pipeline.New(pipeline.Config{
				MomentumPool: sNode.mp,
				NomStore:     sNode.nomStore,
				MomentumVM:   sNode.mvm,
				SealVerifier: passSeal,
				Params:       sNode.params,
				Clock:        sNode.clock,
			})
			pPipe, _ := pipeline.New(pipeline.Config{
				MomentumPool:     pNode.mp,
				NomStore:         pNode.nomStore,
				HotCache:         pNode.hotCache,
				MomentumVM:       pNode.mvm,
				SealVerifier:     passSeal,
				Params:           pNode.params,
				Clock:            pNode.clock,
				PreverifyWorkers: 4,
				PrefetchWorkers:  4,
			})

			nowUnix := uint64(sNode.clock.Now().Unix())
			sRes, sErr := sPipe.ImportSerial(context.Background(), sBatch, pipeline.ImportOptions{NowUnix: nowUnix})
			pRes, pErr := pPipe.ImportBatch(context.Background(), pBatch, pipeline.ImportOptions{NowUnix: nowUnix})

			if !errors.Is(sErr, tc.wantErr) {
				t.Fatalf("serial err = %v, want %v", sErr, tc.wantErr)
			}
			if !errors.Is(pErr, tc.wantErr) {
				t.Fatalf("pipeline err = %v, want %v (serial was %v)", pErr, tc.wantErr, sErr)
			}
			if sRes.FirstFailedIndex != tc.wantIdx || pRes.FirstFailedIndex != tc.wantIdx {
				t.Fatalf("FirstFailedIndex mismatch: serial=%d pipe=%d want=%d", sRes.FirstFailedIndex, pRes.FirstFailedIndex, tc.wantIdx)
			}
			if sRes.Imported != tc.wantCount || pRes.Imported != tc.wantCount {
				t.Fatalf("Imported prefix mismatch: serial=%d pipe=%d want=%d", sRes.Imported, pRes.Imported, tc.wantCount)
			}
			if sNode.mp.Height() != pNode.mp.Height() || sNode.mp.Hash() != pNode.mp.Hash() {
				t.Fatalf("committed frontier mismatch after partial failure: serial=(%d,%s) pipe=(%d,%s)",
					sNode.mp.Height(), sNode.mp.Hash(), pNode.mp.Height(), pNode.mp.Hash())
			}
		})
	}
}

type nopSealVerifier struct{}

func (nopSealVerifier) VerifySeal(_ *chain.MomentumStore, _ *nom.Momentum) error { return nil }
func (nopSealVerifier) MaxReorgDepth(frontier, finalized uint64) uint64 {
	return engine.EffectiveMaxReorgDepth(frontier, finalized)
}

func TestPipelineUnknownSporkFailClosedHalt(t *testing.T) {
	alice := makeKey(30)
	bob := makeKey(31)
	funded := []testKey{alice, bob}

	unknownID := types.Hash{0xde, 0xad, 0xbe, 0xef}
	rec := chain.SporkRecord{
		ID:                unknownID,
		Name:              "UnknownFutureSpork",
		Description:       "fail-closed test",
		Activated:         true,
		EnforcementHeight: 5,
	}
	recBytes, err := rec.EncodeABI()
	if err != nil {
		t.Fatalf("EncodeABI: %v", err)
	}

	sporkKey := make([]byte, 1+types.AddressSize+2+types.HashSize)
	sporkKey[0] = chain.PrefixMomentumAccountStore
	copy(sporkKey[1:], types.SporkContract[:])
	sporkKey[1+types.AddressSize] = chain.PrefixAccountContractStorage
	sporkKey[1+types.AddressSize+1] = 0x01 // SporkContract PrefixSpork
	copy(sporkKey[1+types.AddressSize+2:], unknownID[:])

	// Seed unknown spork (enforced at height 5) directly in genesis patch so
	// both serial and pipelined runs see identical state and MUST halt at height 4!
	seedNodeWithUnknownSpork := func() *testNode {
		n := newTestNode(t, funded)
		if err := n.mp.Pop(); err != nil {
			t.Fatalf("pop genesis: %v", err)
		}
		genPatch := storage.NewPatch()
		genPatch.Put(sporkKey, recBytes)
		genMom := &nom.Momentum{
			Version:         1,
			ChainIdentifier: n.params.ChainIdentifier(),
			Height:          1,
			TimestampUnix:   testGenesisTs,
			ChangesHash:     genPatch.PatchHash(),
			PublicKey:       append([]byte(nil), n.producer.pub...),
		}
		genMom.Hash = genMom.ComputeHash()
		genMom.Signature = ed25519.Sign(n.producer.priv, genMom.Hash[:])
		if err := n.mp.AddMomentumTransaction(&chain.MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: genMom},
			Changes:  genPatch,
		}); err != nil {
			t.Fatalf("recommit genesis with unknown spork: %v", err)
		}
		return n
	}

	n1 := seedNodeWithUnknownSpork()
	defer n1.close()
	n2 := seedNodeWithUnknownSpork()
	defer n2.close()

	var sporkBatch []*nom.DetailedMomentum
	prevH := n1.mp.Hash()
	prevTs := testGenesisTs
	for h := uint64(2); h <= 6; h++ {
		m := &nom.Momentum{
			Version:         1,
			ChainIdentifier: n1.params.ChainIdentifier(),
			PreviousHash:    prevH,
			Height:          h,
			TimestampUnix:   prevTs + 10,
			ChangesHash:     storage.NewPatch().PatchHash(),
			PublicKey:       append([]byte(nil), n1.producer.pub...),
		}
		m.Hash = m.ComputeHash()
		m.Signature = ed25519.Sign(n1.producer.priv, m.Hash[:])
		sporkBatch = append(sporkBatch, &nom.DetailedMomentum{Momentum: m})
		prevH = m.Hash
		prevTs = m.TimestampUnix
	}

	pSerial, _ := pipeline.New(pipeline.Config{
		MomentumPool: n1.mp,
		NomStore:     n1.nomStore,
		MomentumVM:   n1.mvm,
		Params:       n1.params,
		Clock:        n1.clock,

		SealVerifier: nopSealVerifier{},
	})
	pCoalesced, _ := pipeline.New(pipeline.Config{
		MomentumPool: n2.mp,
		NomStore:     n2.nomStore,
		HotCache:     n2.hotCache,
		MomentumVM:   n2.mvm,
		Params:       n2.params,
		Clock:        n2.clock,
		MaxBatchSize: 256,

		SealVerifier: nopSealVerifier{},
	})

	nowUnix := uint64(n1.clock.Now().Unix())
	sRes, sErr := pSerial.ImportSerial(context.Background(), sporkBatch, pipeline.ImportOptions{NowUnix: nowUnix})
	cRes, cErr := pCoalesced.ImportBatch(context.Background(), sporkBatch, pipeline.ImportOptions{NowUnix: nowUnix})

	if !errors.Is(sErr, chain.ErrUnknownActiveSpork) || !errors.Is(cErr, chain.ErrUnknownActiveSpork) {
		t.Fatalf("expected ErrUnknownActiveSpork on both: serial=%v coalesced=%v", sErr, cErr)
	}
	if sRes.Imported != 3 || cRes.Imported != 3 {
		t.Fatalf("expected halt at enforcementHeight-1 (3 imported: heights 2,3,4): serial=%d coalesced=%d", sRes.Imported, cRes.Imported)
	}
	if n1.mp.Height() != 4 || n2.mp.Height() != 4 {
		t.Fatalf("expected frontier halted at height 4 (enforcementHeight-1): serial=%d coalesced=%d", n1.mp.Height(), n2.mp.Height())
	}
}

func TestPipelineStreamingAndContextCancelZeroLeak(t *testing.T) {
	alice := makeKey(40)
	bob := makeKey(41)
	funded := []testKey{alice, bob}

	batch := buildSyntheticChain(t, 12, funded)
	node := newTestNode(t, funded)
	defer node.close()

	beforeG := runtime.NumGoroutine()

	pipe, err := pipeline.New(pipeline.Config{
		MomentumPool:     node.mp,
		NomStore:         node.nomStore,
		HotCache:         node.hotCache,
		MomentumVM:       node.mvm,
		Params:           node.params,
		Clock:            node.clock,
		MaxBatchSize:     4,
		PreverifyWorkers: 4,
		PrefetchWorkers:  4,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("pipeline.New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	if err := pipe.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	nowUnix := uint64(node.clock.Now().Unix())
	for start := 0; start < len(batch); start += 4 {
		res, err := pipe.Submit(ctx, batch[start:start+4], pipeline.ImportOptions{NowUnix: nowUnix})
		if err != nil {
			t.Fatalf("Submit [%d:%d]: %v", start, start+4, err)
		}
		if res.Imported != 4 {
			t.Fatalf("Submit imported=%d, want 4", res.Imported)
		}
	}
	if node.mp.Height() != 13 {
		t.Fatalf("height = %d, want 13", node.mp.Height())
	}

	cancel()
	pipe.Stop()
	pipe.Stop() // idempotent

	// Verify zero leaked goroutines after Stop().
	runtime.Gosched()
	time.Sleep(20 * time.Millisecond)
	afterG := runtime.NumGoroutine()
	if afterG > beforeG+2 {
		t.Fatalf("goroutine leak detected: before=%d after=%d", beforeG, afterG)
	}
}

// Regression (a): Stage-3 PrefetchBatch MUST NEVER mutate shared HotStateCache
// outside L1 AcquireInsert() across concurrent commits or Pop() rollbacks!
func TestStage3PrefetchNeverMutatesHotStateCacheAcrossConcurrentCommitAndPop(t *testing.T) {
	alice := makeKey(61)
	bob := makeKey(62)
	funded := []testKey{alice, bob}

	node := newTestNode(t, funded)
	defer node.close()

	batch := buildSyntheticChain(t, 4, funded)

	// Commit heights 2 and 3 first.
	p, err := pipeline.New(pipeline.Config{
		MomentumPool:     node.mp,
		NomStore:         node.nomStore,
		HotCache:         node.hotCache,
		MomentumVM:       node.mvm,
		Params:           node.params,
		Clock:            node.clock,
		MaxBatchSize:     4,
		PreverifyWorkers: 2,
		PrefetchWorkers:  4,

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("pipeline.New: %v", err)
	}
	nowUnix := uint64(node.clock.Now().Unix())
	if _, err := p.ImportBatch(context.Background(), batch[:2], pipeline.ImportOptions{NowUnix: nowUnix}); err != nil {
		t.Fatalf("ImportBatch(2..3): %v", err)
	}

	// Pin an MVCC FrontierView at height 3 BEFORE popping back to height 1!
	staleView := node.nomStore.AcquireView()
	if staleView == nil || staleView.Height != 3 {
		t.Fatalf("expected pinned view at height 3, got %v", staleView)
	}
	defer staleView.Release()

	// Pop back to height 1 -> VersionedStore rewinds HotStateCache cleanly to height 1.
	if err := node.mp.RollbackTo(1); err != nil {
		t.Fatalf("RollbackTo(1): %v", err)
	}
	// Clear HotStateCache to isolate any unexpected writes by Stage-3 PrefetchBatch.
	node.hotCache.Clear()

	// Run Stage-3 PrefetchBatch over the stale height-3 MVCC view concurrently with commits & pops.
	tg := common.NewTaskGroup(context.Background())
	var wg sync.WaitGroup
	wg.Add(2)
	tg.Go(func(ctx context.Context) {
		defer wg.Done()
		for iter := 0; iter < 15; iter++ {
			if ctx.Err() != nil {
				return
			}
			ra, pErr := pipeline.PrefetchBatch(ctx, staleView, batch[2:], 4)
			if pErr != nil {
				t.Errorf("PrefetchBatch: %v", pErr)
				return
			}
			if ra.Len() == 0 {
				t.Errorf("expected non-empty ReadAheadCache")
				return
			}
		}
	})
	tg.Go(func(ctx context.Context) {
		defer wg.Done()
		for iter := 0; iter < 5; iter++ {
			if ctx.Err() != nil {
				return
			}
			if _, err := p.ImportBatch(ctx, batch[:2], pipeline.ImportOptions{NowUnix: nowUnix}); err != nil {
				t.Errorf("concurrent ImportBatch: %v", err)
				return
			}
			if err := node.mp.RollbackTo(1); err != nil {
				t.Errorf("concurrent RollbackTo(1): %v", err)
				return
			}
		}
	})
	wg.Wait()
	tg.Stop()

	// Final direct proof: clear HotStateCache, run PrefetchBatch on staleView,
	// and assert HotStateCache has ZERO entries written by Stage 3!
	node.hotCache.Clear()
	ra, err := pipeline.PrefetchBatch(context.Background(), staleView, batch[2:], 4)
	if err != nil {
		t.Fatalf("final PrefetchBatch: %v", err)
	}
	if ra.Len() == 0 {
		t.Fatalf("expected prefetched keys in ReadAheadCache")
	}
	frontierKey := []byte{chain.KeyFrontierIdentifier}
	if _, hit := node.hotCache.Get(frontierKey); hit {
		t.Fatalf("Stage-3 PrefetchBatch MUST NEVER write stale bytes into HotStateCache!")
	}
}

type lockProbingChainListener struct {
	mp       *chain.MomentumPool
	mu       sync.Mutex
	inserted []uint64
}

func (l *lockProbingChainListener) InsertMomentum(m *nom.Momentum) {
	// Proves L1 AcquireInsert() is NOT held when ChainEventListener fires!
	l.mp.AcquireInsert()
	l.mp.ReleaseInsert()
	l.mu.Lock()
	l.inserted = append(l.inserted, m.Height)
	l.mu.Unlock()
}

func (l *lockProbingChainListener) DeleteMomentum(_ *nom.Momentum) {}

// Regression (b) & (c): ChainEventListener receives InsertMomentum for EVERY
// coalesced AND direct momentum strictly outside L1 AcquireInsert(), AND
// concurrent GetMomentumStoreAt historical readers stay race-free with
// coalesced ImportBatch under -race!
func TestPipelineCoalescedListenerUnlockBeforeCallbackAndConcurrentHistory(t *testing.T) {
	alice := makeKey(65)
	bob := makeKey(66)
	funded := []testKey{alice, bob}

	const totalMoms = 24
	batch := buildSyntheticChain(t, totalMoms, funded)

	for _, mode := range []struct {
		name        string
		useNomStore bool
	}{
		{name: "coalesced-batch-committer", useNomStore: true},
		{name: "direct-single-writer", useNomStore: false},
	} {
		t.Run(mode.name, func(t *testing.T) {
			node := newTestNode(t, funded)
			defer node.close()

			listener := &lockProbingChainListener{mp: node.mp}
			node.mp.RegisterListener(listener)

			var (
				cbMu      sync.Mutex
				cbHeights []uint64
			)
			cfg := pipeline.Config{
				MomentumPool:     node.mp,
				HotCache:         node.hotCache,
				MomentumVM:       node.mvm,
				Params:           node.params,
				Clock:            node.clock,
				MaxBatchSize:     6,
				PreverifyWorkers: 4,
				PrefetchWorkers:  4,
				OnMomentumCommitted: func(m *nom.Momentum) {
					// Also proves L1 AcquireInsert() is NOT held inside OnMomentumCommitted!
					node.mp.AcquireInsert()
					node.mp.ReleaseInsert()
					cbMu.Lock()
					cbHeights = append(cbHeights, m.Height)
					cbMu.Unlock()
				},

				SealVerifier: nopSealVerifier{},
			}
			if mode.useNomStore {
				cfg.NomStore = node.nomStore
			}
			pipe, err := pipeline.New(cfg)
			if err != nil {
				t.Fatalf("pipeline.New: %v", err)
			}

			// Concurrent historical GetMomentumStoreAt readers racing against coalesced ImportBatch.
			readerTG := common.NewTaskGroup(context.Background())
			genesisHH := node.genesis.Identifier()
			for r := 0; r < 4; r++ {
				readerTG.Go(func(rctx context.Context) {
					for rctx.Err() == nil {
						if ms, rel, hErr := node.mp.GetMomentumStoreAt(genesisHH); hErr == nil && ms != nil {
							_, _ = ms.Identifier()
							rel()
						}
						if ms, rel := node.mp.GetFrontierMomentumStore(); ms != nil {
							_, _ = ms.Identifier()
							rel()
						}
					}
				})
			}

			nowUnix := uint64(node.clock.Now().Unix())
			res, err := pipe.ImportBatch(context.Background(), batch, pipeline.ImportOptions{NowUnix: nowUnix})
			readerTG.Stop()
			if err != nil {
				t.Fatalf("ImportBatch(%s): %v", mode.name, err)
			}
			if res.Imported != totalMoms {
				t.Fatalf("Imported = %d, want %d", res.Imported, totalMoms)
			}
			if mode.useNomStore && res.CoalescedCommits == 0 {
				t.Fatalf("expected coalesced commits > 0")
			}

			listener.mu.Lock()
			gotListener := append([]uint64(nil), listener.inserted...)
			listener.mu.Unlock()
			cbMu.Lock()
			gotCB := append([]uint64(nil), cbHeights...)
			cbMu.Unlock()

			if len(gotListener) != totalMoms || len(gotCB) != totalMoms {
				t.Fatalf("callback counts: ChainEventListener=%d OnMomentumCommitted=%d, want %d",
					len(gotListener), len(gotCB), totalMoms)
			}
			for i := 0; i < totalMoms; i++ {
				wantH := uint64(i + 2)
				if gotListener[i] != wantH || gotCB[i] != wantH {
					t.Fatalf("index %d: listener=%d onCommitted=%d, want %d", i, gotListener[i], gotCB[i], wantH)
				}
			}
		})
	}
}

// Regression (d): ImportOptions.AtomicChunk rolls back cleanly even after an
// intermediate spork-boundary flush, committing zero partial heights and firing
// zero ChainEventListener / OnMomentumCommitted callbacks!
func TestPipelineAtomicChunkRollsBackAcrossSporkBoundary(t *testing.T) {
	node := newTestNode(t, nil)
	defer node.close()

	m2 := seedImplementedSporkAt3(t, node)

	// Build height 3 (valid — hits enforcementHeight == 3 sporkBoundaryAt flush!)
	// followed by height 4 (corrupted ChangesHash — fails AFTER the spork flush!).
	m3 := node.signedMomentum(3, m2, storage.NewPatch().PatchHash())
	m4Bad := node.signedMomentum(4, m3, types.Hash{0xde, 0xad, 0xbe, 0xef})
	chunk := []*nom.DetailedMomentum{
		{Momentum: m3},
		{Momentum: m4Bad},
	}

	listener := &lockProbingChainListener{mp: node.mp}
	node.mp.RegisterListener(listener)
	var onCommittedCount int
	pipe, err := pipeline.New(pipeline.Config{
		MomentumPool:     node.mp,
		NomStore:         node.nomStore,
		MomentumVM:       node.mvm,
		Params:           node.params,
		Clock:            node.clock,
		MaxBatchSize:     8,
		PreverifyWorkers: 2,
		PrefetchWorkers:  4,
		OnMomentumCommitted: func(_ *nom.Momentum) {
			onCommittedCount++
		},

		SealVerifier: nopSealVerifier{},
	})
	if err != nil {
		t.Fatalf("pipeline.New: %v", err)
	}

	nowUnix := uint64(node.clock.Now().Unix())
	res, err := pipe.ImportBatch(context.Background(), chunk, pipeline.ImportOptions{
		NowUnix:     nowUnix,
		AtomicChunk: true,
	})
	if err == nil {
		t.Fatalf("expected AtomicChunk ImportBatch to fail on bad m4")
	}
	if res.Imported != 0 {
		t.Fatalf("AtomicChunk Imported = %d, want 0", res.Imported)
	}
	if node.mp.Height() != 2 || node.mp.Hash() != m2.Hash {
		t.Fatalf("AtomicChunk did not roll back past spork flush: frontier=(%d,%s), want (2,%s)",
			node.mp.Height(), node.mp.Hash(), m2.Hash)
	}
	listener.mu.Lock()
	defer listener.mu.Unlock()
	if len(listener.inserted) != 0 || onCommittedCount != 0 {
		t.Fatalf("AtomicChunk leaked callbacks on rollback: listener=%v onCommitted=%d", listener.inserted, onCommittedCount)
	}
}

// signedMomentum returns a producer-signed momentum at height on top of prev
// with the given ChangesHash.
func (n *testNode) signedMomentum(height uint64, prev *nom.Momentum, changesHash types.Hash) *nom.Momentum {
	m := &nom.Momentum{
		Version:         1,
		ChainIdentifier: n.params.ChainIdentifier(),
		Height:          height,
		PreviousHash:    prev.Hash,
		TimestampUnix:   prev.TimestampUnix + 10,
		ChangesHash:     changesHash,
		PublicKey:       append([]byte(nil), n.producer.pub...),
	}
	m.Hash = m.ComputeHash()
	m.Signature = ed25519.Sign(n.producer.priv, m.Hash[:])
	return m
}

// seedImplementedSporkAt3 commits height 2 activating the IMPLEMENTED
// HtlcSpork with enforcement height 3 and returns that momentum. A pipeline
// chunk starting at height 3 then hits a sporkBoundaryAt flush right after
// staging height 3 (enforcementHeight == 3).
func seedImplementedSporkAt3(t testing.TB, node *testNode) *nom.Momentum {
	t.Helper()
	var sporkKey [1 + types.AddressSize + 2 + types.HashSize]byte
	sporkKey[0] = chain.PrefixMomentumAccountStore
	copy(sporkKey[1:], types.SporkContract[:])
	sporkKey[1+types.AddressSize] = chain.PrefixAccountContractStorage
	sporkKey[1+types.AddressSize+1] = 0x01
	copy(sporkKey[1+types.AddressSize+2:], types.HtlcSpork[:])

	sporkRec := chain.SporkRecord{
		ID:                types.HtlcSpork,
		Name:              "Htlc",
		Description:       "implemented-spork-boundary-test",
		Activated:         true,
		EnforcementHeight: 3,
	}
	sporkVal, err := sporkRec.EncodeABI()
	if err != nil {
		t.Fatalf("spork EncodeABI: %v", err)
	}
	p2 := storage.NewPatch()
	p2.Put(sporkKey[:], sporkVal)
	m2 := &nom.Momentum{
		Version:         1,
		ChainIdentifier: node.params.ChainIdentifier(),
		Height:          2,
		PreviousHash:    node.genesis.Hash,
		TimestampUnix:   node.genesis.TimestampUnix + 10,
		ChangesHash:     p2.PatchHash(),
		PublicKey:       append([]byte(nil), node.producer.pub...),
	}
	m2.Hash = m2.ComputeHash()
	m2.Signature = ed25519.Sign(node.producer.priv, m2.Hash[:])
	if err := node.mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: m2},
		Changes:  p2,
	}); err != nil {
		t.Fatalf("seed height 2 spork: %v", err)
	}

	return m2
}

var (
	errInjectedNomCommit   = errors.New("test: injected NomStore batch commit failure")
	errInjectedCacheCommit = errors.New("test: injected ChainCache batch commit failure")
)

// commitFaultEngine wraps a KVEngine so that, once armed, the next
// KVBatch.Commit fails with err without writing anything. It counts the
// commits that succeeded.
type commitFaultEngine struct {
	storage.KVEngine
	err      error
	failNext atomic.Bool
	fired    atomic.Int32
	commits  atomic.Int32
}

func (e *commitFaultEngine) NewBatch() storage.KVBatch {
	return &commitFaultBatch{KVBatch: e.KVEngine.NewBatch(), eng: e}
}

type commitFaultBatch struct {
	storage.KVBatch
	eng *commitFaultEngine
}

func (b *commitFaultBatch) Commit(sync bool) error {
	if b.eng.failNext.CompareAndSwap(true, false) {
		b.eng.fired.Add(1)
		return b.eng.err
	}
	if err := b.KVBatch.Commit(sync); err != nil {
		return err
	}
	b.eng.commits.Add(1)
	return nil
}

// TestPipelineFailedSporkBoundaryFlushKeepsOriginalError (LUP-141): in
// non-atomic mode, when CommitCoalescedBatch fails at a mid-chunk
// spork-boundary flush, ImportBatch must return that error. CommitCoalescedBatch
// consumes the committer on every return, so if handleChunkErr flushed the
// same stage again it would get a closed-committer ErrHeightMismatch and
// return that instead, hiding the real failure, including
// ErrCanonicalStateUncertain after NomStore has already committed.
//
// The two cases also pin where each engine write sits in CommitCoalescedBatch
// (#76, LUP-140). The ChainCache batch is prepared before NomStore commits and
// written after it. A NomStore commit failure is therefore a clean local
// rejection that never touched the ChainCache store, and a ChainCache engine
// write failure can only happen once the batch is published: fail-stop, with
// CommitCoalescedBatch rolling its own batch back.
func TestPipelineFailedSporkBoundaryFlushKeepsOriginalError(t *testing.T) {
	cases := []struct {
		name    string
		failNom bool // fault NomStore's commit; otherwise ChainCache's
		want    []error
		wantNot []error
		// NomStore and ChainCache batch commits that succeed during the
		// failed import, and the NomStore frontier height it leaves.
		wantNomCommits   int32
		wantCacheCommits int32
		wantHeight       uint64
	}{
		{
			name:       "NomStore commit fails",
			failNom:    true,
			want:       []error{errInjectedNomCommit, chain.ErrLocalStateFailure},
			wantNot:    []error{chain.ErrCanonicalStateUncertain},
			wantHeight: 2,
		},
		{
			name:    "ChainCache fails after NomStore commit",
			want:    []error{chain.ErrCanonicalStateUncertain, errInjectedCacheCommit},
			wantNot: []error{chain.ErrLocalStateFailure},
			// Height 3 is published, then rolled back when the cache write fails.
			wantNomCommits: 2,
			wantHeight:     2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nomEng := &commitFaultEngine{KVEngine: storage.NewMemEngine(), err: errInjectedNomCommit}
			cacheEng := &commitFaultEngine{KVEngine: storage.NewMemEngine(), err: errInjectedCacheCommit}
			node := newTestNodeWithEngines(t, nil, nomEng, cacheEng)
			defer node.close()

			m2 := seedImplementedSporkAt3(t, node)
			empty := storage.NewPatch().PatchHash()
			m3 := node.signedMomentum(3, m2, empty)
			m4 := node.signedMomentum(4, m3, empty)
			chunk := []*nom.DetailedMomentum{{Momentum: m3}, {Momentum: m4}}

			pipe, err := pipeline.New(pipeline.Config{
				MomentumPool:     node.mp,
				NomStore:         node.nomStore,
				MomentumVM:       node.mvm,
				Params:           node.params,
				Clock:            node.clock,
				MaxBatchSize:     8,
				PreverifyWorkers: 2,
				PrefetchWorkers:  4,

				SealVerifier: nopSealVerifier{},
			})
			if err != nil {
				t.Fatalf("pipeline.New: %v", err)
			}
			opts := pipeline.ImportOptions{NowUnix: uint64(node.clock.Now().Unix())}

			faulty := cacheEng
			if tc.failNom {
				faulty = nomEng
			}
			nomCommits0, cacheCommits0 := nomEng.commits.Load(), cacheEng.commits.Load()
			faulty.failNext.Store(true)
			res, err := pipe.ImportBatch(context.Background(), chunk, opts)
			if n := faulty.fired.Load(); n != 1 {
				t.Fatalf("injected commit fault fired %d times, want 1 (err = %v)", n, err)
			}
			for _, want := range tc.want {
				if !errors.Is(err, want) {
					t.Fatalf("ImportBatch err = %v, want it to wrap %v", err, want)
				}
			}
			for _, wantNot := range tc.wantNot {
				if errors.Is(err, wantNot) {
					t.Fatalf("ImportBatch err = %v, must not wrap %v", err, wantNot)
				}
			}
			if n := nomEng.commits.Load() - nomCommits0; n != tc.wantNomCommits {
				t.Fatalf("NomStore batch commits during the failed import = %d, want %d", n, tc.wantNomCommits)
			}
			if n := cacheEng.commits.Load() - cacheCommits0; n != tc.wantCacheCommits {
				t.Fatalf("ChainCache batch commits during the failed import = %d, want %d", n, tc.wantCacheCommits)
			}
			if got := (types.HashHeight{Hash: node.cc.Hash(), Height: node.cc.Height()}); got != m2.Identifier() {
				t.Fatalf("ChainCache frontier = %+v, want %+v (never ahead of NomStore)", got, m2.Identifier())
			}
			if errors.Is(err, storage.ErrHeightMismatch) || errors.Is(err, storage.ErrClosed) {
				t.Fatalf("ImportBatch err = %v: original flush error was replaced by a retry of the consumed committer", err)
			}
			// FirstFailedIndex 0 shows the spork-boundary flush after m3 failed,
			// not the final flush (which leaves it at -1).
			if res.FirstFailedIndex != 0 || res.Imported != 0 || res.CoalescedCommits != 0 {
				t.Fatalf("ImportBatch res = %+v, want FirstFailedIndex 0, Imported 0, CoalescedCommits 0", res)
			}
			if h := node.nomStore.Frontier().Height; h != tc.wantHeight {
				t.Fatalf("NomStore frontier height = %d, want %d", h, tc.wantHeight)
			}
			if !tc.failNom {
				return
			}

			// Nothing from the failed flush lingers: the same chunk imports
			// cleanly once the fault is spent, flushing at the boundary again.
			res, err = pipe.ImportBatch(context.Background(), chunk, opts)
			if err != nil {
				t.Fatalf("retry ImportBatch: %v", err)
			}
			if res.Imported != 2 || res.CoalescedCommits != 2 {
				t.Fatalf("retry res = %+v, want Imported 2 over 2 coalesced commits", res)
			}
			if got := node.nomStore.Frontier(); got != m4.Identifier() {
				t.Fatalf("frontier after retry = %+v, want %+v", got, m4.Identifier())
			}
		})
	}
}

func TestPipelineCoalescedChunkRealDposMultiTickAndPillarUpdate(t *testing.T) {
	type pillarSetup struct {
		name   string
		prod   testKey
		backer testKey
		weight uint64
	}
	pillars := []pillarSetup{
		{name: "alpha", prod: makeKey(61), backer: makeKey(71), weight: 500_000_000_000},
		{name: "beta", prod: makeKey(62), backer: makeKey(72), weight: 400_000_000_000},
		{name: "gamma", prod: makeKey(63), backer: makeKey(73), weight: 300_000_000_000},
	}
	caller := makeKey(80)
	sporkK := makeKey(81)

	prodByAddr := make(map[types.Address]testKey, len(pillars))
	for _, ps := range pillars {
		prodByAddr[ps.prod.addr] = ps.prod
	}

	// Configure 2 election ticks (600s = 60 slots) per epoch and 30-momentum
	// UpdateMinMomentumHeightDiff so a 95-momentum batch spans 4 election ticks
	// (ticks 0, 1, 2, 3) AND settles epoch 0 via Pillar.Update() mid-batch!
	baseCfg := common.AlphanetParams().WithGenesis(int64(testGenesisTs), sporkK.addr).Config()
	baseCfg.EpochDurationSec = 600
	baseCfg.TicksPerEpoch = 2
	baseCfg.MomentumsPerEpoch = 60
	baseCfg.UpdateMinMomentumHeightDiff = 30
	baseCfg.EpochUpdateGracePeriodSec = 10
	params, err := common.NewProtocolParams(baseCfg)
	if err != nil {
		t.Fatalf("NewProtocolParams: %v", err)
	}
	tk := election.NewTickerFromParams(params)

	type dposEnv struct {
		nomEng   storage.KVEngine
		nomStore *storage.VersionedStore
		hotCache *storage.HotStateCache
		cacheEng storage.KVEngine
		cc       *cache.ChainCache
		consEng  storage.KVEngine
		elStore  *election.ElectionStore
		ptStore  *points.PointStore
		dpos     *engine.LegacyDposV1
		ap       *chain.AccountPool
		mp       *chain.MomentumPool
		sup      *supervisor.Supervisor
		mvm      *supervisor.MomentumVM
		clock    *common.MockClock
	}

	newDposEnv := func(t *testing.T) *dposEnv {
		t.Helper()
		nomEng := storage.NewMemEngine()
		hot := storage.NewHotStateCache(4 << 20)
		vOpts := storage.DefaultVersionedOptions()
		vOpts.HotCache = hot
		nomStore, err := storage.NewVersionedStore(nomEng, vOpts)
		if err != nil {
			t.Fatalf("NewVersionedStore: %v", err)
		}
		cacheEng := storage.NewMemEngine()
		cc, err := cache.NewChainCache(cacheEng)
		if err != nil {
			t.Fatalf("NewChainCache: %v", err)
		}
		ap := chain.NewAccountPool(nomStore)
		mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{
			NomStore:    nomStore,
			ChainCache:  cc,
			AccountPool: ap,
			Params:      params,
		})
		if err != nil {
			t.Fatalf("NewMomentumPool: %v", err)
		}

		consEng := storage.NewMemEngine()
		elStore, err := election.NewElectionStore(consEng, 64)
		if err != nil {
			t.Fatalf("NewElectionStore: %v", err)
		}
		ptStore, err := points.NewPointStore(consEng, elStore, tk, mp.DelegationIndex(), mp, 64)
		if err != nil {
			t.Fatalf("NewPointStore: %v", err)
		}
		dpos, err := engine.NewLegacyDposV1(elStore, ptStore, tk, mp.DelegationIndex(), mp.DelegationIndex(), mp)
		if err != nil {
			t.Fatalf("NewLegacyDposV1: %v", err)
		}

		sup := supervisor.NewSupervisor(supervisor.SupervisorConfig{
			Registry:   supervisor.NewFullRegistry(params),
			Params:     params,
			EpochStats: dpos,
			ChainCache: cc,
		})
		mvm := supervisor.NewMomentumVM(sup)

		// Commit identical Genesis at height 1 (TimestampUnix = testGenesisTs, tick 0 slot 0).
		genPatch := storage.NewPatch()
		plasmaPref := chain.AccountStorePrefix(types.PlasmaContract)
		fundAcct := func(addr types.Address, znn uint64) {
			pref := chain.AccountStorePrefix(addr)
			balKey := make([]byte, len(pref)+1+types.ZTSSize)
			copy(balKey, pref[:])
			balKey[len(pref)] = chain.PrefixAccountBalance
			copy(balKey[len(pref)+1:], types.ZnnTokenStandard[:])
			bal32 := common.FromUint64(znn).ToBytes32()
			genPatch.Put(balKey, bal32[:])

			zKey := chain.NomZnnBalanceKey(addr)
			genPatch.Put(zKey[:], bal32[:])

			fusedKey := make([]byte, len(plasmaPref)+2+types.AddressSize)
			copy(fusedKey, plasmaPref[:])
			fusedKey[len(plasmaPref)] = chain.PrefixAccountContractStorage
			fusedKey[len(plasmaPref)+1] = 0x02
			copy(fusedKey[len(plasmaPref)+2:], addr[:])
			fused32 := common.FromUint64(1_000_000_000_000).ToBytes32()
			genPatch.Put(fusedKey, fused32[:])
		}

		for _, ps := range pillars {
			rec := chain.PillarInfoRecord{
				Name:                         ps.name,
				BlockProducingAddress:        ps.prod.addr,
				RewardWithdrawAddress:        ps.prod.addr,
				StakeAddress:                 ps.prod.addr,
				Amount:                       common.FromUint64(1_500_000_000_000),
				RegistrationTime:             int64(testGenesisTs),
				RevokeTime:                   0,
				GiveBlockRewardPercentage:    10,
				GiveDelegateRewardPercentage: 50,
				PillarType:                   1,
			}
			encP, err := rec.EncodeABI()
			if err != nil {
				t.Fatalf("EncodeABI pillar %s: %v", ps.name, err)
			}
			nameHash := crypto.SHA3256([]byte(ps.name))
			pKey := make([]byte, 0, 55)
			pKey = append(pKey, chain.PrefixMomentumAccountStore)
			pKey = append(pKey, types.PillarContract[:]...)
			pKey = append(pKey, chain.PrefixAccountContractStorage, 0x01)
			pKey = append(pKey, nameHash[:]...)
			genPatch.Put(pKey, encP)

			encD, err := chain.EncodeDelegationInfo(ps.name)
			if err != nil {
				t.Fatalf("EncodeDelegationInfo %s: %v", ps.name, err)
			}
			dKey := make([]byte, 0, 43)
			dKey = append(dKey, chain.PrefixMomentumAccountStore)
			dKey = append(dKey, types.PillarContract[:]...)
			dKey = append(dKey, chain.PrefixAccountContractStorage, 0x04)
			dKey = append(dKey, ps.backer.addr[:]...)
			genPatch.Put(dKey, encD)

			fundAcct(ps.backer.addr, ps.weight)
		}
		fundAcct(caller.addr, 100_000_000_000)

		genMom := &nom.Momentum{
			Version:         1,
			ChainIdentifier: params.ChainIdentifier(),
			Height:          1,
			TimestampUnix:   testGenesisTs,
			ChangesHash:     genPatch.PatchHash(),
			PublicKey:       append([]byte(nil), pillars[0].prod.pub...),
		}
		genMom.Hash = genMom.ComputeHash()
		genMom.Signature = ed25519.Sign(pillars[0].prod.priv, genMom.Hash[:])

		if err := mp.AddMomentumTransaction(&chain.MomentumTransaction{
			Detailed: &nom.DetailedMomentum{Momentum: genMom},
			Changes:  genPatch,
		}); err != nil {
			t.Fatalf("commit genesis: %v", err)
		}

		clk := common.NewMockClock(time.Unix(int64(testGenesisTs)+50_000, 0).UTC())
		env := &dposEnv{
			nomEng:   nomEng,
			nomStore: nomStore,
			hotCache: hot,
			cacheEng: cacheEng,
			cc:       cc,
			consEng:  consEng,
			elStore:  elStore,
			ptStore:  ptStore,
			dpos:     dpos,
			ap:       ap,
			mp:       mp,
			sup:      sup,
			mvm:      mvm,
			clock:    clk,
		}
		t.Cleanup(func() {
			_ = mp.Close()
			_ = consEng.Close()
			_ = cacheEng.Close()
			_ = nomEng.Close()
		})
		return env
	}

	builder := newDposEnv(t)
	nowUnix := uint64(builder.clock.Now().Unix())

	// Build 95 contiguous momentums (heights 2..96, spanning election ticks 0, 1, 2, 3):
	//   - Mutate delegating backer ZNN balances across ticks so proof-block weights
	//     change at intermediate uncommitted heights.
	//   - Execute Pillar.Update() send at height 70 and its ContractReceive at height 71
	//     (settling finished epoch 0 across ticks 0..1).
	const batchCount = 95
	batch := make([]*nom.DetailedMomentum, 0, batchCount)
	var pendingBackerSend types.Hash
	var pendingUpdateSend types.Hash

	for step := 0; step < batchCount; step++ {
		ms, release := builder.mp.GetFrontierMomentumStore()
		prevM, err := ms.Frontier()
		if err != nil {
			release()
			t.Fatalf("builder frontier: %v", err)
		}

		nextHeight := prevM.Height + 1
		slotTs := testGenesisTs + (nextHeight-1)*tk.BlockTime
		tick, err := tk.ToTick(slotTs)
		if err != nil {
			release()
			t.Fatalf("ToTick(%d): %v", slotTs, err)
		}
		ed, proofBlk, err := builder.ptStore.ResolveElection(ms, tick)
		if err != nil || ed == nil || proofBlk == nil {
			release()
			t.Fatalf("ResolveElection(tick=%d) at h=%d: ed=%v proof=%v err=%v", tick, nextHeight, ed, proofBlk, err)
		}
		slotIdx := int((slotTs - tk.TickStart(tick)) / tk.BlockTime)
		electedAddr := ed.Producers[slotIdx]
		electedKey, ok := prodByAddr[electedAddr]
		if !ok {
			release()
			t.Fatalf("unknown elected producer %s at h=%d", electedAddr, nextHeight)
		}

		var blocks []*nom.AccountBlock
		// Periodically shift ZNN between backerA and backerB so intermediate
		// proof-block heights carry distinct active pillar weights.
		switch nextHeight {
		case 10, 40:
			bA := pillars[0].backer
			bB := pillars[1].backer
			aHH, err := ms.GetAccountStore(bA.addr).Identifier()
			if err != nil {
				release()
				t.Fatalf("backerA frontier: %v", err)
			}
			sendBlk := signUserBlock(t, bA, &nom.AccountBlock{
				Version:              1,
				ChainIdentifier:      params.ChainIdentifier(),
				BlockType:            nom.BlockTypeUserSend,
				PreviousHash:         aHH.Hash,
				Height:               aHH.Height + 1,
				MomentumAcknowledged: prevM.Identifier(),
				Address:              bA.addr,
				ToAddress:            bB.addr,
				Amount:               common.FromUint64(25_000_000_000),
				TokenStandard:        types.ZnnTokenStandard,
				FusedPlasma:          21_000,
			})
			blocks = append(blocks, sendBlk)
			pendingBackerSend = sendBlk.Hash

		case 11, 41:
			bB := pillars[1].backer
			bHH, err := ms.GetAccountStore(bB.addr).Identifier()
			if err != nil {
				release()
				t.Fatalf("backerB frontier: %v", err)
			}
			recvBlk := signUserBlock(t, bB, &nom.AccountBlock{
				Version:              1,
				ChainIdentifier:      params.ChainIdentifier(),
				BlockType:            nom.BlockTypeUserReceive,
				PreviousHash:         bHH.Hash,
				Height:               bHH.Height + 1,
				MomentumAcknowledged: prevM.Identifier(),
				Address:              bB.addr,
				FromBlockHash:        pendingBackerSend,
				FusedPlasma:          21_000,
			})
			blocks = append(blocks, recvBlk)
			pendingBackerSend = types.ZeroHash

		case 70:
			cHH, err := ms.GetAccountStore(caller.addr).Identifier()
			if err != nil {
				release()
				t.Fatalf("caller frontier: %v", err)
			}
			updSend := signUserBlock(t, caller, &nom.AccountBlock{
				Version:              1,
				ChainIdentifier:      params.ChainIdentifier(),
				BlockType:            nom.BlockTypeUserSend,
				PreviousHash:         cHH.Hash,
				Height:               cHH.Height + 1,
				MomentumAcknowledged: prevM.Identifier(),
				Address:              caller.addr,
				ToAddress:            types.PillarContract,
				Amount:               common.Uint256{},
				TokenStandard:        types.ZenonTokenStandard{},
				Data:                 abi_common.PackUpdate(),
				FusedPlasma:          105_000,
			})
			blocks = append(blocks, updSend)
			pendingUpdateSend = updSend.Hash

		case 71:
			vctx := verifier.NewStoreContext(ms, builder.mp, nil, params).
				WithMomentumStoreLoader(builder.mp.GetMomentumStoreAt)
			genTx, methodErr, gErr := builder.sup.GenerateContractReceive(
				vctx,
				types.PillarContract,
				pendingUpdateSend,
				prevM.Identifier(),
				builder.mp.GetMomentumStoreAt,
			)
			if methodErr != nil || gErr != nil || genTx == nil {
				release()
				t.Fatalf("GenerateContractReceive(Pillar.Update) at h=71: methodErr=%v err=%v", methodErr, gErr)
			}
			blocks = append(blocks, genTx.Block)
			pendingUpdateSend = types.ZeroHash
		}

		candM := &nom.Momentum{
			Version:         1,
			ChainIdentifier: params.ChainIdentifier(),
			PreviousHash:    prevM.Hash,
			Height:          nextHeight,
			TimestampUnix:   slotTs,
			Content:         nom.NewMomentumContent(blocks),
			PublicKey:       append([]byte(nil), electedKey.pub...),
		}
		// Compute ChangesHash first, then sign and verify full seal via LegacyDposV1.
		draftTx, err := builder.mvm.ApplyMomentum(ms, &nom.DetailedMomentum{
			Momentum:      candM,
			AccountBlocks: blocks,
		}, supervisor.ApplyMomentumOptions{
			NowUnix:          nowUnix,
			SkipHeaderVerify: true,
			BuildChangesHash: true,
			StoreLoader:      builder.mp.GetMomentumStoreAt,
		})
		if err != nil {
			release()
			t.Fatalf("draft ApplyMomentum h=%d: %v", nextHeight, err)
		}
		signedM := draftTx.Detailed.Momentum
		signedM.Hash = signedM.ComputeHash()
		signedM.Signature = ed25519.Sign(electedKey.priv, signedM.Hash[:])

		verifiedTx, err := builder.mvm.ApplyMomentum(ms, &nom.DetailedMomentum{
			Momentum:      signedM,
			AccountBlocks: draftTx.Detailed.AccountBlocks,
		}, supervisor.ApplyMomentumOptions{
			NowUnix:      nowUnix,
			SealVerifier: builder.dpos,
			StoreLoader:  builder.mp.GetMomentumStoreAt,
		})
		release()
		if err != nil {
			t.Fatalf("verified ApplyMomentum h=%d: %v", nextHeight, err)
		}
		if err := builder.mp.AddMomentumTransaction(verifiedTx); err != nil {
			t.Fatalf("builder commit h=%d: %v", nextHeight, err)
		}
		batch = append(batch, verifiedTx.Detailed)
	}

	// Fresh syncer node at height 1: import all 95 momentums in a SINGLE Stage-4
	// coalesced chunk (MaxBatchSize = 256) with real LegacyDposV1 + PointStore!
	syncer := newDposEnv(t)
	pipe, err := pipeline.New(pipeline.Config{
		MomentumPool:     syncer.mp,
		NomStore:         syncer.nomStore,
		HotCache:         syncer.hotCache,
		MomentumVM:       syncer.mvm,
		SealVerifier:     syncer.dpos,
		Params:           params,
		Clock:            syncer.clock,
		MaxBatchSize:     256,
		PreverifyWorkers: 4,
		PrefetchWorkers:  4,
	})
	if err != nil {
		t.Fatalf("pipeline.New: %v", err)
	}

	res, err := pipe.ImportBatch(context.Background(), batch, pipeline.ImportOptions{
		NowUnix: nowUnix,
	})
	if err != nil {
		t.Fatalf("ImportBatch 95 momentums with real LegacyDposV1 failed: %v", err)
	}
	if res.Imported != batchCount {
		t.Fatalf("Imported = %d, want %d", res.Imported, batchCount)
	}
	if res.CoalescedCommits != 1 {
		t.Fatalf("CoalescedCommits = %d, want 1 single coalesced commit", res.CoalescedCommits)
	}
	if syncer.mp.Height() != 96 || syncer.mp.Hash() != builder.mp.Hash() {
		t.Fatalf("syncer frontier = (%d, %s), want (%d, %s)",
			syncer.mp.Height(), syncer.mp.Hash(), builder.mp.Height(), builder.mp.Hash())
	}
}

func BenchmarkPipelineParallelVsSerial(b *testing.B) {
	alice := makeKey(50)
	bob := makeKey(51)
	funded := []testKey{alice, bob}

	const batchLen = 32
	batch := buildSyntheticChain(b, batchLen, funded)

	b.Run("Serial", func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			node := newTestNode(b, funded)
			p, _ := pipeline.New(pipeline.Config{
				MomentumPool: node.mp,
				NomStore:     node.nomStore,
				MomentumVM:   node.mvm,
				Params:       node.params,
				Clock:        node.clock,

				SealVerifier: nopSealVerifier{},
			})
			nowUnix := uint64(node.clock.Now().Unix())
			b.StartTimer()
			if _, err := p.ImportSerial(context.Background(), batch, pipeline.ImportOptions{NowUnix: nowUnix}); err != nil {
				b.Fatalf("ImportSerial: %v", err)
			}
			b.StopTimer()
			node.close()
		}
		b.ReportMetric(float64(batchLen*b.N)/b.Elapsed().Seconds(), "momentums/s")
	})

	b.Run("Pipeline4Stage", func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			node := newTestNode(b, funded)
			p, _ := pipeline.New(pipeline.Config{
				MomentumPool:     node.mp,
				NomStore:         node.nomStore,
				HotCache:         node.hotCache,
				MomentumVM:       node.mvm,
				Params:           node.params,
				Clock:            node.clock,
				MaxBatchSize:     256,
				PreverifyWorkers: runtime.GOMAXPROCS(0),
				PrefetchWorkers:  8,

				SealVerifier: nopSealVerifier{},
			})
			nowUnix := uint64(node.clock.Now().Unix())
			b.StartTimer()
			if _, err := p.ImportBatch(context.Background(), batch, pipeline.ImportOptions{NowUnix: nowUnix}); err != nil {
				b.Fatalf("ImportBatch: %v", err)
			}
			b.StopTimer()
			node.close()
		}
		b.ReportMetric(float64(batchLen*b.N)/b.Elapsed().Seconds(), "momentums/s")
	})
}
