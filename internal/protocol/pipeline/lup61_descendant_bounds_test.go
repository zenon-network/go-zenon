package pipeline_test

import (
	"context"
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/protocol/pipeline"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// readCountingEngine wraps a KVEngine and counts every point Get executed on
// the engine or any snapshot created from it (omitting optional PrefixedKVReader
// / PrefixedKVViewer interfaces so FrontierView.Get routes through Get).
type readCountingEngine struct {
	base storage.KVEngine
	gets atomic.Int64
}

func newReadCountingEngine() *readCountingEngine {
	return &readCountingEngine{base: storage.NewMemEngine()}
}

func (e *readCountingEngine) Get(key []byte) ([]byte, io.Closer, error) {
	e.gets.Add(1)
	return e.base.Get(key)
}

func (e *readCountingEngine) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	return e.base.NewIter(lower, upper)
}

func (e *readCountingEngine) NewSnapshot() storage.KVSnapshot {
	return &readCountingSnapshot{snap: e.base.NewSnapshot(), gets: &e.gets}
}

func (e *readCountingEngine) NewBatch() storage.KVBatch       { return e.base.NewBatch() }
func (e *readCountingEngine) Compact(start, end []byte) error { return e.base.Compact(start, end) }
func (e *readCountingEngine) Flush() error                    { return e.base.Flush() }
func (e *readCountingEngine) Close() error                    { return e.base.Close() }

type readCountingSnapshot struct {
	snap storage.KVSnapshot
	gets *atomic.Int64
}

func (s *readCountingSnapshot) Get(key []byte) ([]byte, io.Closer, error) {
	s.gets.Add(1)
	return s.snap.Get(key)
}

func (s *readCountingSnapshot) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	return s.snap.NewIter(lower, upper)
}

func (s *readCountingSnapshot) Close() error { return s.snap.Close() }

func testUserAddr(id uint32) types.Address {
	var a types.Address
	a[0] = types.UserAddrByte
	binary.BigEndian.PutUint32(a[16:20], id+1)
	return a
}

func testHash(tag byte, id uint32) types.Hash {
	var h types.Hash
	h[0] = tag
	binary.BigEndian.PutUint32(h[28:32], id+1)
	return h
}

func testZTS(id uint32) types.ZenonTokenStandard {
	var z types.ZenonTokenStandard
	z[0] = 0x5a
	binary.BigEndian.PutUint32(z[6:10], id+1)
	return z
}

func testAccountFrontierKey(addr types.Address) []byte {
	k := make([]byte, 1+types.AddressSize+1)
	k[0] = chain.PrefixMomentumAccountStore
	copy(k[1:], addr[:])
	k[1+types.AddressSize] = chain.KeyFrontierIdentifier
	return k
}

func testAccountBalanceKey(addr types.Address, zts types.ZenonTokenStandard) []byte {
	k := make([]byte, 1+types.AddressSize+1+types.ZTSSize)
	k[0] = chain.PrefixMomentumAccountStore
	copy(k[1:], addr[:])
	k[1+types.AddressSize] = chain.PrefixAccountBalance
	copy(k[1+types.AddressSize+1:], zts[:])
	return k
}

func testMailboxSeqNumKey(addr types.Address) []byte {
	k := make([]byte, 1+types.AddressSize+1)
	k[0] = chain.PrefixMomentumAccountMailbox
	copy(k[1:], addr[:])
	k[1+types.AddressSize] = chain.KeyMailboxSequencerNumInserted
	return k
}

func testHeaderByHashKey(h types.Hash) []byte {
	k := make([]byte, 1+types.HashSize)
	k[0] = chain.PrefixMomentumAccountHeaderByHash
	copy(k[1:], h[:])
	return k
}

func makeSignedDetailedMomentum(
	producer testKey,
	height uint64,
	blocks []*nom.AccountBlock,
) *nom.DetailedMomentum {
	ordered := make([]*nom.AccountBlock, len(blocks))
	copy(ordered, blocks)
	slices.SortFunc(ordered, func(a, b *nom.AccountBlock) int {
		return a.Header().Cmp(b.Header())
	})
	m := &nom.Momentum{
		Version:         1,
		ChainIdentifier: common.AlphanetParams().ChainIdentifier(),
		Height:          height,
		PreviousHash:    testHash(0xaa, uint32(height)),
		TimestampUnix:   testGenesisTs + height*10,
		Content:         nom.NewMomentumContent(ordered),
		PublicKey:       append([]byte(nil), producer.pub...),
	}
	m.Hash = m.ComputeHash()
	m.Signature = ed25519.Sign(producer.priv, m.Hash[:])
	return &nom.DetailedMomentum{
		Momentum:      m,
		AccountBlocks: ordered,
	}
}

func makeSignedUserSend(t *testing.T, k testKey, to types.Address, height uint64) *nom.AccountBlock {
	t.Helper()
	blk := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      common.AlphanetParams().ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               height,
		MomentumAcknowledged: types.HashHeight{Hash: testHash(0x11, 1), Height: 1},
		Address:              k.addr,
		ToAddress:            to,
		Amount:               common.FromUint64(1),
		TokenStandard:        types.ZnnTokenStandard,
		FusedPlasma:          21_000,
	}
	if height > 1 {
		blk.PreviousHash = testHash(0x22, uint32(height))
	}
	return signUserBlock(t, k, blk)
}

func makeValidContractSendDesc(contractAddr, toAddr types.Address, zts types.ZenonTokenStandard, height uint64) *nom.AccountBlock {
	desc := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      common.AlphanetParams().ChainIdentifier(),
		BlockType:            nom.BlockTypeContractSend,
		Height:               height,
		MomentumAcknowledged: types.HashHeight{Hash: testHash(0x11, 1), Height: 1},
		Address:              contractAddr,
		ToAddress:            toAddr,
		Amount:               common.FromUint64(10),
		TokenStandard:        zts,
	}
	if height > 1 {
		desc.PreviousHash = testHash(0x33, uint32(height))
	}
	desc.Hash = desc.ComputeHash()
	return desc
}

func makeContractReceiveRoot(contractAddr types.Address, fromHash types.Hash, descendants []*nom.AccountBlock) *nom.AccountBlock {
	root := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      common.AlphanetParams().ChainIdentifier(),
		BlockType:            nom.BlockTypeContractReceive,
		Height:               10,
		PreviousHash:         testHash(0x44, 1),
		MomentumAcknowledged: types.HashHeight{Hash: testHash(0x11, 1), Height: 1},
		Address:              contractAddr,
		FromBlockHash:        fromHash,
		DescendantBlocks:     descendants,
	}
	root.Hash = root.ComputeHash()
	return root
}

// buildNestedChain constructs a chain of depth blocks where each node has the
// next node as its sole descendant (root -> d_0 -> d_1 -> ... -> d_{depth-1}).
func buildNestedChain(depth int, makeNode func(i int) *nom.AccountBlock) []*nom.AccountBlock {
	nodes := make([]*nom.AccountBlock, depth)
	for i := depth - 1; i >= 0; i-- {
		n := makeNode(i)
		if i+1 < depth {
			n.DescendantBlocks = []*nom.AccountBlock{nodes[i+1]}
		}
		n.Hash = n.ComputeHash()
		nodes[i] = n
	}
	return nodes
}

// runBothPreverifyPaths runs Stage-2 preverify on both the serial
// PreverifyDetailedMomentum path (<64 top-level blocks) and the parallel
// preverifyDetailedMomentumParallel path (>=64 top-level blocks, 4 workers).
func runBothPreverifyPaths(
	t *testing.T,
	producer testKey,
	height uint64,
	subjectBlocks []*nom.AccountBlock,
	check func(t *testing.T, mode string, res *pipeline.PreverifiedDetailed, fillers []*nom.AccountBlock),
) {
	t.Helper()
	params := common.AlphanetParams()

	// 1. Serial path: PreverifyDetailedMomentum directly (len < 64).
	t.Run("serial", func(t *testing.T) {
		dm := makeSignedDetailedMomentum(producer, height, subjectBlocks)
		res := pipeline.PreverifyDetailedMomentum(dm, params)
		if res == nil || res.Preverified == nil {
			t.Fatalf("serial PreverifyDetailedMomentum returned nil result")
		}
		if res.StructErr != nil {
			t.Fatalf("serial unexpected StructErr: %v", res.StructErr)
		}
		if !res.Preverified.HashOK || !res.Preverified.SigOK {
			t.Fatalf("serial momentum preverify failed: HashOK=%v SigOK=%v", res.Preverified.HashOK, res.Preverified.SigOK)
		}
		check(t, "serial", res, nil)
	})

	// 2. Parallel single-momentum path: PreverifyBatch with 1 momentum carrying
	//    >= 64 top-level blocks and workers=4 (exercises preverifyDetailedMomentumParallel).
	t.Run("parallel", func(t *testing.T) {
		fillerKey := makeKey(120)
		fillerTo := testUserAddr(9999)
		fillers := make([]*nom.AccountBlock, 64)
		for i := range fillers {
			fillers[i] = makeSignedUserSend(t, fillerKey, fillerTo, uint64(i+1))
		}
		all := make([]*nom.AccountBlock, 0, len(subjectBlocks)+len(fillers))
		all = append(all, subjectBlocks...)
		all = append(all, fillers...)

		dm := makeSignedDetailedMomentum(producer, height, all)
		batchRes, err := pipeline.PreverifyBatch(context.Background(), []*nom.DetailedMomentum{dm}, 4, params)
		if err != nil {
			t.Fatalf("parallel PreverifyBatch: %v", err)
		}
		if len(batchRes) != 1 || batchRes[0] == nil || batchRes[0].Preverified == nil {
			t.Fatalf("parallel PreverifyBatch returned unexpected result: %+v", batchRes)
		}
		if batchRes[0].StructErr != nil {
			t.Fatalf("parallel unexpected StructErr: %v", batchRes[0].StructErr)
		}
		if !batchRes[0].Preverified.HashOK || !batchRes[0].Preverified.SigOK {
			t.Fatalf("parallel momentum preverify failed: HashOK=%v SigOK=%v", batchRes[0].Preverified.HashOK, batchRes[0].Preverified.SigOK)
		}
		check(t, "parallel", batchRes[0], fillers)
	})
}

