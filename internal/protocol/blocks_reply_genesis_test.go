package protocol_test

import (
	"bytes"
	"crypto/ed25519"
	"encoding/binary"
	"io"
	"sync/atomic"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/codec/rlp"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// LUP-192 (#55): serving GetBlocksMsg for the genesis momentum must not read
// the genesis account blocks, because BlocksMsg strips genesis Content and
// AccountBlocks on the wire (spec/08 §2.1). The reply bytes must not change.
//
// These tests use a small synthetic genesis with nonempty Content, which is
// enough to observe whether genesis account blocks are read and keeps the
// suite cheap under -race on small CI runners. It is built by hand:
// internal/protocol and internal/genesis share layer L7, and test/dag forbids
// that same-layer import in tests too. The one test that needs the real
// 14,094-block mainnet genesis from the genesis builder,
// TestBuildBlocksResponseMainnetGenesis, is in test/protocolgenesis.

const (
	// syntheticGenesisAccounts plain accounts plus the four embedded contracts
	// that every built genesis carries a block for (Pillar, Token, Plasma,
	// Swap).
	syntheticGenesisAccounts   = 8
	syntheticGenesisBlockCount = syntheticGenesisAccounts + 4

	// syntheticGenesisTimestamp is the mainnet genesis timestamp.
	syntheticGenesisTimestamp = 1_637_755_200
)

// countingKVReader sits between a served MomentumStore and its frontier view.
// It counts point reads in the account-store namespace ([0x03] || addr || ...),
// point reads of individually watched keys, and iterator opens, and can
// substitute stored values to simulate on-disk corruption or loss.
type countingKVReader struct {
	inner     storage.KVReader
	accountNS byte
	overrides map[string]kvOverride
	watched   map[string]*atomic.Int64 // fixed before use; only the counters change

	total   atomic.Int64
	account atomic.Int64
	iters   atomic.Int64
}

type kvOverride struct {
	val     []byte
	missing bool
}

type nopCloser struct{}

func (nopCloser) Close() error { return nil }

func (r *countingKVReader) Get(key []byte) ([]byte, io.Closer, error) {
	r.total.Add(1)
	if len(key) > 0 && key[0] == r.accountNS {
		r.account.Add(1)
	}
	if c, ok := r.watched[string(key)]; ok {
		c.Add(1)
	}
	if o, ok := r.overrides[string(key)]; ok {
		if o.missing {
			return nil, nil, storage.ErrNotFound
		}
		return o.val, nopCloser{}, nil
	}
	return r.inner.Get(key)
}

func (r *countingKVReader) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	r.iters.Add(1)
	return r.inner.NewIter(lower, upper)
}

// hits returns how many point reads hit key, which must have been passed to
// blocksReplyFixture.reader as a watched key.
func (r *countingKVReader) hits(key string) int64 {
	return r.watched[key].Load()
}

func (r *countingKVReader) reset() {
	r.total.Store(0)
	r.account.Store(0)
	r.iters.Store(0)
	for _, c := range r.watched {
		c.Store(0)
	}
}

// Raw MomentumStore keys, for watching and overriding reads.
func momentumHeightByHashKey(h types.Hash) string {
	return string(append([]byte{chain.PrefixHeightByHash}, h[:]...))
}

func momentumEntryByHeightKey(height uint64) string {
	var k [9]byte
	k[0] = chain.PrefixEntryByHeight
	binary.BigEndian.PutUint64(k[1:], height)
	return string(k[:])
}

func accountBlockEntryKey(hdr types.AccountHeader) string {
	pref := chain.AccountStorePrefix(hdr.Address)
	k := append([]byte(nil), pref[:]...)
	k = append(k, chain.PrefixEntryByHeight)
	k = binary.BigEndian.AppendUint64(k, hdr.Height)
	return string(k)
}

