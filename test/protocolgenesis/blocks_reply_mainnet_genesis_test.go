// Package protocolgenesis_test holds tests that need both internal/protocol
// and internal/genesis. The two subsystems share layer L7 and neither may
// import the other, in tests or otherwise (spec/02 §2, enforced by test/dag),
// so a test that serves a genesis built by internal/genesis through
// internal/protocol has to live outside internal/.
package protocolgenesis_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"sync/atomic"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/codec/rlp"
	"github.com/zenon-network/go-zenon-v1/internal/genesis"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// LUP-192 (#55): serving GetBlocksMsg for the genesis momentum must not read
// the genesis account blocks, because BlocksMsg strips genesis Content and
// AccountBlocks on the wire (spec/08 §2.1). The reply bytes must not change.
//
// This is the one LUP-192 test that builds the real 14,094-block mainnet
// genesis. The request-shape, soft-limit and store-fault tests are in
// internal/protocol (blocks_reply_genesis_test.go) over a synthetic genesis.

const (
	// mainnetGenesisBlockCount is the number of account blocks confirmed by the
	// embedded chain-1 (mainnet) genesis momentum: the 14,090 configured
	// genesis blocks plus the embedded contracts' genesis blocks added by
	// BuildGenesis.
	mainnetGenesisBlockCount = 14_094

	// mainnetGenesisReplyLen and mainnetGenesisReplySHA256 pin the BlocksMsg
	// payload that upstream go-zenon (GetBlock + SendBlocks) sends for a
	// GetBlocksMsg naming only the mainnet genesis hash. The digest was taken
	// from the reference implementation, not from this codebase.
	mainnetGenesisReplyLen    = 222
	mainnetGenesisReplySHA256 = "2d3914ee317094e6b594ee2435629eb76b94298b86861e55cf50cd7f79c081c3"
)

// countingKVReader sits between a served MomentumStore and its frontier view.
// It counts point reads, point reads in the account-store namespace
// ([0x03] || addr || ...), and iterator opens.
type countingKVReader struct {
	inner     storage.KVReader
	accountNS byte

	total   atomic.Int64
	account atomic.Int64
	iters   atomic.Int64
}

func (r *countingKVReader) Get(key []byte) ([]byte, io.Closer, error) {
	r.total.Add(1)
	if len(key) > 0 && key[0] == r.accountNS {
		r.account.Add(1)
	}
	return r.inner.Get(key)
}

func (r *countingKVReader) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	r.iters.Add(1)
	return r.inner.NewIter(lower, upper)
}

func (r *countingKVReader) reset() {
	r.total.Store(0)
	r.account.Store(0)
	r.iters.Store(0)
}

// legacyBuildBlocksResponse is BuildBlocksResponse as it was before LUP-192,
// copied verbatim apart from package qualifiers: every momentum, genesis
// included, is loaded with all of its account blocks before it is encoded.
// internal/protocol's blocks_reply_genesis_test.go keeps an identical copy.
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