// TestLUP61_Stage2PreverifyBoundsDescendantTraversal verifies that both
// PreverifyDetailedMomentum and preverifyDetailedMomentumParallel:
//   - never traverse descendants of non-ContractReceive roots;
//   - never traverse descendants of non-embedded ContractReceive roots;
//   - never recurse past depth 1 on deeply nested ContractReceive chains;
//   - only preverify depth-1 leaf embedded ContractSend descendants for the
//     same contract address when contractReceiveRules is active (>= 14,567,887);
//   - cap flat depth-1 descendant fan-out per ContractReceive root;
//   - skip account-block preverify on StructErr / !HashOK / !SigOK.
func TestLUP61_Stage2PreverifyBoundsDescendantTraversal(t *testing.T) {
	producer := makeKey(101)
	attacker := makeKey(102)
	const (
		preRulesHeight  = uint64(100)
		postRulesHeight = vmerr.ContractReceiveRulesHeight
	)

	t.Run("non-ContractReceive-root-deep-descendant-chain", func(t *testing.T) {
		const depth = 2000
		for _, rootCase := range []struct {
			name      string
			blockType uint64
		}{
			{"UserSend", nom.BlockTypeUserSend},
			{"UserReceive", nom.BlockTypeUserReceive},
		} {
			t.Run(rootCase.name, func(t *testing.T) {
				descChain := buildNestedChain(depth, func(i int) *nom.AccountBlock {
					return &nom.AccountBlock{
						Version:         1,
						ChainIdentifier: 1,
						BlockType:       nom.BlockTypeUserSend,
						Height:          uint64(i + 1),
						Address:         testUserAddr(uint32(i)),
						ToAddress:       testUserAddr(uint32(i + 10_000)),
						Difficulty:      1 << 20, // fake PoW that would burn CPU if checked
						PublicKey:       append([]byte(nil), attacker.pub...),
						Signature:       make([]byte, ed25519.SignatureSize),
					}
				})
				userRoot := makeSignedUserSend(t, attacker, testUserAddr(1), 1)
				userRoot.BlockType = rootCase.blockType
				if rootCase.blockType == nom.BlockTypeUserReceive {
					userRoot.ToAddress = types.ZeroAddress
					userRoot.TokenStandard = types.ZeroTokenStandard
					userRoot.Amount = common.ZeroUint256()
					userRoot.FromBlockHash = testHash(0x51, 1)
				}
				userRoot.DescendantBlocks = []*nom.AccountBlock{descChain[0]}
				userRoot.Hash = userRoot.ComputeHash()
				userRoot.Signature = ed25519.Sign(attacker.priv, userRoot.Hash[:])

				for _, tc := range []struct {
					name   string
					height uint64
				}{
					{"pre-contractReceiveRules", preRulesHeight},
					{"post-contractReceiveRules", postRulesHeight},
				} {
					t.Run(tc.name, func(t *testing.T) {
						runBothPreverifyPaths(t, producer, tc.height, []*nom.AccountBlock{userRoot}, func(t *testing.T, mode string, res *pipeline.PreverifiedDetailed, fillers []*nom.AccountBlock) {
							if _, ok := res.Preverified.Blocks[userRoot]; ok {
								t.Fatalf("%s: invalid %s root carrying descendants must not be preverified", mode, rootCase.name)
							}
							for i, d := range descChain {
								if _, ok := res.Preverified.Blocks[d]; ok {
									t.Fatalf("%s: descendant %d under %s root must not be preverified", mode, i, rootCase.name)
								}
							}
							if len(res.Preverified.Blocks) != len(fillers) {
								t.Fatalf("%s: preverified block count = %d, want %d (fillers only)", mode, len(res.Preverified.Blocks), len(fillers))
							}
						})
					})
				}
			})
		}
	})

	t.Run("non-embedded-ContractReceive-root-skipped", func(t *testing.T) {
		validDesc := makeValidContractSendDesc(types.PillarContract, types.TokenContract, types.QsrTokenStandard, 1)
		badRoot := makeContractReceiveRoot(attacker.addr, testHash(0x55, 1), []*nom.AccountBlock{validDesc})
		badRoot.PublicKey = append([]byte(nil), attacker.pub...)
		badRoot.Signature = make([]byte, ed25519.SignatureSize)
		badRoot.Difficulty = 1 << 20

		runBothPreverifyPaths(t, producer, postRulesHeight, []*nom.AccountBlock{badRoot}, func(t *testing.T, mode string, res *pipeline.PreverifiedDetailed, fillers []*nom.AccountBlock) {
			if _, ok := res.Preverified.Blocks[badRoot]; ok {
				t.Fatalf("%s: non-embedded ContractReceive root must not be preverified", mode)
			}
			if _, ok := res.Preverified.Blocks[validDesc]; ok {
				t.Fatalf("%s: descendant under non-embedded ContractReceive root must not be preverified", mode)
			}
			if len(res.Preverified.Blocks) != len(fillers) {
				t.Fatalf("%s: preverified block count = %d, want %d", mode, len(res.Preverified.Blocks), len(fillers))
			}
		})
	})

	t.Run("deep-ContractReceive-chain-never-recurses", func(t *testing.T) {
		const depth = 2000
		nestedCRs := buildNestedChain(depth, func(i int) *nom.AccountBlock {
			return &nom.AccountBlock{
				Version:         1,
				ChainIdentifier: 1,
				BlockType:       nom.BlockTypeContractReceive,
				Height:          uint64(i + 1),
				Address:         types.PillarContract,
				FromBlockHash:   testHash(0x66, uint32(i)),
			}
		})
		root := makeContractReceiveRoot(types.PillarContract, testHash(0x66, 9999), []*nom.AccountBlock{nestedCRs[0]})

		for _, tc := range []struct {
			name   string
			height uint64
		}{
			{"pre-contractReceiveRules", preRulesHeight},
			{"post-contractReceiveRules", postRulesHeight},
		} {
			t.Run(tc.name, func(t *testing.T) {
				runBothPreverifyPaths(t, producer, tc.height, []*nom.AccountBlock{root}, func(t *testing.T, mode string, res *pipeline.PreverifiedDetailed, fillers []*nom.AccountBlock) {
					pv, ok := res.Preverified.Blocks[root]
					if !ok || !pv.HashOK {
						t.Fatalf("%s: embedded ContractReceive root should be preverified with HashOK=true, got ok=%v pv=%+v", mode, ok, pv)
					}
					for i, d := range nestedCRs {
						if _, ok := res.Preverified.Blocks[d]; ok {
							t.Fatalf("%s: nested ContractReceive descendant %d must not be preverified", mode, i)
						}
					}
					if len(res.Preverified.Blocks) != 1+len(fillers) {
						t.Fatalf("%s: preverified block count = %d, want %d", mode, len(res.Preverified.Blocks), 1+len(fillers))
					}
				})
			})
		}
	})

	t.Run("ContractReceive-depth1-filtering-and-depth2-bound", func(t *testing.T) {
		validLeaf := makeValidContractSendDesc(types.PillarContract, types.TokenContract, types.QsrTokenStandard, 1)

		// Non-embedded UserSend descendant (must never trigger Ed25519/PoW/hash).
		userSendDesc := &nom.AccountBlock{
			Version:         1,
			ChainIdentifier: 1,
			BlockType:       nom.BlockTypeUserSend,
			Height:          2,
			Address:         attacker.addr,
			ToAddress:       testUserAddr(2),
			Difficulty:      1 << 20,
			PublicKey:       append([]byte(nil), attacker.pub...),
			Signature:       make([]byte, ed25519.SignatureSize),
		}
		userSendDesc.Hash = userSendDesc.ComputeHash()

		// Non-embedded ContractSend descendant (must never be preverified).
		userContractSendDesc := &nom.AccountBlock{
			Version:         1,
			ChainIdentifier: 1,
			BlockType:       nom.BlockTypeContractSend,
			Height:          3,
			Address:         attacker.addr,
			ToAddress:       testUserAddr(3),
			Difficulty:      1 << 20,
			PublicKey:       append([]byte(nil), attacker.pub...),
			Signature:       make([]byte, ed25519.SignatureSize),
		}
		userContractSendDesc.Hash = userContractSendDesc.ComputeHash()

		// Different embedded contract address ContractSend descendant (must not be preverified).
		otherContractDesc := makeValidContractSendDesc(types.TokenContract, testUserAddr(4), types.ZnnTokenStandard, 4)

		// Depth-1 embedded ContractSend carrying a depth-2..depth-500 chain.
		deepSub := buildNestedChain(500, func(i int) *nom.AccountBlock {
			return &nom.AccountBlock{
				Version:         1,
				ChainIdentifier: 1,
				BlockType:       nom.BlockTypeContractSend,
				Height:          uint64(i + 10),
				Address:         types.PillarContract,
				ToAddress:       testUserAddr(uint32(i + 100)),
				TokenStandard:   types.ZnnTokenStandard,
			}
		})
		nonLeafContractSend := makeValidContractSendDesc(types.PillarContract, testUserAddr(5), types.ZnnTokenStandard, 5)
		nonLeafContractSend.DescendantBlocks = []*nom.AccountBlock{deepSub[0]}
		nonLeafContractSend.Hash = nonLeafContractSend.ComputeHash()

		root := makeContractReceiveRoot(types.PillarContract, testHash(0x77, 1), []*nom.AccountBlock{
			userSendDesc,
			userContractSendDesc,
			otherContractDesc,
			nonLeafContractSend,
			validLeaf,
		})

		// Post-14,567,887: root + validLeaf ONLY.
		t.Run("post-contractReceiveRules", func(t *testing.T) {
			runBothPreverifyPaths(t, producer, postRulesHeight, []*nom.AccountBlock{root}, func(t *testing.T, mode string, res *pipeline.PreverifiedDetailed, fillers []*nom.AccountBlock) {
				if pv, ok := res.Preverified.Blocks[root]; !ok || !pv.HashOK {
					t.Fatalf("%s: root missing or HashOK=false", mode)
				}
				if pv, ok := res.Preverified.Blocks[validLeaf]; !ok || !pv.HashOK {
					t.Fatalf("%s: valid depth-1 embedded ContractSend descendant should be preverified post-14,567,887", mode)
				}
				for name, bad := range map[string]*nom.AccountBlock{
					"userSendDesc":         userSendDesc,
					"userContractSendDesc": userContractSendDesc,
					"otherContractDesc":    otherContractDesc,
					"nonLeafContractSend":  nonLeafContractSend,
					"depth2":               deepSub[0],
					"depth500":             deepSub[len(deepSub)-1],
				} {
					if _, ok := res.Preverified.Blocks[bad]; ok {
						t.Fatalf("%s: %s must not be preverified", mode, name)
					}
				}
				if len(res.Preverified.Blocks) != 2+len(fillers) {
					t.Fatalf("%s: preverified block count = %d, want %d", mode, len(res.Preverified.Blocks), 2+len(fillers))
				}
			})
		})

		// Pre-14,567,887: root ONLY (validLeaf skipped since contractReceiveRules == false).
		t.Run("pre-contractReceiveRules", func(t *testing.T) {
			runBothPreverifyPaths(t, producer, preRulesHeight, []*nom.AccountBlock{root}, func(t *testing.T, mode string, res *pipeline.PreverifiedDetailed, fillers []*nom.AccountBlock) {
				if pv, ok := res.Preverified.Blocks[root]; !ok || !pv.HashOK {
					t.Fatalf("%s: root missing or HashOK=false", mode)
				}
				if _, ok := res.Preverified.Blocks[validLeaf]; ok {
					t.Fatalf("%s: depth-1 ContractSend descendant must not be preverified pre-14,567,887", mode)
				}
				if len(res.Preverified.Blocks) != 1+len(fillers) {
					t.Fatalf("%s: preverified block count = %d, want %d", mode, len(res.Preverified.Blocks), 1+len(fillers))
				}
			})
		})
	})

	t.Run("flat-wide-depth1-ContractSend-fanout-capped", func(t *testing.T) {
		const wide = 500
		descs := make([]*nom.AccountBlock, wide)
		for i := range descs {
			descs[i] = makeValidContractSendDesc(types.PillarContract, types.TokenContract, testZTS(uint32(i)), uint64(i+1))
		}
		root := makeContractReceiveRoot(types.PillarContract, testHash(0x88, 1), descs)

		runBothPreverifyPaths(t, producer, postRulesHeight, []*nom.AccountBlock{root}, func(t *testing.T, mode string, res *pipeline.PreverifiedDetailed, fillers []*nom.AccountBlock) {
			// Cap is 64 depth-1 descendants per root (+ 1 root + fillers).
			const perRootCap = 64
			want := 1 + perRootCap + len(fillers)
			if len(res.Preverified.Blocks) != want {
				t.Fatalf("%s: preverified block count = %d, want exact capped bound %d", mode, len(res.Preverified.Blocks), want)
			}
			if _, ok := res.Preverified.Blocks[descs[0]]; !ok {
				t.Fatalf("%s: first valid depth-1 descendant should be preverified", mode)
			}
			if _, ok := res.Preverified.Blocks[descs[perRootCap-1]]; !ok {
				t.Fatalf("%s: last in-cap depth-1 descendant (index %d) should be preverified", mode, perRootCap-1)
			}
			if _, ok := res.Preverified.Blocks[descs[perRootCap]]; ok {
				t.Fatalf("%s: first excluded depth-1 descendant (index %d) must not be preverified", mode, perRootCap)
			}
			if _, ok := res.Preverified.Blocks[descs[wide-1]]; ok {
				t.Fatalf("%s: descendant beyond per-root cap must not be preverified", mode)
			}
		})
	})

	t.Run("skip-account-blocks-on-StructErr-HashInvalid-SigInvalid", func(t *testing.T) {
		for _, path := range []struct {
			name   string
			blocks int
		}{
			{"serial", 4},
			{"parallel", 64},
		} {
			t.Run(path.name, func(t *testing.T) {
				params := common.AlphanetParams()
				makeBlocks := func() []*nom.AccountBlock {
					blks := make([]*nom.AccountBlock, path.blocks)
					for i := range blks {
						blks[i] = makeSignedUserSend(t, attacker, testUserAddr(uint32(i+1)), uint64(i+1))
					}
					return blks
				}
				runPreverify := func(dm *nom.DetailedMomentum) *pipeline.PreverifiedDetailed {
					if path.blocks < 64 {
						return pipeline.PreverifyDetailedMomentum(dm, params)
					}
					res, err := pipeline.PreverifyBatch(context.Background(), []*nom.DetailedMomentum{dm}, 4, params)
					if err != nil {
						t.Fatalf("PreverifyBatch: %v", err)
					}
					return res[0]
				}

				// 1. StructErr != nil (mismatched Content; hash & sig valid so StructErr is isolated)
				dmStruct := makeSignedDetailedMomentum(producer, postRulesHeight, makeBlocks())
				dmStruct.Momentum.Content = dmStruct.Momentum.Content[:1]
				dmStruct.Momentum.Hash = dmStruct.Momentum.ComputeHash()
				dmStruct.Momentum.Signature = ed25519.Sign(producer.priv, dmStruct.Momentum.Hash[:])
				if res := runPreverify(dmStruct); res.StructErr == nil || !res.Preverified.HashOK || !res.Preverified.SigOK || len(res.Preverified.Blocks) != 0 {
					t.Fatalf("StructErr case: StructErr=%v HashOK=%v SigOK=%v len(Blocks)=%d, want non-nil err, true/true and 0 blocks",
						res.StructErr, res.Preverified.HashOK, res.Preverified.SigOK, len(res.Preverified.Blocks))
				}

				// 2. !pm.HashOK with valid signature over the altered hash (isolates HashOK guard)
				dmBadHash := makeSignedDetailedMomentum(producer, postRulesHeight, makeBlocks())
				dmBadHash.Momentum.Hash[0] ^= 0xff
				dmBadHash.Momentum.Signature = ed25519.Sign(producer.priv, dmBadHash.Momentum.Hash[:])
				if res := runPreverify(dmBadHash); res.Preverified.HashOK || !res.Preverified.SigOK || len(res.Preverified.Blocks) != 0 {
					t.Fatalf("bad Hash case: HashOK=%v SigOK=%v len(Blocks)=%d, want false/true and 0 blocks",
						res.Preverified.HashOK, res.Preverified.SigOK, len(res.Preverified.Blocks))
				}

				// 3. !pm.SigOK (complementary control with HashOK=true)
				dmBadSig := makeSignedDetailedMomentum(producer, postRulesHeight, makeBlocks())
				dmBadSig.Momentum.Signature[0] ^= 0xff
				if res := runPreverify(dmBadSig); !res.Preverified.HashOK || res.Preverified.SigOK || len(res.Preverified.Blocks) != 0 {
					t.Fatalf("bad Sig case: HashOK=%v SigOK=%v len(Blocks)=%d, want true/false and 0 blocks",
						res.Preverified.HashOK, res.Preverified.SigOK, len(res.Preverified.Blocks))
				}
			})
		}
	})
}