// syntheticGenesis is a chain-1 genesis momentum that confirms
// syntheticGenesisBlockCount account blocks. It has the shape
// genesis.BuildGenesis gives a genesis: an unsigned height-1 momentum with no
// previous hash, confirming one unsigned height-1 genesis-receive block per
// account, each acknowledging no momentum.
func syntheticGenesis() *nom.DetailedMomentum {
	addrs := []types.Address{types.PillarContract, types.TokenContract, types.PlasmaContract, types.SwapContract}
	for i := 0; i < syntheticGenesisAccounts; i++ {
		addrs = append(addrs, makePKey(byte(0x60+i)).addr)
	}
	byHash := make(map[types.Hash]*nom.AccountBlock, len(addrs))
	blocks := make([]*nom.AccountBlock, 0, len(addrs))
	for i, addr := range addrs {
		blk := &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      1,
			BlockType:            nom.BlockTypeGenesisReceive,
			PreviousHash:         types.ZeroHash,
			Height:               1,
			MomentumAcknowledged: types.ZeroHashHeight,
			Address:              addr,
			ChangesHash:          makeHash(0x6e00 + uint64(i)),
		}
		blk.Hash = blk.ComputeHash()
		byHash[blk.Hash] = blk
		blocks = append(blocks, blk)
	}

	m := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		PreviousHash:    types.ZeroHash,
		Height:          1,
		TimestampUnix:   syntheticGenesisTimestamp,
		Data:            []byte("lup-192 synthetic genesis"),
		Content:         nom.NewMomentumContent(blocks),
		ChangesHash:     makeHash(1),
	}
	m.Hash = m.ComputeHash()

	ordered := make([]*nom.AccountBlock, 0, len(m.Content))
	for _, hdr := range m.Content {
		ordered = append(ordered, byHash[hdr.Hash])
	}
	return &nom.DetailedMomentum{Momentum: m, AccountBlocks: ordered}
}

// blocksReplyFixture is a VersionedStore holding a genesis at height 1
// followed by momentums that each confirm one or more account blocks.
type blocksReplyFixture struct {
	vs        *storage.VersionedStore
	genesis   *nom.DetailedMomentum   // as built, with every genesis account block
	chain     []*nom.DetailedMomentum // heights 2.., AccountBlocks in Content order
	producer  pKey
	recipient pKey
	frontiers map[types.Address]types.HashHeight
}

// newBlocksReplyFixture commits syntheticGenesis and nothing else.
func newBlocksReplyFixture(t *testing.T) *blocksReplyFixture {
	t.Helper()
	eng := storage.NewMemEngine()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	t.Cleanup(func() {
		_ = vs.Close()
		_ = eng.Close()
	})

	f := &blocksReplyFixture{
		vs:        vs,
		producer:  makePKey(0x30),
		recipient: makePKey(0x31),
		frontiers: make(map[types.Address]types.HashHeight),
	}
	f.commit(t, syntheticGenesis())
	return f
}

// newSyntheticFixture is newBlocksReplyFixture followed by extraHeights
// momentums that each confirm blocksPerHeight blocks.
func newSyntheticFixture(t *testing.T, extraHeights, blocksPerHeight int) *blocksReplyFixture {
	t.Helper()
	f := newBlocksReplyFixture(t)
	if n := len(f.genesis.Momentum.Content); n != syntheticGenesisBlockCount || len(f.genesis.AccountBlocks) != n {
		t.Fatalf("synthetic genesis confirms %d blocks (%d built), want %d", n, len(f.genesis.AccountBlocks), syntheticGenesisBlockCount)
	}
	senders := make([]pKey, blocksPerHeight)
	for i := range senders {
		senders[i] = makePKey(byte(0x40 + i))
	}
	for i := 0; i < extraHeights; i++ {
		h := f.tip().Height + 1
		data := make([][]byte, len(senders))
		for j := range data {
			data[j] = []byte{byte(h), byte(j)}
		}
		f.commit(t, f.next(t, senders, data))
	}
	return f
}

func (f *blocksReplyFixture) tip() *nom.Momentum {
	if len(f.chain) == 0 {
		return f.genesis.Momentum
	}
	return f.chain[len(f.chain)-1].Momentum
}