// TestBuildBlocksResponseMainnetGenesis builds the real embedded mainnet
// genesis. Serving it makes no account-store reads where the pre-fix path read
// all 14,094 genesis blocks, and the reply is the 222-byte payload upstream
// go-zenon sends.
func TestBuildBlocksResponseMainnetGenesis(t *testing.T) {
	cfg, err := genesis.LoadEmbeddedAlphanetGenesis()
	if err != nil {
		t.Fatalf("LoadEmbeddedAlphanetGenesis: %v", err)
	}
	res, err := genesis.BuildGenesis(cfg)
	if err != nil {
		t.Fatalf("BuildGenesis: %v", err)
	}
	full := res.Detailed // as built, with every genesis account block
	gen := full.Momentum
	if n := len(gen.Content); n != mainnetGenesisBlockCount || len(full.AccountBlocks) != n {
		t.Fatalf("mainnet genesis confirms %d blocks (%d built), want %d", n, len(full.AccountBlocks), mainnetGenesisBlockCount)
	}

	eng := storage.NewMemEngine()
	vs, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	t.Cleanup(func() {
		_ = vs.Close()
		_ = eng.Close()
	})
	if err := vs.Add(1, res.GenesisHash, res.MomentumPatch); err != nil {
		t.Fatalf("commit genesis: %v", err)
	}

	// A read-only MomentumStore over the frontier, with no hot cache, so every
	// store read reaches the counting reader.
	view := vs.AcquireView()
	t.Cleanup(view.Release)
	ns := chain.AccountStorePrefix(types.Address{})
	r := &countingKVReader{inner: view, accountNS: ns[0]}
	ms := chain.NewMomentumStoreReader(r, nil, nil, nil)

	// The pre-fix path, for comparison and to show the counter sees the reads.
	legacy, _, _, _, err := legacyBuildBlocksResponse(ms, []types.Hash{gen.Hash})
	if err != nil {
		t.Fatalf("legacy BuildBlocksResponse([genesis]): %v", err)
	}
	if n := r.account.Load(); n != mainnetGenesisBlockCount {
		t.Fatalf("pre-fix path made %d account-store reads for genesis, want %d (one per confirmed block)", n, mainnetGenesisBlockCount)
	}

	r.reset()
	got, cnt, unique, misses, err := protocol.BuildBlocksResponse(ms, []types.Hash{gen.Hash})
	if err != nil {
		t.Fatalf("BuildBlocksResponse([genesis]): %v", err)
	}
	if cnt != 1 || unique != 1 || misses != 0 {
		t.Fatalf("BuildBlocksResponse([genesis]) stats = (cnt=%d unique=%d misses=%d), want (1, 1, 0)", cnt, unique, misses)
	}

	// No account-store reads and no iterators while serving genesis.
	if n := r.account.Load(); n != 0 {
		t.Fatalf("serving genesis performed %d account-store reads, want 0", n)
	}
	if n := r.iters.Load(); n != 0 {
		t.Fatalf("serving genesis opened %d iterators, want 0", n)
	}

	// The reply is bit-for-bit the upstream go-zenon reply, the pre-fix reply,
	// and what encoding the fully populated in-memory genesis produces.
	sum := sha256.Sum256(got)
	if len(got) != mainnetGenesisReplyLen || hex.EncodeToString(sum[:]) != mainnetGenesisReplySHA256 {
		t.Fatalf("genesis reply = %d bytes sha256 %x, want %d bytes sha256 %s (upstream go-zenon)\nreply %x",
			len(got), sum, mainnetGenesisReplyLen, mainnetGenesisReplySHA256, got)
	}
	if !bytes.Equal(got, legacy) {
		t.Fatalf("genesis reply differs from pre-fix path:\n got %x\nwant %x", got, legacy)
	}
	independent, err := protocol.EncodeBlocksMsg([]*nom.DetailedMomentum{full})
	if err != nil {
		t.Fatalf("EncodeBlocksMsg(full genesis): %v", err)
	}
	if !bytes.Equal(got, independent) {
		t.Fatalf("genesis reply differs from EncodeBlocksMsg(full genesis):\n got %x\nwant %x", got, independent)
	}
	dec, err := protocol.DecodeBlocksMsg(got)
	if err != nil || len(dec) != 1 {
		t.Fatalf("DecodeBlocksMsg(genesis reply) = (%d items, %v), want 1", len(dec), err)
	}
	if dec[0].Momentum.Hash != gen.Hash || dec[0].Momentum.Height != 1 ||
		len(dec[0].Momentum.Content) != 0 || len(dec[0].AccountBlocks) != 0 {
		t.Fatalf("genesis reply = (hash=%s height=%d content=%d blocks=%d), want stripped genesis %s",
			dec[0].Momentum.Hash, dec[0].Momentum.Height, len(dec[0].Momentum.Content), len(dec[0].AccountBlocks), gen.Hash)
	}
	t.Logf("genesis reply: %d bytes, %d store reads (pre-fix: %d account-store reads)",
		len(got), r.total.Load(), mainnetGenesisBlockCount)
}