// TestLUP61_Stage3PrefetchBoundsDescendantTraversal verifies that PrefetchBatch
// and Pipeline.PrefetchPreverified do not amplify KVEngine reads via nested or
// invalid DescendantBlocks, while still warming depth-1 embedded ContractSend
// balance and embedded receiver mailbox keys.
func TestLUP61_Stage3PrefetchBoundsDescendantTraversal(t *testing.T) {
	producer := makeKey(111)
	attacker := makeKey(112)

	nomEng := newReadCountingEngine()
	cacheEng := storage.NewMemEngine()
	node := newTestNodeWithEngines(t, []testKey{attacker}, nomEng, cacheEng)
	defer node.close()

	pipe, err := pipeline.New(pipeline.Config{
		MomentumPool:     node.mp,
		NomStore:         node.nomStore,
		HotCache:         node.hotCache,
		MomentumVM:       node.mvm,
		SealVerifier:     nopSealVerifier{},
		Params:           node.params,
		Clock:            node.clock,
		PreverifyWorkers: 4,
		PrefetchWorkers:  4,
	})
	if err != nil {
		t.Fatalf("pipeline.New: %v", err)
	}

	view := node.nomStore.AcquireView()
	if view == nil {
		t.Fatal("AcquireView returned nil")
	}
	defer view.Release()

	t.Run("non-ContractReceive-root-deep-descendant-chain", func(t *testing.T) {
		const depth = 2000
		descChain := buildNestedChain(depth, func(i int) *nom.AccountBlock {
			return &nom.AccountBlock{
				Version:         1,
				ChainIdentifier: 1,
				BlockType:       nom.BlockTypeUserSend,
				Height:          uint64(i + 1),
				Address:         testUserAddr(uint32(i + 100)),
				ToAddress:       testUserAddr(uint32(i + 20_000)),
				TokenStandard:   testZTS(uint32(i + 100)),
				FromBlockHash:   testHash(0x91, uint32(i)),
			}
		})
		userRoot := makeSignedUserSend(t, attacker, testUserAddr(1), 1)
		userRoot.DescendantBlocks = []*nom.AccountBlock{descChain[0]}
		userRoot.Hash = userRoot.ComputeHash()
		userRoot.Signature = ed25519.Sign(attacker.priv, userRoot.Hash[:])

		dm := makeSignedDetailedMomentum(producer, 2, []*nom.AccountBlock{userRoot})

		// Baseline: a structurally valid empty momentum on the same view warms
		// only KeyFrontierIdentifier + PlasmaVars.
		emptyDM := makeSignedDetailedMomentum(producer, 2, nil)
		emptyBefore := nomEng.gets.Load()
		emptyRA, err := pipeline.PrefetchBatch(context.Background(), view, []*nom.DetailedMomentum{emptyDM}, 4)
		emptyReads := nomEng.gets.Load() - emptyBefore
		if err != nil {
			t.Fatalf("PrefetchBatch(empty): %v", err)
		}

		before := nomEng.gets.Load()
		ra, err := pipeline.PrefetchBatch(context.Background(), view, []*nom.DetailedMomentum{dm}, 4)
		reads := nomEng.gets.Load() - before
		if err != nil {
			t.Fatalf("PrefetchBatch: %v", err)
		}
		// Must match the empty-momentum baseline: zero reads for the invalid
		// UserSend root itself AND zero reads for any of its 2,000 descendants.
		if reads != emptyReads || ra.Len() != emptyRA.Len() {
			t.Fatalf("Stage-3 prefetch on invalid UserSend descendant chain: reads=%d cached=%d, want empty baseline reads=%d cached=%d",
				reads, ra.Len(), emptyReads, emptyRA.Len())
		}
		if _, _, cached := ra.Get(testAccountFrontierKey(userRoot.Address)); cached {
			t.Fatal("invalid UserSend root frontier key must not be prefetched")
		}
		for _, idx := range []int{0, 1, depth / 2, depth - 1} {
			if _, _, cached := ra.Get(testAccountFrontierKey(descChain[idx].Address)); cached {
				t.Fatalf("descendant %d address must not be prefetched", idx)
			}
			if _, _, cached := ra.Get(testHeaderByHashKey(descChain[idx].FromBlockHash)); cached {
				t.Fatalf("descendant %d FromBlockHash must not be prefetched", idx)
			}
		}
	})

	t.Run("deep-ContractReceive-chain-never-recurses", func(t *testing.T) {
		const depth = 2000
		nestedCRs := buildNestedChain(depth, func(i int) *nom.AccountBlock {
			return &nom.AccountBlock{
				Version:         1,
				ChainIdentifier: 1,
				BlockType:       nom.BlockTypeContractReceive,
				Height:          uint64(i + 1),
				Address:         types.TokenContract,
				FromBlockHash:   testHash(0x92, uint32(i)),
			}
		})
		rootFrom := testHash(0x92, 99999)
		root := makeContractReceiveRoot(types.PillarContract, rootFrom, []*nom.AccountBlock{nestedCRs[0]})
		dm := makeSignedDetailedMomentum(producer, 2, []*nom.AccountBlock{root})

		before := nomEng.gets.Load()
		ra, err := pipeline.PrefetchBatch(context.Background(), view, []*nom.DetailedMomentum{dm}, 4)
		reads := nomEng.gets.Load() - before
		if err != nil {
			t.Fatalf("PrefetchBatch: %v", err)
		}
		// Root ContractReceive warms ~10 keys (2 base + 4 contract + 4 fromHash);
		// depth-2000 nested ContractReceive chain must add ZERO keys/reads.
		if reads > 16 || ra.Len() > 16 {
			t.Fatalf("Stage-3 prefetch amplified reads on nested ContractReceive chain: reads=%d cached=%d, want <= 16", reads, ra.Len())
		}
		if _, _, cached := ra.Get(testAccountFrontierKey(types.PillarContract)); !cached {
			t.Fatal("root ContractReceive frontier key should be prefetched")
		}
		if _, _, cached := ra.Get(testHeaderByHashKey(rootFrom)); !cached {
			t.Fatal("root ContractReceive FromBlockHash header key should be prefetched")
		}
		for _, idx := range []int{0, 1, depth / 2, depth - 1} {
			if _, _, cached := ra.Get(testHeaderByHashKey(nestedCRs[idx].FromBlockHash)); cached {
				t.Fatalf("nested ContractReceive %d FromBlockHash must not be prefetched", idx)
			}
		}
	})

	t.Run("ContractReceive-valid-depth1-warmed-invalid-and-depth2-ignored", func(t *testing.T) {
		userRecipient := testUserAddr(555)
		validToEmbedded := makeValidContractSendDesc(types.PillarContract, types.TokenContract, types.QsrTokenStandard, 1)
		validToUser := makeValidContractSendDesc(types.PillarContract, userRecipient, types.ZnnTokenStandard, 2)

		badUserDesc := &nom.AccountBlock{
			Version:       1,
			BlockType:     nom.BlockTypeUserSend,
			Height:        3,
			Address:       testUserAddr(777),
			ToAddress:     testUserAddr(778),
			TokenStandard: testZTS(777),
			FromBlockHash: testHash(0x93, 777),
		}
		badUserDesc.Hash = badUserDesc.ComputeHash()

		depth2 := &nom.AccountBlock{
			Version:       1,
			BlockType:     nom.BlockTypeContractSend,
			Height:        4,
			Address:       types.PillarContract,
			ToAddress:     types.SwapContract,
			TokenStandard: testZTS(888),
		}
		depth2.Hash = depth2.ComputeHash()

		nonLeafDesc := makeValidContractSendDesc(types.PillarContract, types.StakeContract, testZTS(887), 5)
		nonLeafDesc.DescendantBlocks = []*nom.AccountBlock{depth2}
		nonLeafDesc.Hash = nonLeafDesc.ComputeHash()

		root := makeContractReceiveRoot(types.PillarContract, testHash(0x93, 1), []*nom.AccountBlock{
			badUserDesc,
			nonLeafDesc,
			validToEmbedded,
			validToUser,
		})
		dm := makeSignedDetailedMomentum(producer, 2, []*nom.AccountBlock{root})

		ra, err := pipeline.PrefetchBatch(context.Background(), view, []*nom.DetailedMomentum{dm}, 4)
		if err != nil {
			t.Fatalf("PrefetchBatch: %v", err)
		}

		// Valid depth-1 leaf ContractSend descendants warm contract balance and
		// embedded receiver mailbox sequencer keys.
		if _, _, cached := ra.Get(testAccountBalanceKey(types.PillarContract, types.QsrTokenStandard)); !cached {
			t.Fatal("expected valid depth-1 ContractSend QSR balance key to be prefetched")
		}
		if _, _, cached := ra.Get(testAccountBalanceKey(types.PillarContract, types.ZnnTokenStandard)); !cached {
			t.Fatal("expected valid depth-1 ContractSend ZNN balance key to be prefetched")
		}
		if _, _, cached := ra.Get(testMailboxSeqNumKey(types.TokenContract)); !cached {
			t.Fatal("expected valid depth-1 ContractSend embedded ToAddress mailbox seq key to be prefetched")
		}
		// User ToAddress of a ContractSend is not read by ConfirmSend and must not
		// be prefetched (preventing wide-fanout ToAddress read amplification).
		if _, _, cached := ra.Get(testAccountFrontierKey(userRecipient)); cached {
			t.Fatal("user ToAddress frontier of depth-1 ContractSend must not be prefetched")
		}
		// Invalid descendants and depth-2 descendants must not be prefetched.
		if _, _, cached := ra.Get(testAccountFrontierKey(badUserDesc.Address)); cached {
			t.Fatal("non-embedded depth-1 descendant address must not be prefetched")
		}
		if _, _, cached := ra.Get(testAccountBalanceKey(types.PillarContract, testZTS(887))); cached {
			t.Fatal("non-leaf depth-1 descendant carrying depth-2 children must not be prefetched")
		}
		if _, _, cached := ra.Get(testAccountBalanceKey(types.PillarContract, testZTS(888))); cached {
			t.Fatal("depth-2 descendant balance must not be prefetched")
		}
		if _, _, cached := ra.Get(testMailboxSeqNumKey(types.SwapContract)); cached {
			t.Fatal("depth-2 descendant embedded ToAddress must not be prefetched")
		}
	})

	t.Run("flat-wide-depth1-ContractSend-fanout-capped", func(t *testing.T) {
		const (
			wide       = 500
			perRootCap = 64
		)
		rootFrom := testHash(0x94, 1)

		// Root-only control isolates the exact child-read budget above the
		// baseline + ContractReceive root keys.
		rootOnlyDM := makeSignedDetailedMomentum(producer, 2, []*nom.AccountBlock{
			makeContractReceiveRoot(types.PillarContract, rootFrom, nil),
		})
		baseBefore := nomEng.gets.Load()
		baseRA, err := pipeline.PrefetchBatch(context.Background(), view, []*nom.DetailedMomentum{rootOnlyDM}, 4)
		baseReads := nomEng.gets.Load() - baseBefore
		if err != nil {
			t.Fatalf("PrefetchBatch(root-only): %v", err)
		}

		descs := make([]*nom.AccountBlock, wide)
		for i := range descs {
			descs[i] = makeValidContractSendDesc(types.PillarContract, testUserAddr(uint32(i+5000)), testZTS(uint32(i+5000)), uint64(i+1))
		}
		root := makeContractReceiveRoot(types.PillarContract, rootFrom, descs)
		dm := makeSignedDetailedMomentum(producer, 2, []*nom.AccountBlock{root})

		before := nomEng.gets.Load()
		ra, err := pipeline.PrefetchBatch(context.Background(), view, []*nom.DetailedMomentum{dm}, 4)
		reads := nomEng.gets.Load() - before
		if err != nil {
			t.Fatalf("PrefetchBatch: %v", err)
		}
		// Each of the 64 capped depth-1 ContractSend descendants has a distinct
		// non-zero TokenStandard and a non-embedded user ToAddress, so it must
		// add exactly perRootCap balance keys/reads over the root-only control.
		if deltaReads := reads - baseReads; deltaReads != perRootCap {
			t.Fatalf("Stage-3 child read delta = %d (total=%d, base=%d), want exact per-root cap %d",
				deltaReads, reads, baseReads, perRootCap)
		}
		if deltaKeys := ra.Len() - baseRA.Len(); deltaKeys != perRootCap {
			t.Fatalf("Stage-3 child cached key delta = %d (total=%d, base=%d), want exact per-root cap %d",
				deltaKeys, ra.Len(), baseRA.Len(), perRootCap)
		}
		if _, _, cached := ra.Get(testAccountBalanceKey(types.PillarContract, testZTS(uint32(perRootCap-1+5000)))); !cached {
			t.Fatalf("last in-cap depth-1 descendant (index %d) balance key must be prefetched", perRootCap-1)
		}
		if _, _, cached := ra.Get(testAccountBalanceKey(types.PillarContract, testZTS(uint32(perRootCap+5000)))); cached {
			t.Fatalf("first excluded depth-1 descendant (index %d) balance key must not be prefetched", perRootCap)
		}
		if _, _, cached := ra.Get(testAccountBalanceKey(types.PillarContract, testZTS(uint32(wide-1+5000)))); cached {
			t.Fatal("last depth-1 descendant beyond per-root cap must not be prefetched")
		}
	})

	t.Run("skip-prefetch-on-StructErr-HashInvalid-SigInvalid", func(t *testing.T) {
		validBlk := makeSignedUserSend(t, attacker, testUserAddr(1), 1)

		// 1. StructErr != nil skipped directly by PrefetchBatch.
		dmStruct := makeSignedDetailedMomentum(producer, 2, []*nom.AccountBlock{validBlk})
		dmStruct.Momentum.Content = nil
		before := nomEng.gets.Load()
		ra, err := pipeline.PrefetchBatch(context.Background(), view, []*nom.DetailedMomentum{dmStruct}, 4)
		reads := nomEng.gets.Load() - before
		if err != nil {
			t.Fatalf("PrefetchBatch(StructErr): %v", err)
		}
		if reads != 0 || ra.Len() != 0 {
			t.Fatalf("PrefetchBatch(StructErr): reads=%d cached=%d, want 0/0", reads, ra.Len())
		}

		// 2. !HashOK (with SigOK=true) and !SigOK (with HashOK=true) skipped by
		// Pipeline.PrefetchPreverified with zero reads.
		for _, tc := range []struct {
			name       string
			mutate     func(dm *nom.DetailedMomentum)
			wantHashOK bool
			wantSigOK  bool
		}{
			{
				name: "bad-hash",
				mutate: func(dm *nom.DetailedMomentum) {
					dm.Momentum.Hash[0] ^= 0xff
					dm.Momentum.Signature = ed25519.Sign(producer.priv, dm.Momentum.Hash[:])
				},
				wantHashOK: false,
				wantSigOK:  true,
			},
			{
				name:       "bad-sig",
				mutate:     func(dm *nom.DetailedMomentum) { dm.Momentum.Signature[0] ^= 0xff },
				wantHashOK: true,
				wantSigOK:  false,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dm := makeSignedDetailedMomentum(producer, 2, []*nom.AccountBlock{validBlk})
				tc.mutate(dm)
				pre, err := pipe.Preverify(context.Background(), []*nom.DetailedMomentum{dm})
				if err != nil {
					t.Fatalf("Preverify: %v", err)
				}
				if len(pre) != 1 || pre[0].Preverified == nil ||
					pre[0].Preverified.HashOK != tc.wantHashOK ||
					pre[0].Preverified.SigOK != tc.wantSigOK {
					t.Fatalf("Preverify(%s): HashOK=%v SigOK=%v, want %v/%v",
						tc.name, pre[0].Preverified.HashOK, pre[0].Preverified.SigOK, tc.wantHashOK, tc.wantSigOK)
				}
				before := nomEng.gets.Load()
				ra, err := pipe.PrefetchPreverified(context.Background(), pre)
				reads := nomEng.gets.Load() - before
				if err != nil {
					t.Fatalf("PrefetchPreverified: %v", err)
				}
				if reads != 0 || ra != nil {
					t.Fatalf("PrefetchPreverified(%s): reads=%d ra=%v, want 0 and nil", tc.name, reads, ra)
				}
			})
		}
	})

	t.Run("PrefetchPreverified-stops-at-first-failed-momentum-in-batch", func(t *testing.T) {
		badSigSender := makeKey(113)
		heavySender := makeKey(114)

		validBlk := makeSignedUserSend(t, attacker, testUserAddr(10_001), 1)
		dmValid := makeSignedDetailedMomentum(producer, 2, []*nom.AccountBlock{validBlk})

		badSigBlk := makeSignedUserSend(t, badSigSender, testUserAddr(20_001), 1)
		dmBadSig := makeSignedDetailedMomentum(producer, 3, []*nom.AccountBlock{badSigBlk})
		dmBadSig.Momentum.Signature[0] ^= 0xff

		heavyBlocks := make([]*nom.AccountBlock, 32)
		for i := range heavyBlocks {
			blk := &nom.AccountBlock{
				Version:              1,
				ChainIdentifier:      common.AlphanetParams().ChainIdentifier(),
				BlockType:            nom.BlockTypeUserSend,
				Height:               uint64(i + 1),
				MomentumAcknowledged: types.HashHeight{Hash: testHash(0x11, 1), Height: 1},
				Address:              heavySender.addr,
				ToAddress:            testUserAddr(uint32(30_000 + i)),
				Amount:               common.FromUint64(1),
				TokenStandard:        testZTS(uint32(30_000 + i)),
				FusedPlasma:          21_000,
			}
			if i > 0 {
				blk.PreviousHash = testHash(0x22, uint32(i+1))
			}
			heavyBlocks[i] = signUserBlock(t, heavySender, blk)
		}
		dmHeavy := makeSignedDetailedMomentum(producer, 4, heavyBlocks)

		// Baseline: prefetching only the valid leading momentum.
		validOnlyPre, err := pipe.Preverify(context.Background(), []*nom.DetailedMomentum{dmValid})
		if err != nil {
			t.Fatalf("Preverify(valid-only): %v", err)
		}
		baseBefore := nomEng.gets.Load()
		baseRA, err := pipe.PrefetchPreverified(context.Background(), validOnlyPre)
		baseReads := nomEng.gets.Load() - baseBefore
		if err != nil {
			t.Fatalf("PrefetchPreverified(valid-only): %v", err)
		}

		// Batch [valid, bad-sig, heavy]: filterPrefetchableBatch must break at
		// bad-sig rather than continuing onto the valid heavy momentum after it.
		pre, err := pipe.Preverify(context.Background(), []*nom.DetailedMomentum{dmValid, dmBadSig, dmHeavy})
		if err != nil {
			t.Fatalf("Preverify(batch): %v", err)
		}
		if len(pre) != 3 ||
			!pre[0].Preverified.HashOK || !pre[0].Preverified.SigOK ||
			!pre[1].Preverified.HashOK || pre[1].Preverified.SigOK ||
			!pre[2].Preverified.HashOK || !pre[2].Preverified.SigOK {
			t.Fatalf("unexpected Stage-2 verdicts for [valid, bad-sig, heavy]: [0]=(%v,%v) [1]=(%v,%v) [2]=(%v,%v)",
				pre[0].Preverified.HashOK, pre[0].Preverified.SigOK,
				pre[1].Preverified.HashOK, pre[1].Preverified.SigOK,
				pre[2].Preverified.HashOK, pre[2].Preverified.SigOK)
		}

		before := nomEng.gets.Load()
		ra, err := pipe.PrefetchPreverified(context.Background(), pre)
		reads := nomEng.gets.Load() - before
		if err != nil {
			t.Fatalf("PrefetchPreverified(batch): %v", err)
		}
		if reads != baseReads || ra.Len() != baseRA.Len() {
			t.Fatalf("PrefetchPreverified([valid, bad-sig, heavy]): reads=%d cached=%d, want valid-only prefix reads=%d cached=%d",
				reads, ra.Len(), baseReads, baseRA.Len())
		}
		if _, _, cached := ra.Get(testAccountFrontierKey(validBlk.ToAddress)); !cached {
			t.Fatal("leading valid momentum keys must still be prefetched")
		}
		if _, _, cached := ra.Get(testAccountFrontierKey(badSigBlk.ToAddress)); cached {
			t.Fatal("failed bad-sig momentum keys must not be prefetched")
		}
		if _, _, cached := ra.Get(testAccountFrontierKey(heavySender.addr)); cached {
			t.Fatal("heavy momentum after first failed momentum must not be prefetched")
		}
		if _, _, cached := ra.Get(testAccountFrontierKey(heavyBlocks[0].ToAddress)); cached {
			t.Fatal("heavy momentum recipient after first failed momentum must not be prefetched")
		}
	})
}