// next builds, without committing, the momentum after the current tip. It
// confirms one send block from each sender, in order, and block i carries
// data[i]. Building is deterministic, so a candidate can be rebuilt with
// different data until it has the wanted size.
func (f *blocksReplyFixture) next(t *testing.T, senders []pKey, data [][]byte) *nom.DetailedMomentum {
	t.Helper()
	prev := f.tip()
	h := prev.Height + 1
	byHash := make(map[types.Hash]*nom.AccountBlock, len(senders))
	blocks := make([]*nom.AccountBlock, 0, len(senders))
	for i, k := range senders {
		fr := f.frontiers[k.addr]
		blk := signPUserBlock(t, k, &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      prev.ChainIdentifier,
			BlockType:            nom.BlockTypeUserSend,
			PreviousHash:         fr.Hash,
			Height:               fr.Height + 1,
			MomentumAcknowledged: prev.Identifier(),
			Address:              k.addr,
			ToAddress:            f.recipient.addr,
			Amount:               common.FromUint64(1_000*h + uint64(i)),
			TokenStandard:        types.ZnnTokenStandard,
			Data:                 data[i],
			FusedPlasma:          21_000,
			BasePlasma:           21_000,
			TotalPlasma:          21_000,
			ChangesHash:          makeHash(100*h + uint64(i)),
		})
		byHash[blk.Hash] = blk
		blocks = append(blocks, blk)
	}

	m := &nom.Momentum{
		Version:         1,
		ChainIdentifier: prev.ChainIdentifier,
		PreviousHash:    prev.Hash,
		Height:          h,
		TimestampUnix:   prev.TimestampUnix + 10,
		Content:         nom.NewMomentumContent(blocks),
		ChangesHash:     makeHash(h),
		PublicKey:       append([]byte(nil), f.producer.pub...),
	}
	m.Hash = m.ComputeHash()
	m.Signature = ed25519.Sign(f.producer.priv, m.Hash[:])

	ordered := make([]*nom.AccountBlock, 0, len(m.Content))
	for _, hdr := range m.Content {
		ordered = append(ordered, byHash[hdr.Hash])
	}
	return &nom.DetailedMomentum{Momentum: m, AccountBlocks: ordered}
}

// commit writes dm as the new tip: first the height-1 genesis, then momentums
// built by next from the current tip.
func (f *blocksReplyFixture) commit(t *testing.T, dm *nom.DetailedMomentum) {
	t.Helper()
	m := dm.Momentum
	view := f.vs.AcquireView()
	ov := storage.NewFlatOverlay(view, nil, nil)
	oms := chain.NewMomentumStoreOverlay(ov, nil, nil)
	for _, blk := range dm.AccountBlocks {
		if err := oms.GetAccountStore(blk.Address).SetFrontier(blk); err != nil {
			view.Release()
			t.Fatalf("SetFrontier(account %s @%d): %v", blk.Address, blk.Height, err)
		}
	}
	if err := oms.SetFrontier(m); err != nil {
		view.Release()
		t.Fatalf("SetFrontier(momentum %d): %v", m.Height, err)
	}
	patch := ov.Changes()
	view.Release()
	if err := f.vs.Add(m.Height, m.Hash, patch); err != nil {
		t.Fatalf("commit momentum %d: %v", m.Height, err)
	}
	for _, blk := range dm.AccountBlocks {
		f.frontiers[blk.Address] = blk.Identifier()
	}
	if m.Height == 1 {
		f.genesis = dm
		return
	}
	f.chain = append(f.chain, dm)
}

// nextWithWireLen builds, without committing, the momentum after the current
// tip with one send block from sender, padding that block's Data so the
// momentum's BlocksMsg item (EncodeBlocksMsgWireRLP) is exactly wireLen bytes.
func (f *blocksReplyFixture) nextWithWireLen(t *testing.T, sender pKey, wireLen int) *nom.DetailedMomentum {
	t.Helper()
	pad := 0
	// RLP length prefixes grow with the payload, so correct the padding until
	// the size settles; around 2 MiB every prefix is stable after one step.
	for attempt := 0; attempt < 4; attempt++ {
		dm := f.next(t, []pKey{sender}, [][]byte{bytes.Repeat([]byte{0xa5}, pad)})
		enc, err := dm.EncodeBlocksMsgWireRLP()
		if err != nil {
			t.Fatalf("EncodeBlocksMsgWireRLP(padded momentum): %v", err)
		}
		if len(enc) == wireLen {
			return dm
		}
		pad += wireLen - len(enc)
		if pad < 0 {
			t.Fatalf("momentum encodes to %d bytes with no padding, want %d", len(enc), wireLen)
		}
	}
	t.Fatalf("could not pad momentum to a %d-byte BlocksMsg item", wireLen)
	return nil
}

// reader returns a read-only MomentumStore over the current frontier, with
// no hot cache, so every store read reaches the counting reader. Reads of
// each watched key are counted individually.
func (f *blocksReplyFixture) reader(t *testing.T, overrides map[string]kvOverride, watch ...string) (*countingKVReader, *chain.MomentumStore) {
	t.Helper()
	view := f.vs.AcquireView()
	t.Cleanup(view.Release)
	ns := chain.AccountStorePrefix(types.Address{})
	r := &countingKVReader{inner: view, accountNS: ns[0], overrides: overrides, watched: make(map[string]*atomic.Int64, len(watch))}
	for _, k := range watch {
		r.watched[k] = new(atomic.Int64)
	}
	return r, chain.NewMomentumStoreReader(r, nil, nil, nil)
}

func (f *blocksReplyFixture) height(h uint64) *nom.DetailedMomentum {
	if h == 1 {
		return f.genesis
	}
	return f.chain[h-2]
}

// legacyBuildBlocksResponse is BuildBlocksResponse as it was before LUP-192,
// copied verbatim apart from package qualifiers: every momentum, genesis
// included, is loaded with all of its account blocks before it is encoded.
// test/protocolgenesis keeps an identical copy for the mainnet genesis test.
func legacyBuildBlocksResponse(ms *chain.MomentumStore, hashes []types.Hash) (payload []byte, blockCount int, uniqueCount uint64, missCount uint64, err error) {
	if len(hashes) > protocol.MaxBlockFetch {
		hashes = hashes[:protocol.MaxBlockFetch]
	}
	seen := make(map[types.Hash]struct{}, len(hashes))
	var body []byte

	for _, h := range hashes {
		if _, dup := seen[h]; dup {
			continue
		}
		seen[h] = struct{}{}
		uniqueCount++

		dm, loadErr := protocol.LoadCanonicalDetailedMomentum(ms, h)
		if loadErr != nil {
			return nil, 0, uniqueCount, missCount, loadErr
		}
		if dm == nil {
			missCount++
			continue
		}
		enc, encErr := dm.EncodeBlocksMsgWireRLP()
		if encErr != nil {
			return nil, 0, uniqueCount, missCount, encErr
		}
		if len(body)+len(enc) > protocol.MaxMessageSize-16 {
			break
		}
		body = append(body, enc...)
		blockCount++
		if dm.Momentum != nil && dm.Momentum.Height == 1 {
			break
		}
		if blockCount >= protocol.MaxBlocksResponse || len(body) > protocol.SoftResponseLimit {
			break
		}
	}

	out := rlp.AppendList(nil, body)
	if len(out) > protocol.MaxMessageSize {
		return nil, 0, uniqueCount, missCount, protocol.ErrMsgTooLarge
	}
	return out, blockCount, uniqueCount, missCount, nil
}

func TestBuildBlocksResponseNonGenesisLoadsAllAccountBlocks(t *testing.T) {
	f := newSyntheticFixture(t, 3, 5)
	r, ms := f.reader(t, nil)

	// Non-genesis heights still load and carry every confirmed block.
	req := []types.Hash{f.height(4).Momentum.Hash, f.height(3).Momentum.Hash, f.height(2).Momentum.Hash}
	want := []*nom.DetailedMomentum{f.height(4), f.height(3), f.height(2)}
	wantReads := 0
	for _, dm := range want {
		if len(dm.AccountBlocks) == 0 {
			t.Fatalf("fixture height %d confirms no account blocks", dm.Momentum.Height)
		}
		wantReads += len(dm.AccountBlocks)
	}

	got, cnt, _, misses, err := protocol.BuildBlocksResponse(ms, req)
	if err != nil {
		t.Fatalf("BuildBlocksResponse(h4, h3, h2): %v", err)
	}
	if cnt != len(want) || misses != 0 {
		t.Fatalf("BuildBlocksResponse(h4, h3, h2) = (cnt=%d misses=%d), want (%d, 0)", cnt, misses, len(want))
	}
	if n := r.account.Load(); n != int64(wantReads) {
		t.Fatalf("non-genesis reply made %d account-store reads, want %d (one per confirmed block)", n, wantReads)
	}
	independent, err := protocol.EncodeBlocksMsg(want)
	if err != nil {
		t.Fatalf("EncodeBlocksMsg(expected): %v", err)
	}
	if !bytes.Equal(got, independent) {
		t.Fatalf("non-genesis reply differs from EncodeBlocksMsg(expected)")
	}
	legacy, _, _, _, err := legacyBuildBlocksResponse(ms, req)
	if err != nil || !bytes.Equal(got, legacy) {
		t.Fatalf("non-genesis reply differs from pre-fix path (legacy err=%v)", err)
	}
	dec, err := protocol.DecodeBlocksMsg(got)
	if err != nil || len(dec) != len(want) {
		t.Fatalf("DecodeBlocksMsg = (%d items, %v), want %d", len(dec), err, len(want))
	}
	for i, dm := range dec {
		if dm.Momentum.Hash != want[i].Momentum.Hash || len(dm.Momentum.Content) != len(want[i].Momentum.Content) {
			t.Fatalf("item %d = momentum %s with %d content, want %s with %d",
				i, dm.Momentum.Hash, len(dm.Momentum.Content), want[i].Momentum.Hash, len(want[i].Momentum.Content))
		}
		if len(dm.AccountBlocks) != len(want[i].AccountBlocks) {
			t.Fatalf("item %d carries %d account blocks, want %d", i, len(dm.AccountBlocks), len(want[i].AccountBlocks))
		}
		for j, blk := range dm.AccountBlocks {
			if blk.Hash != want[i].AccountBlocks[j].Hash || blk.Hash != dm.Momentum.Content[j].Hash {
				t.Fatalf("item %d block %d = %s, want %s in Content order", i, j, blk.Hash, want[i].AccountBlocks[j].Hash)
			}
		}
	}
}