// cancelAfterNErrChecksContext returns nil for the first remaining calls to
// Err() and context.Canceled thereafter, deterministically exercising mid-stage
// cancellation in PreverifyBatch's single-momentum early-return and serial paths.
type cancelAfterNErrChecksContext struct {
	context.Context
	remaining atomic.Int32
}

func newCancelAfterContext(allow int32) *cancelAfterNErrChecksContext {
	c := &cancelAfterNErrChecksContext{Context: context.Background()}
	c.remaining.Store(allow)
	return c
}

func (c *cancelAfterNErrChecksContext) Err() error {
	if c.remaining.Add(-1) < 0 {
		return context.Canceled
	}
	return nil
}

// TestLUP61_PreverifyBatchSingleMomentumHonorsMidCallCancellation verifies that
// PreverifyBatch checks ctx.Err() before returning a Stage-2 verdict on every
// single-momentum early-return and reduced-serial path (bad sig, empty targets,
// reduced serial target set, and serial fallback).
func TestLUP61_PreverifyBatchSingleMomentumHonorsMidCallCancellation(t *testing.T) {
	producer := makeKey(125)
	sender := makeKey(126)
	params := common.AlphanetParams()

	makeValid64 := func() []*nom.AccountBlock {
		blks := make([]*nom.AccountBlock, 64)
		for i := range blks {
			blks[i] = makeSignedUserSend(t, sender, testUserAddr(uint32(i+1)), uint64(i+1))
		}
		return blks
	}

	// 1. 64-block momentum whose signature fails, canceled right after the
	//    entry checks (2 ctx.Err checks: PreverifyBatch + preverifyDetailedMomentumParallel).
	t.Run("parallel-bad-sig-early-return", func(t *testing.T) {
		dm := makeSignedDetailedMomentum(producer, vmerr.ContractReceiveRulesHeight, makeValid64())
		dm.Momentum.Signature[0] ^= 0xff
		ctx := newCancelAfterContext(2)
		res, err := pipeline.PreverifyBatch(ctx, []*nom.DetailedMomentum{dm}, 4, params)
		if !errors.Is(err, context.Canceled) || res != nil {
			t.Fatalf("PreverifyBatch(bad-sig canceled mid-call): res=%v err=%v, want nil and context.Canceled", res, err)
		}
	})

	// 2. 64-block momentum where all 64 roots are invalid (targets == 0),
	//    canceled after the entry checks.
	t.Run("parallel-empty-targets-early-return", func(t *testing.T) {
		blks := makeValid64()
		for _, blk := range blks {
			blk.DescendantBlocks = []*nom.AccountBlock{{Height: 1}}
			blk.Hash = blk.ComputeHash()
			blk.Signature = ed25519.Sign(sender.priv, blk.Hash[:])
		}
		dm := makeSignedDetailedMomentum(producer, vmerr.ContractReceiveRulesHeight, blks)
		ctx := newCancelAfterContext(2)
		res, err := pipeline.PreverifyBatch(ctx, []*nom.DetailedMomentum{dm}, 4, params)
		if !errors.Is(err, context.Canceled) || res != nil {
			t.Fatalf("PreverifyBatch(empty targets canceled mid-call): res=%v err=%v, want nil and context.Canceled", res, err)
		}
	})

	// 3. 64-block momentum reduced to 4 valid targets (< 64 serial path),
	//    canceled mid-loop.
	t.Run("parallel-reduced-serial-targets", func(t *testing.T) {
		blks := makeValid64()
		for i := 4; i < len(blks); i++ {
			blks[i].DescendantBlocks = []*nom.AccountBlock{{Height: 1}}
			blks[i].Hash = blks[i].ComputeHash()
			blks[i].Signature = ed25519.Sign(sender.priv, blks[i].Hash[:])
		}
		dm := makeSignedDetailedMomentum(producer, vmerr.ContractReceiveRulesHeight, blks)
		ctx := newCancelAfterContext(3) // passes 2 entry checks + 1st target, cancels on 2nd
		res, err := pipeline.PreverifyBatch(ctx, []*nom.DetailedMomentum{dm}, 4, params)
		if !errors.Is(err, context.Canceled) || res != nil {
			t.Fatalf("PreverifyBatch(reduced serial canceled mid-loop): res=%v err=%v, want nil and context.Canceled", res, err)
		}
	})

	// 4. Small single momentum (< 64 blocks) falling back to PreverifyDetailedMomentum,
	//    canceled before PreverifyBatch hands back the result.
	t.Run("single-momentum-serial-handoff", func(t *testing.T) {
		dm := makeSignedDetailedMomentum(producer, vmerr.ContractReceiveRulesHeight, []*nom.AccountBlock{
			makeSignedUserSend(t, sender, testUserAddr(1), 1),
		})
		ctx := newCancelAfterContext(2) // passes entry checks, cancels before return
		res, err := pipeline.PreverifyBatch(ctx, []*nom.DetailedMomentum{dm}, 4, params)
		if !errors.Is(err, context.Canceled) || res != nil {
			t.Fatalf("PreverifyBatch(small single canceled mid-call): res=%v err=%v, want nil and context.Canceled", res, err)
		}
	})
}