// TestBuildBlocksResponseMatchesPreFixPathAcrossRequestShapes compares the
// payload and lookup stats with the pre-fix path for requests that mix
// genesis, non-genesis, duplicate and unknown hashes. Only emitted non-genesis
// momentums read account blocks; the pre-fix path also read every genesis
// block whenever it emitted genesis.
func TestBuildBlocksResponseMatchesPreFixPathAcrossRequestShapes(t *testing.T) {
	f := newSyntheticFixture(t, 3, 5)
	g, h2, h3, h4 := f.height(1).Momentum.Hash, f.height(2).Momentum.Hash, f.height(3).Momentum.Hash, f.height(4).Momentum.Hash
	unknown := makeHash(0xdead)

	cases := []struct {
		name string
		req  []types.Hash
	}{
		{"genesis", []types.Hash{g}},
		{"genesis twice", []types.Hash{g, g}},
		{"genesis first stops reply", []types.Hash{g, h2, h3}},
		{"genesis mid request", []types.Hash{h3, g, h4}},
		{"unknown then genesis", []types.Hash{unknown, g}},
		{"duplicates and unknown", []types.Hash{h4, h3, unknown, h3, h2, g}},
		{"non-genesis only", []types.Hash{h2, h3, h4}},
		{"unknown only", []types.Hash{unknown}},
		{"empty", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, ms := f.reader(t, nil)
			wantPayload, wantCnt, wantUnique, wantMiss, wantErr := legacyBuildBlocksResponse(ms, tc.req)
			if wantErr != nil {
				t.Fatalf("legacy: %v", wantErr)
			}
			legacyReads := r.account.Load()
			r.reset()
			got, cnt, unique, miss, err := protocol.BuildBlocksResponse(ms, tc.req)
			if err != nil {
				t.Fatalf("BuildBlocksResponse: %v", err)
			}
			if !bytes.Equal(got, wantPayload) {
				t.Fatalf("payload differs from pre-fix path:\n got %x\nwant %x", got, wantPayload)
			}
			if cnt != wantCnt || unique != wantUnique || miss != wantMiss {
				t.Fatalf("stats = (cnt=%d unique=%d miss=%d), want (%d, %d, %d)", cnt, unique, miss, wantCnt, wantUnique, wantMiss)
			}
			dec, err := protocol.DecodeBlocksMsg(got)
			if err != nil {
				t.Fatalf("DecodeBlocksMsg: %v", err)
			}
			wantReads, genesisReads := 0, 0
			for _, dm := range dec {
				if dm.Momentum.Height == 1 {
					genesisReads = len(f.genesis.AccountBlocks)
				} else {
					wantReads += len(f.height(dm.Momentum.Height).AccountBlocks)
				}
			}
			if n := r.account.Load(); n != int64(wantReads) {
				t.Fatalf("account-store reads = %d, want %d (emitted non-genesis blocks only)", n, wantReads)
			}
			if legacyReads != int64(wantReads+genesisReads) {
				t.Fatalf("pre-fix account-store reads = %d, want %d (+%d genesis blocks)", legacyReads, wantReads+genesisReads, genesisReads)
			}
		})
	}
}

// TestBuildBlocksResponseSoftLimitBoundaryBeforeGenesis pins the
// SoftResponseLimit check (len(body) > 2,097,152, after append) when genesis
// follows a large momentum. At exactly the limit the builder goes on, visits
// genesis without reading its account blocks, and emits it as the second
// block. One byte over, it stops after the first block and never looks up
// genesis.
func TestBuildBlocksResponseSoftLimitBoundaryBeforeGenesis(t *testing.T) {
	if protocol.SoftResponseLimit != 2_097_152 {
		t.Fatalf("SoftResponseLimit = %d, want 2,097,152", protocol.SoftResponseLimit)
	}
	f := newSyntheticFixture(t, 0, 0)
	sender := makePKey(0x50)
	atLimit := f.nextWithWireLen(t, sender, protocol.SoftResponseLimit)
	f.commit(t, atLimit)
	overLimit := f.nextWithWireLen(t, sender, protocol.SoftResponseLimit+1)
	f.commit(t, overLimit)
	gen := f.genesis
	genWire, err := gen.EncodeBlocksMsgWireRLP()
	if err != nil {
		t.Fatalf("EncodeBlocksMsgWireRLP(genesis): %v", err)
	}
	genKey := momentumHeightByHashKey(gen.Momentum.Hash)

	cases := []struct {
		name       string
		first      *nom.DetailedMomentum
		wantBody   int
		wantBlocks int
		wantUnique uint64
		wantLooked int64 // point reads of genesis's height-by-hash key
		wantItems  []*nom.DetailedMomentum
	}{
		{
			name:     "body exactly at limit emits genesis second",
			first:    atLimit,
			wantBody: protocol.SoftResponseLimit + len(genWire), wantBlocks: 2, wantUnique: 2, wantLooked: 1,
			wantItems: []*nom.DetailedMomentum{atLimit, gen},
		},
		{
			name:     "body one byte over limit stops before genesis",
			first:    overLimit,
			wantBody: protocol.SoftResponseLimit + 1, wantBlocks: 1, wantUnique: 1, wantLooked: 0,
			wantItems: []*nom.DetailedMomentum{overLimit},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := []types.Hash{tc.first.Momentum.Hash, gen.Momentum.Hash}
			r, ms := f.reader(t, nil, genKey)
			legacy, lCnt, lUnique, lMiss, err := legacyBuildBlocksResponse(ms, req)
			if err != nil {
				t.Fatalf("legacy: %v", err)
			}
			r.reset()
			got, cnt, unique, miss, err := protocol.BuildBlocksResponse(ms, req)
			if err != nil {
				t.Fatalf("BuildBlocksResponse: %v", err)
			}
			if cnt != tc.wantBlocks || unique != tc.wantUnique || miss != 0 {
				t.Fatalf("stats = (blocks=%d unique=%d miss=%d), want (%d, %d, 0)", cnt, unique, miss, tc.wantBlocks, tc.wantUnique)
			}
			if lCnt != cnt || lUnique != unique || lMiss != miss || !bytes.Equal(got, legacy) {
				t.Fatalf("reply differs from pre-fix path: stats (%d, %d, %d) vs pre-fix (%d, %d, %d), payload equal=%v",
					cnt, unique, miss, lCnt, lUnique, lMiss, bytes.Equal(got, legacy))
			}
			if n := r.hits(genKey); n != tc.wantLooked {
				t.Fatalf("genesis lookups = %d, want %d", n, tc.wantLooked)
			}
			// Only the padded momentum's single block is read; a visited
			// genesis adds no account-store reads.
			if n := r.account.Load(); n != int64(len(tc.first.AccountBlocks)) {
				t.Fatalf("account-store reads = %d, want %d", n, len(tc.first.AccountBlocks))
			}
			body, rest, err := rlp.SplitList(got)
			if err != nil || len(rest) != 0 {
				t.Fatalf("reply is not a single RLP list: rest=%d err=%v", len(rest), err)
			}
			if len(body) != tc.wantBody {
				t.Fatalf("reply body = %d bytes, want %d", len(body), tc.wantBody)
			}
			want, err := protocol.EncodeBlocksMsg(tc.wantItems)
			if err != nil {
				t.Fatalf("EncodeBlocksMsg(expected): %v", err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("reply differs from EncodeBlocksMsg(expected items)")
			}
		})
	}
}