// newContractRulesTestNode creates a testNode whose ProtocolParams enforce
// post-14,567,887 contractReceiveRules starting at height 2 so Stage-4 tests
// can exercise real embedded ContractReceive descendant rules at low height.
func newContractRulesTestNode(t *testing.T, funded []testKey) *testNode {
	t.Helper()

	prod := makeKey(1)
	sporkK := makeKey(2)
	baseParams := common.AlphanetParams().WithGenesis(int64(testGenesisTs), sporkK.addr)
	params, err := baseParams.With(func(c *common.ProtocolParamsConfig) {
		c.ContractReceiveRulesEnforcementHeight = 2
	})
	if err != nil {
		t.Fatalf("params.With(ContractReceiveRulesEnforcementHeight=2): %v", err)
	}

	nomEng := storage.NewMemEngine()
	cacheEng := storage.NewMemEngine()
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

// TestLUP61_Stage4ErrorPrecedenceParityWithInvalidDescendants verifies that
// skipping invalid descendants in Stage 2 and Stage 3 preserves 100% identical
// Stage-4 rejection errors between ImportBatch and ImportSerial, and between
// cached (Stage-2 PreverifiedMomentum) and uncached VerifyAccountBlockTransactionInMomentum,
// under active contractReceiveRules.
func TestLUP61_Stage4ErrorPrecedenceParityWithInvalidDescendants(t *testing.T) {
	alice := makeKey(130)
	bob := makeKey(131)
	funded := []testKey{alice, bob}

	// Build a genuine 2-momentum prefix under active contractReceiveRules:
	//   - Height 2: Alice sends Token.IssueToken (1 ZNN fee) to TokenContract.
	//   - Height 3: Genuine TokenContract ContractReceive emitting 1 mint ContractSend descendant.
	builder := newContractRulesTestNode(t, funded)
	defer builder.close()

	nowUnix := uint64(builder.clock.Now().Unix())
	issueData, err := token.ABI().PackMethod(
		"IssueToken",
		"ZenonTest", "ZTST", "test.zenon.network",
		common.FromUint64(1_000_000), common.FromUint64(10_000_000),
		uint8(8), true, true, true,
	)
	if err != nil {
		t.Fatalf("PackMethod IssueToken: %v", err)
	}
	issueSend := signUserBlock(t, alice, &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      builder.params.ChainIdentifier(),
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: builder.genesis.Identifier(),
		Address:              alice.addr,
		ToAddress:            types.TokenContract,
		Amount:               common.FromUint64(100_000_000),
		TokenStandard:        types.ZnnTokenStandard,
		Data:                 issueData,
		FusedPlasma:          73_500,
	})

	ms1, rel1 := builder.mp.GetFrontierMomentumStore()
	m2Cand := &nom.Momentum{
		Version:         1,
		ChainIdentifier: builder.params.ChainIdentifier(),
		PreviousHash:    builder.genesis.Hash,
		Height:          2,
		TimestampUnix:   builder.genesis.TimestampUnix + 10,
		Content:         nom.NewMomentumContent([]*nom.AccountBlock{issueSend}),
		PublicKey:       append([]byte(nil), builder.producer.pub...),
	}
	m2Tx, err := builder.mvm.ApplyMomentum(ms1, &nom.DetailedMomentum{
		Momentum:      m2Cand,
		AccountBlocks: []*nom.AccountBlock{issueSend},
	}, supervisor.ApplyMomentumOptions{
		NowUnix:          nowUnix,
		BuildChangesHash: true,
		StoreLoader:      builder.mp.GetMomentumStoreAt,
	})
	rel1()
	if err != nil {
		t.Fatalf("build m2 (Token.IssueToken): %v", err)
	}
	m2Mom := m2Tx.Detailed.Momentum
	m2Mom.Hash = m2Mom.ComputeHash()
	m2Mom.Signature = ed25519.Sign(builder.producer.priv, m2Mom.Hash[:])
	if err := builder.mp.AddMomentumTransaction(m2Tx); err != nil {
		t.Fatalf("commit m2 on builder: %v", err)
	}
	dm2 := &nom.DetailedMomentum{
		Momentum:      m2Mom.Copy(),
		AccountBlocks: []*nom.AccountBlock{issueSend.Copy()},
	}

	// Generate the canonical ContractReceive at height 3 acknowledging m2.
	ms2, rel2 := builder.mp.GetFrontierMomentumStore()
	vctx2 := verifier.NewStoreContext(ms2, builder.mp, nil, builder.params).
		WithMomentumStoreLoader(builder.mp.GetMomentumStoreAt)
	genCRTx, rbErr, fErr := builder.sup.GenerateContractReceive(
		vctx2,
		types.TokenContract,
		issueSend.Hash,
		m2Mom.Identifier(),
		builder.mp.GetMomentumStoreAt,
	)
	rel2()
	if rbErr != nil || fErr != nil || genCRTx == nil || len(genCRTx.Block.DescendantBlocks) != 1 {
		t.Fatalf("GenerateContractReceive(Token.IssueToken): rbErr=%v fErr=%v tx=%v", rbErr, fErr, genCRTx)
	}
	validCR := genCRTx.Block

	signM3 := func(blocks []*nom.AccountBlock) *nom.DetailedMomentum {
		ordered := make([]*nom.AccountBlock, len(blocks))
		copy(ordered, blocks)
		slices.SortFunc(ordered, func(a, b *nom.AccountBlock) int {
			return a.Header().Cmp(b.Header())
		})
		m := &nom.Momentum{
			Version:         1,
			ChainIdentifier: builder.params.ChainIdentifier(),
			PreviousHash:    m2Mom.Hash,
			Height:          3,
			TimestampUnix:   m2Mom.TimestampUnix + 10,
			Content:         nom.NewMomentumContent(ordered),
			PublicKey:       append([]byte(nil), builder.producer.pub...),
		}
		m.Hash = m.ComputeHash()
		m.Signature = ed25519.Sign(builder.producer.priv, m.Hash[:])
		return &nom.DetailedMomentum{
			Momentum:      m,
			AccountBlocks: ordered,
		}
	}

	// Build a ContractReceive whose root passes all header, contiguity, MA,
	// fromHash, sequencer, and ChangesHash checks at height 3, but whose depth-1
	// descendant is mutated into a 500-deep ContractReceive chain.
	makeNestedCRChainRoot := func() *nom.AccountBlock {
		cr := validCR.Copy()
		nested := buildNestedChain(500, func(i int) *nom.AccountBlock {
			return &nom.AccountBlock{
				Version:              1,
				ChainIdentifier:      builder.params.ChainIdentifier(),
				BlockType:            nom.BlockTypeContractReceive,
				Height:               uint64(i + 1),
				MomentumAcknowledged: m2Mom.Identifier(),
				Address:              types.TokenContract,
				FromBlockHash:        issueSend.Hash,
			}
		})
		// Depth-1 descendant links cleanly at height 1 on TokenContract (PreviousHash=ZeroHash)
		// with matching MomentumAcknowledged so VerifyMomentum/verifyPerAddressContiguity
		// and VerifyAccountBlock both pass and Stage 4 reaches ContractReceive verification.
		cr.DescendantBlocks = []*nom.AccountBlock{nested[0]}
		cr.PreviousHash = nested[0].Hash
		cr.Height = 2
		cr.Hash = cr.ComputeHash()
		return cr
	}

	// Build a ContractReceive whose depth-1 descendant stays a valid ContractSend
	// for TokenContract, except it carries a depth-2 nested chain (violating
	// account_block.go:670 ErrABDescendantMustBeZero under active rules).
	makeDepth2UnderContractSendRoot := func() *nom.AccountBlock {
		cr := validCR.Copy()
		d0 := cr.DescendantBlocks[0].Copy()
		depth2Chain := buildNestedChain(500, func(i int) *nom.AccountBlock {
			return &nom.AccountBlock{
				Version:              1,
				ChainIdentifier:      builder.params.ChainIdentifier(),
				BlockType:            nom.BlockTypeContractSend,
				Height:               uint64(i + 10),
				MomentumAcknowledged: m2Mom.Identifier(),
				Address:              types.TokenContract,
				ToAddress:            bob.addr,
				TokenStandard:        types.ZnnTokenStandard,
			}
		})
		d0.DescendantBlocks = []*nom.AccountBlock{depth2Chain[0]}
		d0.Hash = d0.ComputeHash()
		cr.DescendantBlocks = []*nom.AccountBlock{d0}
		cr.PreviousHash = d0.Hash
		cr.Hash = cr.ComputeHash()
		return cr
	}

	// 1. Full ImportSerial vs ImportBatch parity on height-3 momentums under
	//    active contractReceiveRules (after committing valid m2).
	importCases := []struct {
		name      string
		buildBlk  func() *nom.AccountBlock
		wantErrIs error
	}{
		{
			name: "UserSend-with-nested-descendants",
			buildBlk: func() *nom.AccountBlock {
				descChain := buildNestedChain(500, func(i int) *nom.AccountBlock {
					return &nom.AccountBlock{
						Version:         1,
						ChainIdentifier: 1,
						BlockType:       nom.BlockTypeUserSend,
						Height:          uint64(i + 1),
						Address:         testUserAddr(uint32(i + 1)),
						ToAddress:       bob.addr,
						Difficulty:      1 << 20,
						PublicKey:       append([]byte(nil), alice.pub...),
						Signature:       make([]byte, ed25519.SignatureSize),
					}
				})
				badUserRoot := signUserBlock(t, alice, &nom.AccountBlock{
					Version:              1,
					ChainIdentifier:      builder.params.ChainIdentifier(),
					BlockType:            nom.BlockTypeUserSend,
					Height:               2,
					PreviousHash:         issueSend.Hash,
					MomentumAcknowledged: m2Mom.Identifier(),
					Address:              alice.addr,
					ToAddress:            bob.addr,
					Amount:               common.FromUint64(1),
					TokenStandard:        types.ZnnTokenStandard,
					FusedPlasma:          21_000,
					DescendantBlocks:     []*nom.AccountBlock{descChain[0]},
				})
				return badUserRoot
			},
			wantErrIs: vmerr.ErrABDescendantMustBeZero,
		},
		{
			name:      "ContractReceive-with-nested-ContractReceive-chain",
			buildBlk:  makeNestedCRChainRoot,
			wantErrIs: vmerr.ErrAutoReceiveHashMismatch,
		},
		{
			name:      "ContractReceive-with-depth2-under-ContractSend",
			buildBlk:  makeDepth2UnderContractSendRoot,
			wantErrIs: vmerr.ErrAutoReceiveHashMismatch,
		},
	}

	for _, tc := range importCases {
		t.Run(tc.name, func(t *testing.T) {
			blk := tc.buildBlk()
			sBatch := []*nom.DetailedMomentum{
				{Momentum: dm2.Momentum.Copy(), AccountBlocks: []*nom.AccountBlock{dm2.AccountBlocks[0].Copy()}},
				signM3([]*nom.AccountBlock{blk.Copy()}),
			}
			pBatch := []*nom.DetailedMomentum{
				{Momentum: dm2.Momentum.Copy(), AccountBlocks: []*nom.AccountBlock{dm2.AccountBlocks[0].Copy()}},
				signM3([]*nom.AccountBlock{blk.Copy()}),
			}

			sNode := newContractRulesTestNode(t, funded)
			defer sNode.close()
			pNode := newContractRulesTestNode(t, funded)
			defer pNode.close()

			sPipe, err := pipeline.New(pipeline.Config{
				MomentumPool: sNode.mp,
				NomStore:     sNode.nomStore,
				MomentumVM:   sNode.mvm,
				SealVerifier: nopSealVerifier{},
				Params:       sNode.params,
				Clock:        sNode.clock,
			})
			if err != nil {
				t.Fatalf("serial pipeline.New: %v", err)
			}
			pPipe, err := pipeline.New(pipeline.Config{
				MomentumPool:     pNode.mp,
				NomStore:         pNode.nomStore,
				HotCache:         pNode.hotCache,
				MomentumVM:       pNode.mvm,
				SealVerifier:     nopSealVerifier{},
				Params:           pNode.params,
				Clock:            pNode.clock,
				PreverifyWorkers: 4,
				PrefetchWorkers:  4,
			})
			if err != nil {
				t.Fatalf("fast pipeline.New: %v", err)
			}

			sRes, sErr := sPipe.ImportSerial(context.Background(), sBatch, pipeline.ImportOptions{NowUnix: nowUnix})
			pRes, pErr := pPipe.ImportBatch(context.Background(), pBatch, pipeline.ImportOptions{NowUnix: nowUnix})

			if !errors.Is(sErr, tc.wantErrIs) {
				t.Fatalf("ImportSerial err = %v, want %v", sErr, tc.wantErrIs)
			}
			if !errors.Is(pErr, tc.wantErrIs) {
				t.Fatalf("ImportBatch err = %v, want %v (serial was %v)", pErr, tc.wantErrIs, sErr)
			}
			if sErr.Error() != pErr.Error() {
				t.Fatalf("Stage-4 error mismatch: serial=%q pipe=%q", sErr.Error(), pErr.Error())
			}
			if sRes.Imported != 1 || pRes.Imported != 1 || sRes.FirstFailedIndex != 1 || pRes.FirstFailedIndex != 1 {
				t.Fatalf("result mismatch: serial=%+v pipe=%+v (want Imported=1, FirstFailedIndex=1)", sRes, pRes)
			}
		})
	}

	// 2. Direct Stage-4 descendantBlocks verification parity (with vs without
	//    Stage-2 PreverifiedMomentum) proving active contractReceiveRules reject
	//    the exact descendant violations (wrapped as ErrABDescendantVerify):
	//      - nested ContractReceive chain -> nested verifyDescendantContiguity (ErrABPreviousMissing)
	//      - leaf ContractReceive descendant -> descendant type check (ErrABTypeMustBeContract)
	//      - depth-2 chain under depth-1 ContractSend -> depth-2 rejection (ErrABDescendantMustBeZero)
	makeLeafCRDescendantRoot := func() *nom.AccountBlock {
		cr := validCR.Copy()
		leafCR := &nom.AccountBlock{
			Version:              1,
			ChainIdentifier:      builder.params.ChainIdentifier(),
			BlockType:            nom.BlockTypeContractReceive,
			Height:               1,
			MomentumAcknowledged: m2Mom.Identifier(),
			Address:              types.TokenContract,
			FromBlockHash:        issueSend.Hash,
		}
		leafCR.Hash = leafCR.ComputeHash()
		cr.DescendantBlocks = []*nom.AccountBlock{leafCR}
		cr.PreviousHash = leafCR.Hash
		cr.Height = 2
		cr.Hash = cr.ComputeHash()
		return cr
	}

	txCases := []struct {
		name      string
		buildBlk  func() *nom.AccountBlock
		wantErrIs error
	}{
		{
			name:      "VerifyAccountBlockTransaction/nested-ContractReceive-chain",
			buildBlk:  makeNestedCRChainRoot,
			wantErrIs: vmerr.ErrABPreviousMissing,
		},
		{
			name:      "VerifyAccountBlockTransaction/leaf-ContractReceive-descendant",
			buildBlk:  makeLeafCRDescendantRoot,
			wantErrIs: vmerr.ErrABTypeMustBeContract,
		},
		{
			name:      "VerifyAccountBlockTransaction/depth2-under-ContractSend",
			buildBlk:  makeDepth2UnderContractSendRoot,
			wantErrIs: vmerr.ErrABDescendantMustBeZero,
		},
	}

	for _, tc := range txCases {
		t.Run(tc.name, func(t *testing.T) {
			blk := tc.buildBlk()
			dm := signM3([]*nom.AccountBlock{blk})
			pre := pipeline.PreverifyDetailedMomentum(dm, builder.params)
			if pre.StructErr != nil || !pre.Preverified.HashOK || !pre.Preverified.SigOK {
				t.Fatalf("unexpected Stage-2 header verdict: StructErr=%v HashOK=%v SigOK=%v",
					pre.StructErr, pre.Preverified.HashOK, pre.Preverified.SigOK)
			}
			// Root is preverified; invalid descendants must have been skipped in Stage 2.
			if len(pre.Preverified.Blocks) != 1 || pre.Preverified.Blocks[blk] == nil {
				t.Fatalf("expected only root in Preverified.Blocks, got len=%d", len(pre.Preverified.Blocks))
			}

			ms, rel := builder.mp.GetFrontierMomentumStore()
			defer rel()
			baseCtx := verifier.NewStoreContext(ms, builder.mp, nil, builder.params).
				WithMomentumStoreLoader(builder.mp.GetMomentumStoreAt)
			cachedCtx := baseCtx.WithPreverifiedMomentum(pre.Preverified)

			tx := &chain.AccountBlockTransaction{Block: blk}
			uncachedErr := verifier.VerifyAccountBlockTransactionInMomentum(baseCtx, tx, 3)
			cachedErr := verifier.VerifyAccountBlockTransactionInMomentum(cachedCtx, tx, 3)

			if !errors.Is(uncachedErr, vmerr.ErrABDescendantVerify) || !errors.Is(uncachedErr, tc.wantErrIs) {
				t.Fatalf("uncached VerifyAccountBlockTransactionInMomentum = %v, want ErrABDescendantVerify wrapping %v", uncachedErr, tc.wantErrIs)
			}
			if !errors.Is(cachedErr, vmerr.ErrABDescendantVerify) || !errors.Is(cachedErr, tc.wantErrIs) {
				t.Fatalf("cached VerifyAccountBlockTransactionInMomentum = %v, want ErrABDescendantVerify wrapping %v", cachedErr, tc.wantErrIs)
			}
			if uncachedErr.Error() != cachedErr.Error() {
				t.Fatalf("cached vs uncached error mismatch: uncached=%q cached=%q", uncachedErr.Error(), cachedErr.Error())
			}
		})
	}
}