// TestBuildBlocksResponseGenesisStoreFaults pins how store faults surface.
// Faults in the genesis momentum itself are still errors or misses exactly as
// before. A fault in a genesis account block no longer fails the reply,
// because those blocks are not read; this matches go-zenon, whose GetBlock
// ignores account-block read errors and whose SendBlocks strips the genesis
// body. A fault in a non-genesis account block still fails the reply.
func TestBuildBlocksResponseGenesisStoreFaults(t *testing.T) {
	f := newSyntheticFixture(t, 1, 5)
	gen := f.genesis.Momentum
	clean, err := protocol.EncodeBlocksMsg([]*nom.DetailedMomentum{f.genesis})
	if err != nil {
		t.Fatalf("EncodeBlocksMsg(genesis): %v", err)
	}
	emptyReply := rlp.AppendList(nil, nil)

	genHdr := gen.Content[len(gen.Content)/2]
	h2 := f.height(2)
	h2Hdr := h2.Momentum.Content[0]

	cases := []struct {
		name      string
		overrides map[string]kvOverride
		req       []types.Hash
		// pre-fix path
		legacyErr bool
		// fixed path
		wantErr     bool
		wantPayload []byte
		wantMiss    uint64
	}{
		{
			name:      "corrupt genesis account block",
			overrides: map[string]kvOverride{accountBlockEntryKey(genHdr): {val: []byte{0xff, 0x00, 0xff}}},
			req:       []types.Hash{gen.Hash},
			legacyErr: true, wantPayload: clean,
		},
		{
			name:      "missing genesis account block",
			overrides: map[string]kvOverride{accountBlockEntryKey(genHdr): {missing: true}},
			req:       []types.Hash{gen.Hash},
			legacyErr: true, wantPayload: clean,
		},
		{
			name:      "corrupt genesis momentum entry",
			overrides: map[string]kvOverride{momentumEntryByHeightKey(1): {val: []byte{0xff, 0x00, 0xff}}},
			req:       []types.Hash{gen.Hash},
			legacyErr: true, wantErr: true,
		},
		{
			name:      "corrupt genesis height-by-hash index",
			overrides: map[string]kvOverride{momentumHeightByHashKey(gen.Hash): {val: []byte{0x00, 0x01}}},
			req:       []types.Hash{gen.Hash},
			legacyErr: true, wantErr: true,
		},
		{
			name:        "missing genesis momentum",
			overrides:   map[string]kvOverride{momentumHeightByHashKey(gen.Hash): {missing: true}},
			req:         []types.Hash{gen.Hash},
			wantPayload: emptyReply, wantMiss: 1,
		},
		{
			name:      "corrupt non-genesis account block",
			overrides: map[string]kvOverride{accountBlockEntryKey(h2Hdr): {val: []byte{0xff, 0x00, 0xff}}},
			req:       []types.Hash{h2.Momentum.Hash, gen.Hash},
			legacyErr: true, wantErr: true,
		},
		{
			name:      "missing non-genesis account block",
			overrides: map[string]kvOverride{accountBlockEntryKey(h2Hdr): {missing: true}},
			req:       []types.Hash{h2.Momentum.Hash},
			legacyErr: true, wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, ms := f.reader(t, tc.overrides)
			if _, _, _, _, lerr := legacyBuildBlocksResponse(ms, tc.req); (lerr != nil) != tc.legacyErr {
				t.Fatalf("pre-fix path err = %v, want error=%v", lerr, tc.legacyErr)
			}
			r.reset()
			got, _, _, miss, err := protocol.BuildBlocksResponse(ms, tc.req)
			if (err != nil) != tc.wantErr {
				t.Fatalf("BuildBlocksResponse err = %v, want error=%v", err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if !bytes.Equal(got, tc.wantPayload) {
				t.Fatalf("payload:\n got %x\nwant %x", got, tc.wantPayload)
			}
			if miss != tc.wantMiss {
				t.Fatalf("miss = %d, want %d", miss, tc.wantMiss)
			}
			if n := r.account.Load(); n != 0 {
				t.Fatalf("account-store reads = %d, want 0", n)
			}
		})
	}
}
