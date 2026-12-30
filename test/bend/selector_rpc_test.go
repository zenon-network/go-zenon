//go:build bendrules

package bend_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/rpc"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// =============================================================================
// Phase 7 Differential Verification (`selector_rpc`, spec/09 §3.8, spec/08 §2.3 & §3.1)
//
// Drives ALL 18 commands of test/bend/selector_rpc/trace.bend directly against
// real production Go implementations:
//   - internal/pillar: ContentSelector (`SelectCandidates`, `CompareUserPriority`,
//     `Budgets`, `MomentumWireBaseBytes`, `AccountBlockWireOverhead`)
//   - internal/chain:  AccountPool (`AddAccountBlockTransaction` smaller-hash fork polarity)
//   - internal/rpc:    Dispatcher (`HandlePayload` batch count cap `-32600` & response
//     byte cap sticky `-32003` tail truncation), ConcurrencyGate + HTTPServer
//     (`256` cap -> HTTP 503 + JSON-RPC `-32005`), SubscriptionManager (`64`/conn,
//     `4,096`/global caps).
//
// Zero production logic is reimplemented here; all 3 Phase 7 Go -overlay faults
// (`selector-tiebreak-prefers-smaller-hash`, `rpc-batch-skips-32003-cap`,
// `rpc-concurrency-gate-allows-above-256`) trigger unmistakable `bend-diff:` lines
// in deterministic written scenarios (`BEND_RANDOM=0`).
// =============================================================================

const (
	selRPCTraceRelPath = "test/bend/selector_rpc/trace.bend"
	selRPCMaxBatchCmds = 300
)

// -----------------------------------------------------------------------------
// Batched Bend Runner for test/bend/selector_rpc/trace.bend
// -----------------------------------------------------------------------------

func (r *bendRunner) runSelectorRPCTraceBatch(lines []string) ([]string, error) {
	if len(lines) == 0 {
		return nil, nil
	}

	tmpDir, err := os.MkdirTemp("", "go-zenon-bend-selector-rpc-*")
	if err != nil {
		return nil, fmt.Errorf("create temp dir for selector_rpc trace: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	if err := os.Chmod(tmpDir, 0o755); err != nil {
		return nil, fmt.Errorf("chmod temp dir for selector_rpc trace: %w", err)
	}

	tracePath := filepath.Join(tmpDir, "commands.txt")
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(tracePath, []byte(content), 0o644); err != nil {
		return nil, fmt.Errorf("write selector_rpc trace file: %w", err)
	}

	var cmd *exec.Cmd
	if r.mode == "native" {
		cmd = exec.Command(r.bendBin, selRPCTraceRelPath, "file", tracePath)
		cmd.Dir = r.repoRoot
		cmd.Env = append(os.Environ(), "BEND_NO_TELEMETRY=1")
	} else {
		cmd = exec.Command(
			"docker", "run", "--rm", "--network", "none",
			"-v", r.repoRoot+":/work:ro",
			"-v", tmpDir+":/trace:ro",
			r.image,
			selRPCTraceRelPath, "file", "/trace/commands.txt",
		)
	}

	raw, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("bend selector_rpc trace failed (%s): %v\n%s", r.mode, err, string(raw))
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
		return nil, fmt.Errorf("bend selector_rpc trace produced %d lines for %d commands:\n%s",
			len(out), len(lines), string(raw))
	}
	return out, nil
}

// -----------------------------------------------------------------------------
// Deterministic Address / Hash / AccountBlock Builders
// -----------------------------------------------------------------------------

func selRPCMakeAddress(id uint64) types.Address {
	var a types.Address
	binary.BigEndian.PutUint64(a[types.AddressSize-8:], id)
	return a
}

func selRPCAddrID(a types.Address) uint64 {
	return binary.BigEndian.Uint64(a[types.AddressSize-8:])
}

// selRPCMakeOrderedHash encodes hashID in the low 8 bytes of a 32-byte Hash in
// big-endian order so bytes.Compare(h(a)[:], h(b)[:]) == cmp(a, b) identically.
func selRPCMakeOrderedHash(hashID uint64) types.Hash {
	var h types.Hash
	binary.BigEndian.PutUint64(h[types.HashSize-8:], hashID)
	return h
}

func selRPCMakeContractHash(addrID, height, batchID uint64) types.Hash {
	var h types.Hash
	h[0] = 0xC0
	binary.BigEndian.PutUint64(h[8:16], batchID)
	binary.BigEndian.PutUint64(h[16:24], addrID)
	binary.BigEndian.PutUint64(h[24:32], height)
	return h
}

func selRPCBuildRawBlock(
	addr types.Address,
	height uint64,
	blockType uint64,
	hash types.Hash,
	prevHash types.Hash,
	price uint64,
	basePlasma uint64,
	dataLen int,
) *nom.AccountBlock {
	var data []byte
	if dataLen > 0 {
		data = bytes.Repeat([]byte{0xaa}, dataLen)
	}
	totalPlasma := price
	if basePlasma > 0 {
		totalPlasma = price * basePlasma
	}
	return &nom.AccountBlock{
		Version:         1,
		ChainIdentifier: 1,
		BlockType:       blockType,
		Hash:            hash,
		PreviousHash:    prevHash,
		Height:          height,
		Address:         addr,
		Data:            data,
		BasePlasma:      basePlasma,
		TotalPlasma:     totalPlasma,
	}
}

// selRPCMeasureBlock returns the exact real (wireDelta, protoDelta) computed by
// pillar.SelectCandidates (len(RLP)+AccountBlockWireOverhead, len(Proto)) for a
// block with the specified fields and dataLen payload bytes.
func selRPCMeasureBlock(addrID, height, blockType, price, hashID, basePlasma uint64, dataLen int) (wire uint64, proto uint64) {
	blk := selRPCBuildRawBlock(
		selRPCMakeAddress(addrID),
		height,
		blockType,
		selRPCMakeOrderedHash(hashID),
		types.ZeroHash,
		price,
		basePlasma,
		dataLen,
	)
	rlpBytes, err := blk.EncodeRLP()
	if err != nil {
		panic(fmt.Sprintf("selRPCMeasureBlock EncodeRLP: %v", err))
	}
	protoBytes, err := blk.SerializeProto()
	if err != nil {
		panic(fmt.Sprintf("selRPCMeasureBlock SerializeProto: %v", err))
	}
	return uint64(len(rlpBytes)) + pillar.AccountBlockWireOverhead, uint64(len(protoBytes))
}

// selRPCFindDataLenForSizes binary-searches for the exact Data payload length
// whose real AccountBlock produces wireDelta == targetWire and protoDelta == targetProto.
func selRPCFindDataLenForSizes(
	addr types.Address,
	height, blockType uint64,
	hash, prevHash types.Hash,
	price, basePlasma uint64,
	targetWire, targetProto uint64,
) (*nom.AccountBlock, error) {
	lo := 0
	hi := int(targetWire)
	for lo <= hi {
		mid := lo + (hi-lo)/2
		blk := selRPCBuildRawBlock(addr, height, blockType, hash, prevHash, price, basePlasma, mid)
		rlpBytes, err := blk.EncodeRLP()
		if err != nil {
			return nil, fmt.Errorf("EncodeRLP(dataLen=%d): %w", mid, err)
		}
		wire := uint64(len(rlpBytes)) + pillar.AccountBlockWireOverhead
		if wire == targetWire {
			protoBytes, err := blk.SerializeProto()
			if err != nil {
				return nil, fmt.Errorf("SerializeProto(dataLen=%d): %w", mid, err)
			}
			if uint64(len(protoBytes)) != targetProto {
				return nil, fmt.Errorf("proto mismatch for wire=%d (dataLen=%d): got proto=%d, want %d",
					targetWire, mid, len(protoBytes), targetProto)
			}
			return blk, nil
		}
		if wire < targetWire {
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return nil, fmt.Errorf("no AccountBlock dataLen produces wire=%d proto=%d (blockType=%d height=%d price=%d plasma=%d)",
		targetWire, targetProto, blockType, height, price, basePlasma)
}

// -----------------------------------------------------------------------------
// Parsing & Formatting Helpers Matching test/bend/selector_rpc/trace.bend
// -----------------------------------------------------------------------------

func selRPCParseU64(s string) (uint64, error) {
	return strconv.ParseUint(s, 10, 64)
}

func selRPCParseBool(s string) bool {
	return s == "1" || s == "true" || s == "True"
}

func selRPCParseNatCSV(s string) ([]uint64, error) {
	if s == "" || s == "-" {
		return nil, nil
	}
	parts := strings.Split(s, ",")
	out := make([]uint64, 0, len(parts))
	for _, p := range parts {
		v, err := selRPCParseU64(p)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func selRPCFormatNatCSV(xs []uint64) string {
	if len(xs) == 0 {
		return "-"
	}
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = strconv.FormatUint(x, 10)
	}
	return strings.Join(parts, ",")
}

type selRPCDescSpec struct {
	addr   uint64
	height uint64
	wire   uint64
	proto  uint64
}

type selRPCContractSpec struct {
	batchID      uint64
	parentAddr   uint64
	parentHeight uint64
	parentWire   uint64
	parentProto  uint64
	descs        []selRPCDescSpec
	valid        bool
}

type selRPCUserSpec struct {
	addr   uint64
	height uint64
	price  uint64
	hashID uint64
	wire   uint64
	proto  uint64
	plasma uint64
	valid  bool
}

type selRPCSubRef struct {
	connID uint64
	subID  string
}

func selRPCParseDescs(s string) ([]selRPCDescSpec, error) {
	if s == "" || s == "-" {
		return nil, nil
	}
	items := strings.Split(s, ";")
	out := make([]selRPCDescSpec, 0, len(items))
	for _, item := range items {
		fs := strings.Split(item, ",")
		if len(fs) != 4 {
			return nil, fmt.Errorf("invalid desc spec %q", item)
		}
		a, err := selRPCParseU64(fs[0])
		if err != nil {
			return nil, err
		}
		h, err := selRPCParseU64(fs[1])
		if err != nil {
			return nil, err
		}
		w, err := selRPCParseU64(fs[2])
		if err != nil {
			return nil, err
		}
		p, err := selRPCParseU64(fs[3])
		if err != nil {
			return nil, err
		}
		out = append(out, selRPCDescSpec{addr: a, height: h, wire: w, proto: p})
	}
	return out, nil
}

// -----------------------------------------------------------------------------
// Stateful Go Node Harness Driving All 18 Commands Against Real Production Code
// -----------------------------------------------------------------------------

var errSelRPCInvalidCandidate = errors.New("selector_rpc: invalid candidate block")

type selRPCNodeState struct {
	budgets  pillar.Budgets
	baseWire uint64

	contracts []selRPCContractSpec
	users     []selRPCUserSpec

	httpSrv *rpc.HTTPServer

	wsSubMgr      *rpc.SubscriptionManager
	wsConnCap     int
	wsGlobalCap   int
	wsConnSubIDs  []string
	wsOtherSubIDs []selRPCSubRef
}

func newSelRPCNodeState() *selRPCNodeState {
	st := &selRPCNodeState{}
	st.resetAll()
	return st
}

func newSelRPCHTTPServer(maxConcurrent int) *rpc.HTTPServer {
	d := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
	d.RegisterMethod("test.ping", func(_ context.Context, _ json.RawMessage) (any, error) {
		return "pong", nil
	})
	return rpc.NewHTTPServer(rpc.Config{
		MaxConcurrentHTTPRequest: maxConcurrent,
		HTTPVirtualHosts:         []string{"*"},
	}, d)
}

func (st *selRPCNodeState) resetAll() {
	st.budgets = pillar.Budgets{
		MaxWireBytes:      1000,
		MaxProtoBytes:     1000,
		MaxUserPlasma:     1000,
		MaxContractBlocks: 100,
		MaxAccountBlocks:  100,
	}
	st.baseWire = 0
	st.contracts = nil
	st.users = nil

	st.httpSrv = newSelRPCHTTPServer(rpc.DefaultMaxConcurrentHTTPRequests)

	st.wsConnCap = rpc.DefaultMaxSubsPerConn
	st.wsGlobalCap = rpc.DefaultMaxSubsGlobal
	st.wsSubMgr = rpc.NewSubscriptionManager(st.wsConnCap, st.wsGlobalCap)
	st.wsConnSubIDs = nil
	st.wsOtherSubIDs = nil
}

func (st *selRPCNodeState) evalCommand(line string) (string, error) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return "", nil
	}
	toks := strings.Split(trimmed, " ")
	cmd := toks[0]
	args := toks[1:]

	switch cmd {
	case "reset_all":
		st.resetAll()
		return "reset_all ok", nil
	case "budget_set":
		return st.evalBudgetSet(args)
	case "contract_clear":
		st.contracts = nil
		return "contract_clear count=0", nil
	case "contract_add":
		return st.evalContractAdd(args)
	case "user_clear":
		st.users = nil
		return "user_clear count=0", nil
	case "user_add":
		return st.evalUserAdd(args)
	case "select_run":
		return st.evalSelectRun(args)
	case "compare_priority":
		return st.evalComparePriority(args)
	case "rpc_batch_pack":
		return st.evalRPCBatchPack(args)
	case "rpc_batch_count":
		return st.evalRPCBatchCount(args)
	case "http_gate_set":
		return st.evalHTTPGateSet(args)
	case "http_gate_admit":
		return st.evalHTTPGateAdmit()
	case "http_gate_release":
		return st.evalHTTPGateRelease()
	case "http_gate_default":
		return st.evalHTTPGateDefault(args)
	case "ws_sub_set":
		return st.evalWSSubSet(args)
	case "ws_sub_admit":
		return st.evalWSSubAdmit()
	case "ws_sub_release":
		return st.evalWSSubRelease()
	case "story":
		return st.evalStory()
	default:
		return "err unknown " + cmd, nil
	}
}

func (st *selRPCNodeState) evalBudgetSet(args []string) (string, error) {
	if len(args) != 6 {
		return "err budget_set", nil
	}
	mw, err := selRPCParseU64(args[0])
	if err != nil {
		return "", err
	}
	mp, err := selRPCParseU64(args[1])
	if err != nil {
		return "", err
	}
	mpl, err := selRPCParseU64(args[2])
	if err != nil {
		return "", err
	}
	mcb, err := selRPCParseU64(args[3])
	if err != nil {
		return "", err
	}
	mab, err := selRPCParseU64(args[4])
	if err != nil {
		return "", err
	}
	bw, err := selRPCParseU64(args[5])
	if err != nil {
		return "", err
	}

	st.budgets = pillar.Budgets{
		MaxWireBytes:      mw,
		MaxProtoBytes:     mp,
		MaxUserPlasma:     mpl,
		MaxContractBlocks: mcb,
		MaxAccountBlocks:  mab,
	}
	st.baseWire = bw
	return fmt.Sprintf("budget_set wire=%d proto=%d plasma=%d cblks=%d ablks=%d base_wire=%d",
		mw, mp, mpl, mcb, mab, bw), nil
}

func (st *selRPCNodeState) evalContractAdd(args []string) (string, error) {
	if len(args) != 7 {
		return "err contract_add", nil
	}
	bid, err := selRPCParseU64(args[0])
	if err != nil {
		return "", err
	}
	pa, err := selRPCParseU64(args[1])
	if err != nil {
		return "", err
	}
	ph, err := selRPCParseU64(args[2])
	if err != nil {
		return "", err
	}
	pw, err := selRPCParseU64(args[3])
	if err != nil {
		return "", err
	}
	pp, err := selRPCParseU64(args[4])
	if err != nil {
		return "", err
	}
	val := selRPCParseBool(args[5])
	ds, err := selRPCParseDescs(args[6])
	if err != nil {
		return "", err
	}
	st.contracts = append(st.contracts, selRPCContractSpec{
		batchID:      bid,
		parentAddr:   pa,
		parentHeight: ph,
		parentWire:   pw,
		parentProto:  pp,
		descs:        ds,
		valid:        val,
	})
	return fmt.Sprintf("contract_add count=%d", len(st.contracts)), nil
}

func (st *selRPCNodeState) evalUserAdd(args []string) (string, error) {
	if len(args) != 8 {
		return "err user_add", nil
	}
	a, err := selRPCParseU64(args[0])
	if err != nil {
		return "", err
	}
	h, err := selRPCParseU64(args[1])
	if err != nil {
		return "", err
	}
	pr, err := selRPCParseU64(args[2])
	if err != nil {
		return "", err
	}
	hs, err := selRPCParseU64(args[3])
	if err != nil {
		return "", err
	}
	w, err := selRPCParseU64(args[4])
	if err != nil {
		return "", err
	}
	pt, err := selRPCParseU64(args[5])
	if err != nil {
		return "", err
	}
	pl, err := selRPCParseU64(args[6])
	if err != nil {
		return "", err
	}
	val := selRPCParseBool(args[7])
	st.users = append(st.users, selRPCUserSpec{
		addr:   a,
		height: h,
		price:  pr,
		hashID: hs,
		wire:   w,
		proto:  pt,
		plasma: pl,
		valid:  val,
	})
	return fmt.Sprintf("user_add count=%d", len(st.users)), nil
}

// evalSelectRun drives real pillar.SelectCandidates with real *nom.AccountBlock
// queues (flat [ContractSend..., ContractReceive] batches in ContractQueues and
// contiguous user queues in UserQueues) and formats the exact trace.bend line.
func (st *selRPCNodeState) evalSelectRun(args []string) (string, error) {
	if len(args) != 1 {
		return "err select_run", nil
	}
	doSort := selRPCParseBool(args[0])

	if st.baseWire != pillar.MomentumWireBaseBytes {
		return "", fmt.Errorf("select_run requires base_wire == MomentumWireBaseBytes (%d), got %d",
			pillar.MomentumWireBaseBytes, st.baseWire)
	}

	type blkMeta struct {
		isContract bool
		addrID     uint64
		height     uint64
		batchID    uint64
		valid      bool
	}
	metaByBlock := make(map[*nom.AccountBlock]blkMeta)

	// 1. Build real Phase 1 ContractQueues (grouping batches per contract address).
	contractQueueMap := make(map[uint64]*pillar.CandidateQueue)
	contractPrev := make(map[uint64]types.HashHeight)
	var contractAddrOrder []uint64

	for _, cb := range st.contracts {
		addr := selRPCMakeAddress(cb.parentAddr)
		cq, exists := contractQueueMap[cb.parentAddr]
		if !exists {
			startH := cb.parentHeight
			if len(cb.descs) > 0 {
				startH = cb.descs[0].height
			}
			frontier := types.ZeroHashHeight
			if startH > 1 {
				frontier = types.HashHeight{
					Hash:   selRPCMakeContractHash(cb.parentAddr, startH-1, 0),
					Height: startH - 1,
				}
			}
			cq = &pillar.CandidateQueue{
				Address:  addr,
				Frontier: frontier,
			}
			contractQueueMap[cb.parentAddr] = cq
			contractPrev[cb.parentAddr] = frontier
			contractAddrOrder = append(contractAddrOrder, cb.parentAddr)
		}

		curPrev := contractPrev[cb.parentAddr]
		for _, d := range cb.descs {
			if d.addr != cb.parentAddr {
				return "", fmt.Errorf("contract batch %d descendant addr %d != parent addr %d",
					cb.batchID, d.addr, cb.parentAddr)
			}
			h := selRPCMakeContractHash(d.addr, d.height, cb.batchID)
			blk, err := selRPCFindDataLenForSizes(
				addr, d.height, nom.BlockTypeContractSend, h, curPrev.Hash,
				0, 0, d.wire, d.proto,
			)
			if err != nil {
				return "", fmt.Errorf("build contract desc (batch=%d addr=%d h=%d): %w",
					cb.batchID, d.addr, d.height, err)
			}
			cq.Blocks = append(cq.Blocks, blk)
			metaByBlock[blk] = blkMeta{
				isContract: true,
				addrID:     d.addr,
				height:     d.height,
				batchID:    cb.batchID,
				valid:      cb.valid,
			}
			curPrev = blk.Identifier()
		}

		ph := selRPCMakeContractHash(cb.parentAddr, cb.parentHeight, cb.batchID)
		pblk, err := selRPCFindDataLenForSizes(
			addr, cb.parentHeight, nom.BlockTypeContractReceive, ph, curPrev.Hash,
			0, 0, cb.parentWire, cb.parentProto,
		)
		if err != nil {
			return "", fmt.Errorf("build contract parent (batch=%d addr=%d h=%d): %w",
				cb.batchID, cb.parentAddr, cb.parentHeight, err)
		}
		cq.Blocks = append(cq.Blocks, pblk)
		metaByBlock[pblk] = blkMeta{
			isContract: true,
			addrID:     cb.parentAddr,
			height:     cb.parentHeight,
			batchID:    cb.batchID,
			valid:      cb.valid,
		}
		contractPrev[cb.parentAddr] = pblk.Identifier()
	}

	contractQueues := make([]pillar.CandidateQueue, 0, len(contractAddrOrder))
	for _, aid := range contractAddrOrder {
		contractQueues = append(contractQueues, *contractQueueMap[aid])
	}

	// 2. Build real Phase 2 UserQueues (grouping blocks per user address in height order).
	userQueueMap := make(map[uint64]*pillar.CandidateQueue)
	userPrev := make(map[uint64]types.HashHeight)
	var userAddrOrder []uint64

	for _, uc := range st.users {
		addr := selRPCMakeAddress(uc.addr)
		uq, exists := userQueueMap[uc.addr]
		if !exists {
			frontier := types.ZeroHashHeight
			if uc.height > 1 {
				frontier = types.HashHeight{
					Hash:   selRPCMakeOrderedHash(0xFF000000 | uc.addr),
					Height: uc.height - 1,
				}
			}
			uq = &pillar.CandidateQueue{
				Address:  addr,
				Frontier: frontier,
			}
			userQueueMap[uc.addr] = uq
			userPrev[uc.addr] = frontier
			userAddrOrder = append(userAddrOrder, uc.addr)
		}
		curPrev := userPrev[uc.addr]
		h := selRPCMakeOrderedHash(uc.hashID)
		blk, err := selRPCFindDataLenForSizes(
			addr, uc.height, nom.BlockTypeUserSend, h, curPrev.Hash,
			uc.price, uc.plasma, uc.wire, uc.proto,
		)
		if err != nil {
			return "", fmt.Errorf("build user block (addr=%d h=%d): %w", uc.addr, uc.height, err)
		}
		uq.Blocks = append(uq.Blocks, blk)
		metaByBlock[blk] = blkMeta{
			isContract: false,
			addrID:     uc.addr,
			height:     uc.height,
			batchID:    0,
			valid:      uc.valid,
		}
		userPrev[uc.addr] = blk.Identifier()
	}

	userQueues := make([]pillar.CandidateQueue, 0, len(userAddrOrder))
	for _, aid := range userAddrOrder {
		userQueues = append(userQueues, *userQueueMap[aid])
	}
	if doSort && len(userQueues) > 1 {
		// Align UserQueues slice order with real pillar.CompareUserPriority so even
		// early MaxAccountBlocks exhaustion before Phase 2 preserves exact priority order.
		slices.SortStableFunc(userQueues, func(a, b pillar.CandidateQueue) int {
			c := pillar.CompareUserPriority(
				a.Blocks[0], a.Blocks[0].BasePlasma, 0,
				b.Blocks[0], b.Blocks[0].BasePlasma, 0,
				false, 0, 0,
			)
			if c > 0 {
				return -1
			}
			if c < 0 {
				return 1
			}
			return 0
		})
	}

	// Track exact Phase 2 heap pop visit order via real CheckRecency hook.
	type p2Visit struct {
		addr   types.Address
		height uint64
	}
	var phase2VisitOrder []p2Visit

	req := pillar.SelectionRequest{
		Budgets:        st.budgets,
		IsDP:           false,
		ContractQueues: contractQueues,
		UserQueues:     userQueues,
		CheckRecency: func(blk *nom.AccountBlock) error {
			phase2VisitOrder = append(phase2VisitOrder, p2Visit{addr: blk.Address, height: blk.Height})
			return nil
		},
		ResolveBasePlasma: func(blk *nom.AccountBlock) (uint64, error) {
			return blk.BasePlasma, nil
		},
		ValidateBlock: func(blk *nom.AccountBlock) error {
			meta, ok := metaByBlock[blk]
			if !ok || !meta.valid {
				return errSelRPCInvalidCandidate
			}
			return nil
		},
	}

	// 3. Execute REAL production pillar.SelectCandidates!
	res := pillar.SelectCandidates(context.Background(), req)

	// 4. Inspect real SelectionResult: phase ordering, budget fit, entries, skipped set.
	seenUser := false
	orderOK := true
	entryParts := make([]string, 0, len(res.Selected))
	for _, blk := range res.Selected {
		meta := metaByBlock[blk]
		if meta.isContract {
			if seenUser {
				orderOK = false
			}
			entryParts = append(entryParts, fmt.Sprintf("C:%d:%d:%d", meta.addrID, meta.height, meta.batchID))
		} else {
			seenUser = true
			entryParts = append(entryParts, fmt.Sprintf("U:%d:%d:0", meta.addrID, meta.height))
		}
	}
	entriesCSV := "-"
	if len(entryParts) > 0 {
		entriesCSV = strings.Join(entryParts, ",")
	}

	fits := res.UsedWireBytes <= st.budgets.MaxWireBytes &&
		res.UsedProtoBytes <= st.budgets.MaxProtoBytes &&
		res.UsedUserPlasma <= st.budgets.MaxUserPlasma &&
		res.UsedContractBlocks <= st.budgets.MaxContractBlocks &&
		res.UsedAccountBlocks <= st.budgets.MaxAccountBlocks

	// Reconstruct chronological skip order matching model.bend's `addr <> sk` cons order:
	// Phase 1 contracts (ascending Address order), then Phase 2 visited skipped users
	// (ordered by their final pop in phase2VisitOrder), then any remaining skipped users
	// drained on MaxAccountBlocks exhaustion (in real CompareUserPriority order).
	chronSkipped := make([]uint64, 0, len(res.SkippedAddresses))
	addedSkip := make(map[types.Address]bool, len(res.SkippedAddresses))

	sortedCQs := make([]pillar.CandidateQueue, len(contractQueues))
	copy(sortedCQs, contractQueues)
	slices.SortFunc(sortedCQs, func(a, b pillar.CandidateQueue) int {
		return a.Address.Cmp(b.Address)
	})
	for _, cq := range sortedCQs {
		if _, skipped := res.SkippedAddresses[cq.Address]; skipped && !addedSkip[cq.Address] {
			chronSkipped = append(chronSkipped, selRPCAddrID(cq.Address))
			addedSkip[cq.Address] = true
		}
	}

	type addrHeight struct {
		addr   types.Address
		height uint64
	}
	selectedSet := make(map[addrHeight]bool, len(res.Selected))
	for _, blk := range res.Selected {
		selectedSet[addrHeight{addr: blk.Address, height: blk.Height}] = true
	}

	lastVisitIdx := make(map[types.Address]int, len(phase2VisitOrder))
	for i, v := range phase2VisitOrder {
		if selectedSet[addrHeight(v)] {
			continue
		}
		lastVisitIdx[v.addr] = i
	}
	type visitedSkip struct {
		addr types.Address
		idx  int
	}
	var p2Visited []visitedSkip
	for addr := range res.SkippedAddresses {
		if addedSkip[addr] {
			continue
		}
		if idx, ok := lastVisitIdx[addr]; ok {
			p2Visited = append(p2Visited, visitedSkip{addr: addr, idx: idx})
		}
	}
	slices.SortFunc(p2Visited, func(a, b visitedSkip) int {
		return a.idx - b.idx
	})
	for _, vs := range p2Visited {
		chronSkipped = append(chronSkipped, selRPCAddrID(vs.addr))
		addedSkip[vs.addr] = true
	}

	// Remaining skipped user addresses (only when MaxAccountBlocks hit before popping).
	selectedCountByAddr := make(map[types.Address]int, len(userQueues))
	for _, blk := range res.Selected {
		selectedCountByAddr[blk.Address]++
	}
	type remSkip struct {
		addr types.Address
		blk  *nom.AccountBlock
	}
	var remUsers []remSkip
	for _, uq := range userQueues {
		if _, skipped := res.SkippedAddresses[uq.Address]; !skipped || addedSkip[uq.Address] {
			continue
		}
		idx := selectedCountByAddr[uq.Address]
		if idx < len(uq.Blocks) {
			remUsers = append(remUsers, remSkip{addr: uq.Address, blk: uq.Blocks[idx]})
		}
	}
	slices.SortStableFunc(remUsers, func(a, b remSkip) int {
		c := pillar.CompareUserPriority(
			a.blk, a.blk.BasePlasma, 0,
			b.blk, b.blk.BasePlasma, 0,
			false, 0, 0,
		)
		if c > 0 {
			return -1
		}
		if c < 0 {
			return 1
		}
		return 0
	})
	for _, ru := range remUsers {
		chronSkipped = append(chronSkipped, selRPCAddrID(ru.addr))
		addedSkip[ru.addr] = true
	}

	// Reverse chronological skip order to match model.bend's head-cons `addr <> sk`.
	slices.Reverse(chronSkipped)

	return fmt.Sprintf(
		"select_run count=%d order_ok=%s fits=%s wire=%d proto=%d plasma=%d cblks=%d ablks=%d entries=%s skipped=%s",
		len(res.Selected),
		bendBool(orderOK),
		bendBool(fits),
		res.UsedWireBytes,
		res.UsedProtoBytes,
		res.UsedUserPlasma,
		res.UsedContractBlocks,
		res.UsedAccountBlocks,
		entriesCSV,
		selRPCFormatNatCSV(chronSkipped),
	), nil
}

// evalComparePriority directly compares real AccountBlocks via BOTH:
//   - real pillar.CompareUserPriority (ContentSelector prefers LARGER hash `>`)
//   - real chain.AccountPool.AddAccountBlockTransaction (AccountPool prefers SMALLER hash `<`)
//
// Directly triggers Go -overlay fault `selector-tiebreak-prefers-smaller-hash`.
func (st *selRPCNodeState) evalComparePriority(args []string) (string, error) {
	if len(args) != 4 {
		return "err compare_priority", nil
	}
	p1, err := selRPCParseU64(args[0])
	if err != nil {
		return "", err
	}
	h1, err := selRPCParseU64(args[1])
	if err != nil {
		return "", err
	}
	p2, err := selRPCParseU64(args[2])
	if err != nil {
		return "", err
	}
	h2, err := selRPCParseU64(args[3])
	if err != nil {
		return "", err
	}

	const basePlasma uint64 = 21_000
	addr := selRPCMakeAddress(100)
	// Encode price in bytes [16:24] and hashID in [24:32]:
	// - When p1 != p2, hashes are always distinct so AccountPool never treats
	//   two differently priced blocks as ErrBlockAlreadyInPool.
	// - When p1 == p2, bytes [0:24] are identical so bytes.Compare compares only
	//   hashID in [24:32], preserving exact hash tie-break ordering and irreflexivity.
	makeCmpHash := func(price, hid uint64) types.Hash {
		var h types.Hash
		binary.BigEndian.PutUint64(h[16:24], price)
		binary.BigEndian.PutUint64(h[24:32], hid)
		return h
	}
	b1 := selRPCBuildRawBlock(addr, 1, nom.BlockTypeUserSend, makeCmpHash(p1, h1), types.ZeroHash, p1, basePlasma, 0)
	b2 := selRPCBuildRawBlock(addr, 1, nom.BlockTypeUserSend, makeCmpHash(p2, h2), types.ZeroHash, p2, basePlasma, 0)

	// 1. Real pillar.CompareUserPriority (same groupIdx=0 so exact equal (p,h) is irreflexive).
	sel := pillar.CompareUserPriority(b1, basePlasma, 0, b2, basePlasma, 0, false, 0, 0) > 0
	selRev := pillar.CompareUserPriority(b2, basePlasma, 0, b1, basePlasma, 0, false, 0, 0) > 0

	// 2. Real chain.AccountPool uncommitted fork replacement polarity.
	ap1 := chain.NewAccountPool(nil)
	if err := ap1.AddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: b2}, false, 0, 0); err != nil {
		return "", fmt.Errorf("AccountPool seed b2: %w", err)
	}
	pool := ap1.AddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: b1}, false, 0, 0) == nil

	ap2 := chain.NewAccountPool(nil)
	if err := ap2.AddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: b1}, false, 0, 0); err != nil {
		return "", fmt.Errorf("AccountPool seed b1: %w", err)
	}
	poolRev := ap2.AddAccountBlockTransaction(&chain.AccountBlockTransaction{Block: b2}, false, 0, 0) == nil

	return fmt.Sprintf("compare_priority sel=%s sel_rev=%s pool=%s pool_rev=%s",
		bendBool(sel), bendBool(selRev), bendBool(pool), bendBool(poolRev)), nil
}

// evalRPCBatchPack drives real rpc.Dispatcher.HandlePayload with a real JSON-RPC 2.0
// batch array whose individual JSON responses have exact byte sizes matching sz_csv
// (accounting for the 2-byte outer '['..']' array envelope and 1-byte inter-item commas).
//
// Directly triggers Go -overlay fault `rpc-batch-skips-32003-cap`.
func (st *selRPCNodeState) evalRPCBatchPack(args []string) (string, error) {
	if len(args) != 2 {
		return "err rpc_batch_pack", nil
	}
	capBytes, err := selRPCParseU64(args[0])
	if err != nil {
		return "", err
	}
	sizes, err := selRPCParseNatCSV(args[1])
	if err != nil {
		return "", err
	}
	if len(sizes) == 0 {
		return "rpc_batch_pack len=0 ok_bytes=0 tail_ok=True items=-", nil
	}

	// JSON envelope `{"jsonrpc":"2.0","id":100,"result":""}` is exactly 38 bytes
	// for 3-digit integer IDs 100..999.
	const envelopeBytes = 38
	if len(sizes) > 899 {
		return "", fmt.Errorf("rpc_batch_pack supports up to 899 items, got %d", len(sizes))
	}

	// Add exactly 2 bytes for outer JSON array '[' + ']' so Dispatcher's
	// `usedBytes := 2; usedBytes + comma + len(respBytes) > maxRespBytes`
	// is 100% isomorphic to model.bend's `used + sz <= cap`.
	d := rpc.NewDispatcher(rpc.MaxBatchCalls, int(capBytes)+2)
	d.RegisterMethod("test.sized", func(_ context.Context, rawParams json.RawMessage) (any, error) {
		var ps []int
		if err := json.Unmarshal(rawParams, &ps); err != nil || len(ps) != 1 || ps[0] < 0 {
			return nil, fmt.Errorf("invalid payload length params: %s", string(rawParams))
		}
		return strings.Repeat("x", ps[0]), nil
	})

	var reqBuf bytes.Buffer
	reqBuf.WriteByte('[')
	for i, sz := range sizes {
		comma := uint64(0)
		if i > 0 {
			comma = 1
			reqBuf.WriteByte(',')
		}
		minSz := uint64(envelopeBytes) + comma
		if sz < minSz {
			return "", fmt.Errorf("rpc_batch_pack item %d size %d < minimum JSON-RPC response size %d", i, sz, minSz)
		}
		payloadLen := int(sz - minSz)
		fmt.Fprintf(&reqBuf, `{"jsonrpc":"2.0","id":%d,"method":"test.sized","params":[%d]}`, 100+i, payloadLen)
	}
	reqBuf.WriteByte(']')

	// Execute REAL production rpc.Dispatcher.HandlePayload!
	respRaw, hasResp := d.HandlePayload(context.Background(), reqBuf.Bytes())
	if !hasResp {
		return "", fmt.Errorf("Dispatcher.HandlePayload returned no response for %d-item batch", len(sizes))
	}

	var respItems []json.RawMessage
	if err := json.Unmarshal(respRaw, &respItems); err != nil {
		return "", fmt.Errorf("unmarshal batch response %q: %w", string(respRaw), err)
	}

	var okBytes uint64
	seenTrunc := false
	tailOK := true
	itemParts := make([]string, 0, len(respItems))

	for i, rawItem := range respItems {
		var env struct {
			Error *rpc.RPCError `json:"error"`
		}
		if err := json.Unmarshal(rawItem, &env); err != nil {
			return "", fmt.Errorf("unmarshal batch item %d: %w", i, err)
		}
		if env.Error != nil {
			if env.Error.Code == rpc.ErrCodeResponseTooLarge {
				seenTrunc = true
				itemParts = append(itemParts, "err32003")
			} else {
				tailOK = false
				itemParts = append(itemParts, fmt.Sprintf("err%d", env.Error.Code))
			}
			continue
		}
		if seenTrunc {
			tailOK = false
		}
		comma := uint64(0)
		if i > 0 {
			comma = 1
		}
		actualSz := uint64(len(bytes.TrimSpace(rawItem))) + comma
		okBytes += actualSz
		itemParts = append(itemParts, fmt.Sprintf("ok:%d", actualSz))
	}

	itemsCSV := "-"
	if len(itemParts) > 0 {
		itemsCSV = strings.Join(itemParts, ",")
	}
	return fmt.Sprintf("rpc_batch_pack len=%d ok_bytes=%d tail_ok=%s items=%s",
		len(respItems), okBytes, bendBool(tailOK), itemsCSV), nil
}

// evalRPCBatchCount drives real rpc.Dispatcher.HandlePayload with a cnt-call
// JSON-RPC 2.0 batch against maxBatchCalls=cap.
func (st *selRPCNodeState) evalRPCBatchCount(args []string) (string, error) {
	if len(args) != 2 {
		return "err rpc_batch_count", nil
	}
	cnt, err := selRPCParseU64(args[0])
	if err != nil {
		return "", err
	}
	capCalls, err := selRPCParseU64(args[1])
	if err != nil {
		return "", err
	}
	if capCalls == 0 {
		return "", fmt.Errorf("rpc_batch_count requires cap >= 1")
	}

	d := rpc.NewDispatcher(int(capCalls), rpc.MaxBatchResponseBytes)
	d.RegisterMethod("test.ping", func(_ context.Context, _ json.RawMessage) (any, error) {
		return "pong", nil
	})

	var reqBuf bytes.Buffer
	reqBuf.WriteByte('[')
	for i := uint64(0); i < cnt; i++ {
		if i > 0 {
			reqBuf.WriteByte(',')
		}
		fmt.Fprintf(&reqBuf, `{"jsonrpc":"2.0","id":%d,"method":"test.ping"}`, i+1)
	}
	reqBuf.WriteByte(']')

	respRaw, hasResp := d.HandlePayload(context.Background(), reqBuf.Bytes())
	if !hasResp {
		return "", fmt.Errorf("Dispatcher.HandlePayload returned no response for batch count=%d cap=%d", cnt, capCalls)
	}
	trimmed := bytes.TrimSpace(respRaw)
	if len(trimmed) == 0 {
		return "", fmt.Errorf("empty batch response for count=%d cap=%d", cnt, capCalls)
	}

	var status string
	if trimmed[0] == '[' {
		status = "Ok"
	} else {
		var env struct {
			Error *rpc.RPCError `json:"error"`
		}
		if err := json.Unmarshal(trimmed, &env); err != nil {
			return "", fmt.Errorf("unmarshal batch count error: %w", err)
		}
		if env.Error == nil {
			status = "Ok"
		} else {
			switch env.Error.Code {
			case rpc.ErrCodeInvalidRequest:
				status = "Err32600"
			case rpc.ErrCodeLimitExceeded:
				status = "Err32005"
			default:
				status = fmt.Sprintf("Err%d", env.Error.Code)
			}
		}
	}
	return "rpc_batch_count status=" + status, nil
}

// evalHTTPGateSet constructs a real rpc.HTTPServer (and its ConcurrencyGate) with
// cap concurrent slots and acquires inf active slots.
func (st *selRPCNodeState) evalHTTPGateSet(args []string) (string, error) {
	if len(args) != 2 {
		return "err http_gate_set", nil
	}
	capSlots, err := selRPCParseU64(args[0])
	if err != nil {
		return "", err
	}
	inf, err := selRPCParseU64(args[1])
	if err != nil {
		return "", err
	}
	if capSlots == 0 {
		return "", fmt.Errorf("http_gate_set requires cap >= 1")
	}
	if inf > capSlots {
		return "", fmt.Errorf("http_gate_set requires in_flight (%d) <= cap (%d)", inf, capSlots)
	}

	st.httpSrv = newSelRPCHTTPServer(int(capSlots))
	gate := st.httpSrv.Gate()
	for i := uint64(0); i < inf; i++ {
		if !gate.TryAcquire() {
			return "", fmt.Errorf("http_gate_set failed to pre-acquire slot %d/%d", i+1, capSlots)
		}
	}
	return fmt.Sprintf("http_gate_set cap=%d in_flight=%d", gate.Limit(), gate.InFlight()), nil
}

// evalHTTPGateAdmit attempts to acquire one slot on the real rpc.HTTPServer's
// ConcurrencyGate; when rejected, sends a real POST / request through
// HTTPServer.Handler().ServeHTTP to read the exact HTTP status (503) and JSON-RPC
// error code (-32005).
//
// Directly triggers Go -overlay fault `rpc-concurrency-gate-allows-above-256`.
func (st *selRPCNodeState) evalHTTPGateAdmit() (string, error) {
	gate := st.httpSrv.Gate()
	if gate.TryAcquire() {
		return fmt.Sprintf("http_gate_admit admitted=True status=200 err=Ok in_flight=%d", gate.InFlight()), nil
	}

	// Gate saturated: verify real HTTPServer.serveHTTP returns HTTP 503 + JSON-RPC -32005!
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"test.ping"}`))
	req.Host = "localhost"
	rec := httptest.NewRecorder()
	st.httpSrv.Handler().ServeHTTP(rec, req)

	errStr := "Ok"
	var env struct {
		Error *rpc.RPCError `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err == nil && env.Error != nil {
		errStr = strconv.Itoa(env.Error.Code)
	}
	return fmt.Sprintf("http_gate_admit admitted=False status=%d err=%s in_flight=%d",
		rec.Code, errStr, gate.InFlight()), nil
}

func (st *selRPCNodeState) evalHTTPGateRelease() (string, error) {
	gate := st.httpSrv.Gate()
	gate.Release()
	return fmt.Sprintf("http_gate_release in_flight=%d", gate.InFlight()), nil
}

// evalHTTPGateDefault tests the default rpc.HTTPServer ConcurrencyGate (256 max
// concurrent requests) at in_flight=inf.
//
// Directly triggers Go -overlay fault `rpc-concurrency-gate-allows-above-256` at inf=256!
func (st *selRPCNodeState) evalHTTPGateDefault(args []string) (string, error) {
	if len(args) != 1 {
		return "err http_gate_default", nil
	}
	inf, err := selRPCParseU64(args[0])
	if err != nil {
		return "", err
	}
	if inf > rpc.DefaultMaxConcurrentHTTPRequests {
		return "", fmt.Errorf("http_gate_default requires in_flight (%d) <= default cap (%d)",
			inf, rpc.DefaultMaxConcurrentHTTPRequests)
	}

	// Pass MaxConcurrentHTTPRequest: 0 so NewHTTPServer applies default 256 cap.
	srv := newSelRPCHTTPServer(0)
	gate := srv.Gate()
	for i := uint64(0); i < inf; i++ {
		if !gate.TryAcquire() {
			return "", fmt.Errorf("http_gate_default failed to pre-acquire slot %d/%d", i+1, gate.Limit())
		}
	}

	admitted := gate.TryAcquire()
	if !admitted {
		// Verify real HTTPServer rejects with HTTP 503 + JSON-RPC -32005!
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"test.ping"}`))
		req.Host = "localhost"
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		var env struct {
			Error *rpc.RPCError `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || rec.Code != http.StatusServiceUnavailable || env.Error == nil || env.Error.Code != rpc.ErrCodeLimitExceeded {
			return fmt.Sprintf("http_gate_default admitted=False status=%d body=%s in_flight=%d",
				rec.Code, strings.TrimSpace(rec.Body.String()), gate.InFlight()), nil
		}
	}
	return fmt.Sprintf("http_gate_default admitted=%s in_flight=%d", bendBool(admitted), gate.InFlight()), nil
}

func selRPCNoopSubSend(_ []byte) {}

// evalWSSubSet constructs a real rpc.SubscriptionManager(ccap, gcap) and installs
// c subscriptions on connID=1 plus (g - c) subscriptions across helper connections.
func (st *selRPCNodeState) evalWSSubSet(args []string) (string, error) {
	if len(args) != 4 {
		return "err ws_sub_set", nil
	}
	ccap, err := selRPCParseU64(args[0])
	if err != nil {
		return "", err
	}
	gcap, err := selRPCParseU64(args[1])
	if err != nil {
		return "", err
	}
	c, err := selRPCParseU64(args[2])
	if err != nil {
		return "", err
	}
	g, err := selRPCParseU64(args[3])
	if err != nil {
		return "", err
	}
	if ccap == 0 || gcap == 0 {
		return "", fmt.Errorf("ws_sub_set requires ccap >= 1 and gcap >= 1")
	}
	if c > ccap || g > gcap || c > g {
		return "", fmt.Errorf("ws_sub_set invalid counts c=%d/%d g=%d/%d", c, ccap, g, gcap)
	}

	sm := rpc.NewSubscriptionManager(int(ccap), int(gcap))
	connIDs := make([]string, 0, c)
	for i := uint64(0); i < c; i++ {
		id, err := sm.Subscribe(1, rpc.SubStreamMomentums, types.ZeroAddress, selRPCNoopSubSend)
		if err != nil {
			return "", fmt.Errorf("ws_sub_set seed conn sub %d/%d: %w", i+1, c, err)
		}
		connIDs = append(connIDs, id)
	}

	otherCount := g - c
	otherRefs := make([]selRPCSubRef, 0, otherCount)
	var curConn uint64 = 2
	var curConnCount uint64
	for i := uint64(0); i < otherCount; i++ {
		if curConnCount >= ccap {
			curConn++
			curConnCount = 0
		}
		id, err := sm.Subscribe(curConn, rpc.SubStreamMomentums, types.ZeroAddress, selRPCNoopSubSend)
		if err != nil {
			return "", fmt.Errorf("ws_sub_set seed other sub %d/%d (conn=%d): %w", i+1, otherCount, curConn, err)
		}
		otherRefs = append(otherRefs, selRPCSubRef{connID: curConn, subID: id})
		curConnCount++
	}

	st.wsSubMgr = sm
	st.wsConnCap = int(ccap)
	st.wsGlobalCap = int(gcap)
	st.wsConnSubIDs = connIDs
	st.wsOtherSubIDs = otherRefs

	global, perConn := sm.Stats(1)
	return fmt.Sprintf("ws_sub_set ccap=%d gcap=%d c=%d g=%d", ccap, gcap, perConn, global), nil
}

func (st *selRPCNodeState) evalWSSubAdmit() (string, error) {
	id, err := st.wsSubMgr.Subscribe(1, rpc.SubStreamMomentums, types.ZeroAddress, selRPCNoopSubSend)
	ok := err == nil
	if ok {
		st.wsConnSubIDs = append(st.wsConnSubIDs, id)
	}
	global, perConn := st.wsSubMgr.Stats(1)
	return fmt.Sprintf("ws_sub_admit ok=%s c=%d g=%d", bendBool(ok), perConn, global), nil
}

func (st *selRPCNodeState) evalWSSubRelease() (string, error) {
	if len(st.wsConnSubIDs) > 0 {
		last := st.wsConnSubIDs[len(st.wsConnSubIDs)-1]
		st.wsConnSubIDs = st.wsConnSubIDs[:len(st.wsConnSubIDs)-1]
		st.wsSubMgr.Unsubscribe(1, last)
	} else if len(st.wsOtherSubIDs) > 0 {
		last := st.wsOtherSubIDs[len(st.wsOtherSubIDs)-1]
		st.wsOtherSubIDs = st.wsOtherSubIDs[:len(st.wsOtherSubIDs)-1]
		st.wsSubMgr.Unsubscribe(last.connID, last.subID)
	}
	global, perConn := st.wsSubMgr.Stats(1)
	return fmt.Sprintf("ws_sub_release c=%d g=%d", perConn, global), nil
}

// evalStory runs the complete concrete end-to-end verification story matching
// model.bend's story_selector_rpc() across all 4 production subsystems.
func (st *selRPCNodeState) evalStory() (string, error) {
	sub := newSelRPCNodeState()

	// Part 1: ContentSelector Phase 1 atomic contract batch + Phase 2 user skip & ordering
	cw1, cp1 := selRPCMeasureBlock(10, 1, nom.BlockTypeContractSend, 0, 0, 0, 0)
	cw2, cp2 := selRPCMeasureBlock(10, 2, nom.BlockTypeContractReceive, 0, 0, 0, 0)
	bw1, bp1 := selRPCMeasureBlock(12, 1, nom.BlockTypeContractSend, 0, 0, 0, 1400)
	bw2, bp2 := selRPCMeasureBlock(12, 2, nom.BlockTypeContractReceive, 0, 0, 0, 0)
	uw1, up1 := selRPCMeasureBlock(20, 1, nom.BlockTypeUserSend, 10, 9, 4, 0)
	uw2, up2 := selRPCMeasureBlock(20, 2, nom.BlockTypeUserSend, 10, 5, 4, 0)
	uw3, up3 := selRPCMeasureBlock(21, 1, nom.BlockTypeUserSend, 10, 8, 4, 0)

	maxWire := pillar.MomentumWireBaseBytes + cw1 + cw2 + uw3 + 100
	maxProto := cp1 + cp2 + up3 + 100
	wantWire := pillar.MomentumWireBaseBytes + cw1 + cw2 + uw3
	wantProto := cp1 + cp2 + up3

	steps := []struct {
		cmd  string
		want string
	}{
		{
			cmd:  fmt.Sprintf("budget_set %d %d 20 5 6 %d", maxWire, maxProto, pillar.MomentumWireBaseBytes),
			want: fmt.Sprintf("budget_set wire=%d proto=%d plasma=20 cblks=5 ablks=6 base_wire=%d", maxWire, maxProto, pillar.MomentumWireBaseBytes),
		},
		{
			cmd:  fmt.Sprintf("contract_add 1 10 2 %d %d 1 10,1,%d,%d", cw2, cp2, cw1, cp1),
			want: "contract_add count=1",
		},
		{
			cmd:  fmt.Sprintf("contract_add 2 12 2 %d %d 1 12,1,%d,%d", bw2, bp2, bw1, bp1),
			want: "contract_add count=2",
		},
		{
			cmd:  fmt.Sprintf("user_add 20 1 10 9 %d %d 4 0", uw1, up1),
			want: "user_add count=1",
		},
		{
			cmd:  fmt.Sprintf("user_add 20 2 10 5 %d %d 4 1", uw2, up2),
			want: "user_add count=2",
		},
		{
			cmd:  fmt.Sprintf("user_add 21 1 10 8 %d %d 4 1", uw3, up3),
			want: "user_add count=3",
		},
		{
			cmd:  "select_run 1",
			want: fmt.Sprintf("select_run count=3 order_ok=True fits=True wire=%d proto=%d plasma=4 cblks=2 ablks=3 entries=C:10:1:1,C:10:2:1,U:21:1:0 skipped=20,12", wantWire, wantProto),
		},
		// Part 2: Priority tie-break polarity (ContentSelector > vs AccountPool <)
		{
			cmd:  "compare_priority 5 7 5 3",
			want: "compare_priority sel=True sel_rev=False pool=False pool_rev=True",
		},
		// Part 3: RPC batch cap sticky -32003 truncation & batch count cap -32600
		{
			cmd:  "rpc_batch_pack 90 50,60,40",
			want: "rpc_batch_pack len=3 ok_bytes=50 tail_ok=True items=ok:50,err32003,err32003",
		},
		{
			cmd:  "rpc_batch_count 0 10",
			want: "rpc_batch_count status=Err32600",
		},
		{
			cmd:  "rpc_batch_count 10 10",
			want: "rpc_batch_count status=Ok",
		},
		{
			cmd:  "rpc_batch_count 11 10",
			want: "rpc_batch_count status=Err32600",
		},
		// Part 4: HTTP concurrency gate (503/-32005, default 256) & WS sub caps (64/conn, 4096/global)
		{
			cmd:  "http_gate_set 4 3",
			want: "http_gate_set cap=4 in_flight=3",
		},
		{
			cmd:  "http_gate_admit",
			want: "http_gate_admit admitted=True status=200 err=Ok in_flight=4",
		},
		{
			cmd:  "http_gate_admit",
			want: "http_gate_admit admitted=False status=503 err=-32005 in_flight=4",
		},
		{
			cmd:  "http_gate_default 256",
			want: "http_gate_default admitted=False in_flight=256",
		},
		{
			cmd:  "ws_sub_set 3 10 2 5",
			want: "ws_sub_set ccap=3 gcap=10 c=2 g=5",
		},
		{
			cmd:  "ws_sub_admit",
			want: "ws_sub_admit ok=True c=3 g=6",
		},
		{
			cmd:  "ws_sub_admit",
			want: "ws_sub_admit ok=False c=3 g=6",
		},
		{
			cmd:  "ws_sub_set 3 10 1 10",
			want: "ws_sub_set ccap=3 gcap=10 c=1 g=10",
		},
		{
			cmd:  "ws_sub_admit",
			want: "ws_sub_admit ok=False c=1 g=10",
		},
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
	if rpc.DefaultMaxConcurrentHTTPRequests != 256 || rpc.DefaultMaxSubsPerConn != 64 || rpc.DefaultMaxSubsGlobal != 4096 {
		return "story ok=False", nil
	}
	return "story ok=True", nil
}

// -----------------------------------------------------------------------------
// Scenario Runner, Written Scenarios & Seeded Random Generator
// -----------------------------------------------------------------------------

type selRPCScenario struct {
	name  string
	lines []string
}

func runSelectorRPCScenarios(t *testing.T, runner *bendRunner, scenarios []selRPCScenario) (totalSteps int, different int) {
	t.Helper()

	type batchEntry struct {
		scenario selRPCScenario
		startIdx int
	}

	var batchLines []string
	var entries []batchEntry

	flush := func() {
		if len(batchLines) == 0 {
			return
		}
		modelLines, err := runner.runSelectorRPCTraceBatch(batchLines)
		if err != nil {
			emitUnreadable(t, entries[0].scenario.name, err.Error())
			batchLines = nil
			entries = nil
			return
		}

		node := newSelRPCNodeState()
		for _, ent := range entries {
			if _, err := node.evalCommand("reset_all"); err != nil {
				emitUnreadable(t, ent.scenario.name, err.Error())
				continue
			}
			for i, cmdLine := range ent.scenario.lines {
				totalSteps++
				modelLine := modelLines[ent.startIdx+1+i]
				if strings.HasPrefix(modelLine, "err ") {
					emitUnreadable(t, ent.scenario.name, fmt.Sprintf("model error at step %d (%s): %s", i, cmdLine, modelLine))
					break
				}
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
		if len(batchLines) > 0 && len(batchLines)+needed > selRPCMaxBatchCmds {
			flush()
		}
		entries = append(entries, batchEntry{scenario: sc, startIdx: len(batchLines)})
		batchLines = append(batchLines, "reset_all")
		batchLines = append(batchLines, sc.lines...)
	}
	flush()
	return totalSteps, different
}

func selRPCContractAddCmd(batchID, addrID, startHeight uint64, descDataLens []int, parentDataLen int, valid bool) (cmd string, totalWire, totalProto uint64) {
	descParts := make([]string, 0, len(descDataLens))
	h := startHeight
	for _, dl := range descDataLens {
		dw, dp := selRPCMeasureBlock(addrID, h, nom.BlockTypeContractSend, 0, 0, 0, dl)
		descParts = append(descParts, fmt.Sprintf("%d,%d,%d,%d", addrID, h, dw, dp))
		totalWire += dw
		totalProto += dp
		h++
	}
	pw, pp := selRPCMeasureBlock(addrID, h, nom.BlockTypeContractReceive, 0, 0, 0, parentDataLen)
	totalWire += pw
	totalProto += pp

	descsStr := "-"
	if len(descParts) > 0 {
		descsStr = strings.Join(descParts, ";")
	}
	v := 0
	if valid {
		v = 1
	}
	return fmt.Sprintf("contract_add %d %d %d %d %d %d %s", batchID, addrID, h, pw, pp, v, descsStr), totalWire, totalProto
}

func selRPCUserAddCmd(addrID, height, price, hashID, plasma uint64, dataLen int, valid bool) (cmd string, wire, proto uint64) {
	wire, proto = selRPCMeasureBlock(addrID, height, nom.BlockTypeUserSend, price, hashID, plasma, dataLen)
	v := 0
	if valid {
		v = 1
	}
	return fmt.Sprintf("user_add %d %d %d %d %d %d %d %d", addrID, height, price, hashID, wire, proto, plasma, v), wire, proto
}

func selRPCWrittenScenarios() []selRPCScenario {
	// Scenario 1: Phase 1 atomic contract batches & contracts-before-users phase order (Laws 1, 2, 5, 6)
	cb1Cmd, cb1W, cb1P := selRPCContractAddCmd(1, 10, 1, []int{0}, 0, true)
	cb2Cmd, _, _ := selRPCContractAddCmd(2, 12, 1, []int{1200}, 0, true) // overflows wire/proto atomically
	cb3Cmd, _, _ := selRPCContractAddCmd(3, 14, 1, []int{0}, 0, false)   // invalid batch -> skips addr 14
	cb4Cmd, _, _ := selRPCContractAddCmd(4, 14, 3, nil, 0, true)         // same addr 14 -> skipped by contiguity
	u1Cmd, u1W, u1P := selRPCUserAddCmd(20, 1, 15, 40, 25, 0, true)
	u2Cmd, u2W, u2P := selRPCUserAddCmd(21, 1, 10, 30, 25, 0, true)
	sc1MaxW := pillar.MomentumWireBaseBytes + cb1W + u1W + u2W + 200
	sc1MaxP := cb1P + u1P + u2P + 200

	// Scenario 2: Skipped-address height contiguity & other addresses continue (Laws 3, 4, 9)
	s2uBad1, _, _ := selRPCUserAddCmd(20, 1, 20, 90, 10, 0, false)
	s2uBad2, _, _ := selRPCUserAddCmd(20, 2, 20, 85, 10, 0, true)
	s2uOk1, s2w1, s2p1 := selRPCUserAddCmd(21, 1, 15, 50, 10, 0, true)
	s2uOk2, s2w2, s2p2 := selRPCUserAddCmd(21, 2, 15, 40, 10, 0, true)
	s2uBig1, _, _ := selRPCUserAddCmd(22, 1, 10, 60, 10, 900, true) // overflows wire budget
	s2uBig2, _, _ := selRPCUserAddCmd(22, 2, 10, 55, 10, 0, true)   // would fit, MUST be skipped!
	s2uTail, s2w3, s2p3 := selRPCUserAddCmd(23, 1, 5, 30, 10, 0, true)
	sc2MaxW := pillar.MomentumWireBaseBytes + s2w1 + s2w2 + s2w3 + 50
	sc2MaxP := s2p1 + s2p2 + s2p3 + 50

	// Scenario 3: All 5 momentum budgets exact fit & exact overflow (Laws 5, 6)
	b3u1, b3w1, b3p1 := selRPCUserAddCmd(30, 1, 30, 10, 50, 0, true)
	b3u2, b3w2, b3p2 := selRPCUserAddCmd(31, 1, 20, 10, 50, 0, true)
	b3c1, b3cw1, b3cp1 := selRPCContractAddCmd(1, 10, 1, []int{0}, 0, true) // 2 contract blocks
	b3c2, _, _ := selRPCContractAddCmd(2, 11, 1, []int{0}, 0, true)         // overflows cblks=2

	// Scenario 4: Intentional tie-break polarity — ContentSelector > vs AccountPool < (Laws 7, 8)
	// Directly triggers Go -overlay fault `selector-tiebreak-prefers-smaller-hash` in BOTH
	// compare_priority AND select_run!
	p4u1, p4w1, p4p1 := selRPCUserAddCmd(40, 1, 10, 10, 10, 0, true)
	p4u2, p4w2, p4p2 := selRPCUserAddCmd(41, 1, 10, 50, 10, 0, true) // largest hash -> MUST pop 1st!
	p4u3, p4w3, p4p3 := selRPCUserAddCmd(42, 1, 10, 30, 10, 0, true) // middle hash -> MUST pop 2nd!
	p4MaxW := pillar.MomentumWireBaseBytes + p4w1 + p4w2 + p4w3 + 100
	p4MaxP := p4p1 + p4p2 + p4p3 + 100

	return []selRPCScenario{
		{
			name: "written-phase1-atomic-contracts-and-phase-order",
			lines: []string{
				fmt.Sprintf("budget_set %d %d 100 10 10 %d", sc1MaxW, sc1MaxP, pillar.MomentumWireBaseBytes),
				"contract_clear",
				cb1Cmd,
				cb2Cmd,
				cb3Cmd,
				cb4Cmd,
				"user_clear",
				u1Cmd,
				u2Cmd,
				"select_run 1",
				"select_run 0",
			},
		},
		{
			name: "written-skipped-address-contiguity-and-other-addresses-continue",
			lines: []string{
				fmt.Sprintf("budget_set %d %d 100 10 10 %d", sc2MaxW, sc2MaxP, pillar.MomentumWireBaseBytes),
				s2uBad1,
				s2uBad2,
				s2uOk1,
				s2uOk2,
				s2uBig1,
				s2uBig2,
				s2uTail,
				"select_run 1",
			},
		},
		{
			name: "written-all-five-budgets-exact-boundaries",
			lines: []string{
				// 1. Exact wire boundary: fits b3u1 exactly, b3u2 overflows by 1 byte
				fmt.Sprintf("budget_set %d 10000 1000 10 10 %d", pillar.MomentumWireBaseBytes+b3w1, pillar.MomentumWireBaseBytes),
				b3u1,
				b3u2,
				"select_run 1",
				// 2. Exact proto boundary: fits b3u1 exactly, b3u2 overflows by 1 byte
				fmt.Sprintf("budget_set 10000 %d 1000 10 10 %d", b3p1, pillar.MomentumWireBaseBytes),
				"select_run 1",
				// 3. Exact user plasma boundary: fits b3u1 (50), b3u2 (50 -> 100 > 99) overflows
				fmt.Sprintf("budget_set 10000 10000 99 10 10 %d", pillar.MomentumWireBaseBytes),
				"select_run 1",
				// 4. Exact MaxContractBlocks boundary (cblks=2, ablks=4): cb1 (2 blocks) + users (2 blocks) fit; cb2 skipped
				fmt.Sprintf("budget_set %d %d 1000 2 4 %d",
					pillar.MomentumWireBaseBytes+b3cw1+b3w1+b3w2+200, b3cp1+b3p1+b3p2+200, pillar.MomentumWireBaseBytes),
				b3c1,
				b3c2,
				"select_run 1",
				// 5. Exact MaxAccountBlocks boundary (cblks=4, ablks=3): cb1 (2) + b3u1 (1) = 3; b3u2 skipped!
				fmt.Sprintf("budget_set %d %d 1000 4 3 %d",
					pillar.MomentumWireBaseBytes+b3cw1+b3w1+b3w2+200, b3cp1+b3p1+b3p2+200, pillar.MomentumWireBaseBytes),
				"contract_clear",
				b3c1,
				"select_run 1",
			},
		},
		{
			name: "written-priority-polarity-selector-larger-vs-pool-smaller",
			lines: []string{
				// Directly triggers Go -overlay fault `selector-tiebreak-prefers-smaller-hash`!
				"compare_priority 10 3 10 7",
				"compare_priority 10 99 10 12",
				"compare_priority 10 5 10 5",
				"compare_priority 20 1 10 99",
				"compare_priority 5 99 15 1",
				"compare_priority 0 2 0 8",
				// Same tie-break through real ContentSelector max-heap (full selection + 1-slot cap):
				fmt.Sprintf("budget_set %d %d 100 10 3 %d", p4MaxW, p4MaxP, pillar.MomentumWireBaseBytes),
				p4u1,
				p4u2,
				p4u3,
				"select_run 1",
				fmt.Sprintf("budget_set %d %d 100 10 1 %d", p4MaxW, p4MaxP, pillar.MomentumWireBaseBytes),
				"select_run 1",
			},
		},
		{
			name: "written-rpc-batch-32003-tail-truncation-and-count-cap",
			lines: []string{
				// Directly triggers Go -overlay fault `rpc-batch-skips-32003-cap`!
				"rpc_batch_pack 200 60,70,50",
				"rpc_batch_pack 130 60,70",
				"rpc_batch_pack 129 60,70,40",
				"rpc_batch_pack 50 60,40,40",
				"rpc_batch_pack 0 40,40",
				"rpc_batch_pack 100 -",
				// Batch call count cap [1..max_calls] -> -32600 on 0 or > max_calls
				"rpc_batch_count 0 10",
				"rpc_batch_count 1 10",
				"rpc_batch_count 10 10",
				"rpc_batch_count 11 10",
				"rpc_batch_count 1000 1000",
				"rpc_batch_count 1001 1000",
			},
		},
		{
			name: "written-http-concurrency-gate-256-ws-sub-caps-and-story",
			lines: []string{
				// Directly triggers Go -overlay fault `rpc-concurrency-gate-allows-above-256`!
				"http_gate_set 4 2",
				"http_gate_admit",
				"http_gate_admit",
				"http_gate_admit",
				"http_gate_admit",
				"http_gate_release",
				"http_gate_admit",
				"http_gate_release",
				"http_gate_release",
				"http_gate_release",
				"http_gate_release",
				"http_gate_release",
				"http_gate_default 0",
				"http_gate_default 255",
				"http_gate_default 256",
				// WebSocket per-conn (64) & global (4096) subscription caps
				"ws_sub_set 3 10 1 5",
				"ws_sub_admit",
				"ws_sub_admit",
				"ws_sub_admit",
				"ws_sub_release",
				"ws_sub_admit",
				"ws_sub_set 64 10 2 9",
				"ws_sub_admit",
				"ws_sub_admit",
				"ws_sub_release",
				"ws_sub_admit",
				"ws_sub_set 64 4096 63 63",
				"ws_sub_admit",
				"ws_sub_admit",
				"ws_sub_release",
				"story",
			},
		},
	}
}

func buildSelectorRPCRandomScenario(rng *rand.Rand, idx int) selRPCScenario {
	var lines []string

	// 1. Random ContentSelector pass (contracts + users + all 5 budgets)
	var cbCmds []string
	var totalCBW, totalCBP uint64
	numContracts := 1 + rng.Intn(2)
	for c := 0; c < numContracts; c++ {
		addrID := uint64(10 + c*2)
		numDescs := rng.Intn(3)
		descLens := make([]int, numDescs)
		for d := 0; d < numDescs; d++ {
			if rng.Intn(4) == 0 {
				descLens[d] = 400 + rng.Intn(400)
			}
		}
		parentLen := 0
		if rng.Intn(4) == 0 {
			parentLen = 200 + rng.Intn(300)
		}
		valid := rng.Intn(4) != 0
		cmd, w, p := selRPCContractAddCmd(uint64(c+1), addrID, 1, descLens, parentLen, valid)
		cbCmds = append(cbCmds, cmd)
		totalCBW += w
		totalCBP += p
	}

	var uCmds []string
	var totalUW, totalUP, totalUPl uint64
	numUserAddrs := 2 + rng.Intn(3)
	usedPair := make(map[[2]uint64]bool)
	nextUniquePair := func(price uint64) (uint64, uint64) {
		for {
			h := uint64(1 + rng.Intn(200))
			key := [2]uint64{price, h}
			if !usedPair[key] {
				usedPair[key] = true
				return price, h
			}
		}
	}
	for u := 0; u < numUserAddrs; u++ {
		addrID := uint64(20 + u)
		// Frequently pick equal prices across users to exercise hash tie-breaking!
		basePrice := uint64(5 + rng.Intn(3)*5)
		blocksForAddr := 1 + rng.Intn(2)
		prevPrice := basePrice + 5
		prevHash := uint64(250)
		for b := 0; b < blocksForAddr; b++ {
			// Keep priority strictly decreasing along same address's ascending heights
			// so global sort_user_cands matches K-way merge heap order identically.
			var pr, hs uint64
			if b == 0 {
				pr, hs = nextUniquePair(basePrice)
			} else {
				pr = basePrice
				if prevHash <= 2 {
					pr = basePrice - 1
					hs = uint64(1 + rng.Intn(100))
				} else {
					for {
						hs = uint64(1 + rng.Intn(int(prevHash-1)))
						key := [2]uint64{pr, hs}
						if !usedPair[key] {
							usedPair[key] = true
							break
						}
					}
				}
				_ = prevPrice
			}
			prevPrice = pr
			prevHash = hs
			pl := uint64(10 + rng.Intn(4)*10)
			dl := 0
			if rng.Intn(4) == 0 {
				dl = 200 + rng.Intn(400)
			}
			valid := rng.Intn(4) != 0
			cmd, w, p := selRPCUserAddCmd(addrID, uint64(b+1), pr, hs, pl, dl, valid)
			uCmds = append(uCmds, cmd)
			totalUW += w
			totalUP += p
			totalUPl += pl
		}
	}

	// Pick budgets that randomly exercise tight vs generous limits across all 5 dimensions.
	maxW := pillar.MomentumWireBaseBytes + (totalCBW+totalUW)/uint64(1+rng.Intn(2)) + uint64(rng.Intn(400))
	maxP := (totalCBP+totalUP)/uint64(1+rng.Intn(2)) + uint64(rng.Intn(400))
	maxPl := totalUPl/uint64(1+rng.Intn(2)) + uint64(rng.Intn(30))
	maxCB := uint64(1 + rng.Intn(6))
	maxAB := uint64(1 + rng.Intn(8))

	lines = append(lines, fmt.Sprintf("budget_set %d %d %d %d %d %d",
		maxW, maxP, maxPl, maxCB, maxAB, pillar.MomentumWireBaseBytes))
	lines = append(lines, cbCmds...)
	lines = append(lines, uCmds...)
	lines = append(lines, "select_run 1")

	// 2. Random compare_priority (including frequent equal-price tie-breaks)
	p1 := uint64(rng.Intn(5) * 5)
	p2 := p1
	if rng.Intn(2) == 0 {
		p2 = uint64(rng.Intn(5) * 5)
	}
	h1 := uint64(1 + rng.Intn(10))
	h2 := uint64(1 + rng.Intn(10))
	lines = append(lines, fmt.Sprintf("compare_priority %d %d %d %d", p1, h1, p2, h2))

	// 3. Random rpc_batch_pack + rpc_batch_count
	nItems := 2 + rng.Intn(4)
	szParts := make([]string, nItems)
	var sumSz uint64
	for i := 0; i < nItems; i++ {
		sz := uint64(42 + rng.Intn(60))
		szParts[i] = strconv.FormatUint(sz, 10)
		sumSz += sz
	}
	var batchCap uint64
	switch rng.Intn(4) {
	case 0:
		batchCap = 0
	case 1:
		batchCap = sumSz / 2
	case 2:
		batchCap = sumSz
	default:
		batchCap = sumSz + 50
	}
	lines = append(lines, fmt.Sprintf("rpc_batch_pack %d %s", batchCap, strings.Join(szParts, ",")))

	countCap := 1 + rng.Intn(10)
	countReq := rng.Intn(countCap + 3)
	lines = append(lines, fmt.Sprintf("rpc_batch_count %d %d", countReq, countCap))

	// 4. Random HTTP concurrency gate
	hCap := 1 + rng.Intn(6)
	hInf := rng.Intn(hCap + 1)
	lines = append(lines, fmt.Sprintf("http_gate_set %d %d", hCap, hInf))
	lines = append(lines, "http_gate_admit")
	lines = append(lines, "http_gate_admit")
	lines = append(lines, "http_gate_release")
	lines = append(lines, "http_gate_admit")
	defInfs := []int{0, 128, 255, 256}
	lines = append(lines, fmt.Sprintf("http_gate_default %d", defInfs[rng.Intn(len(defInfs))]))

	// 5. Random WS subscription caps
	ccap := 1 + rng.Intn(4)
	gcap := ccap + rng.Intn(6)
	c := rng.Intn(ccap + 1)
	g := c + rng.Intn(gcap-c+1)
	lines = append(lines, fmt.Sprintf("ws_sub_set %d %d %d %d", ccap, gcap, c, g))
	lines = append(lines, "ws_sub_admit")
	lines = append(lines, "ws_sub_admit")
	lines = append(lines, "ws_sub_release")
	lines = append(lines, "ws_sub_admit")

	return selRPCScenario{
		name:  fmt.Sprintf("random-%03d", idx),
		lines: lines,
	}
}

// TestBendSelectorRPC runs Phase 7 Steps 4 & 5 differential verification against
// test/bend/selector_rpc/trace.bend using real production ContentSelector,
// CompareUserPriority, AccountPool, rpc.Dispatcher, rpc.ConcurrencyGate,
// rpc.HTTPServer, and rpc.SubscriptionManager.
func TestBendSelectorRPC(t *testing.T) {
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
	seed, err := parseEnvInt64("BEND_SEED", 20260409)
	if err != nil {
		emitUnreadable(t, "setup", fmt.Sprintf("invalid BEND_SEED: %v", err))
		return
	}

	scenarios := selRPCWrittenScenarios()
	rng := rand.New(rand.NewSource(seed))
	for i := 0; i < randomCount; i++ {
		scenarios = append(scenarios, buildSelectorRPCRandomScenario(rng, i))
	}

	steps, diff := runSelectorRPCScenarios(t, runner, scenarios)
	t.Logf("selector_rpc: scenarios=%d steps=%d different=%d (mode=%s random=%d seed=%d)",
		len(scenarios), steps, diff, runner.mode, randomCount, seed)
}

// -----------------------------------------------------------------------------
// Step 6: Sharded Deterministic Exhaustive Enumeration
// -----------------------------------------------------------------------------

type selRPCExState struct {
	seq int
}

type selRPCExAction struct {
	name  string
	build func(st selRPCExState) ([]string, selRPCExState)
}

func selRPCExhaustiveAlphabet() []selRPCExAction {
	cbFit, cbFitW, cbFitP := selRPCContractAddCmd(1, 10, 1, []int{0}, 0, true)
	cbBig, _, _ := selRPCContractAddCmd(2, 12, 1, []int{900}, 0, true)
	uFit, uFitW, uFitP := selRPCUserAddCmd(21, 1, 10, 50, 15, 0, true)
	uLow, uLowW, uLowP := selRPCUserAddCmd(22, 1, 10, 20, 15, 0, true)
	uBad1, _, _ := selRPCUserAddCmd(20, 1, 15, 90, 15, 0, false)
	uBad2, _, _ := selRPCUserAddCmd(20, 2, 15, 80, 15, 0, true)

	return []selRPCExAction{
		{
			name: "selector_contract_batch_and_phase_order",
			build: func(st selRPCExState) ([]string, selRPCExState) {
				st.seq++
				maxW := pillar.MomentumWireBaseBytes + cbFitW + uFitW + 100
				maxP := cbFitP + uFitP + 100
				lines := []string{
					fmt.Sprintf("budget_set %d %d 40 4 6 %d", maxW, maxP, pillar.MomentumWireBaseBytes),
					"contract_clear",
					cbFit,
					cbBig,
					"user_clear",
					uFit,
					"select_run 1",
				}
				return lines, st
			},
		},
		{
			name: "selector_user_skip_and_priority_tiebreak",
			build: func(st selRPCExState) ([]string, selRPCExState) {
				st.seq++
				maxW := pillar.MomentumWireBaseBytes + uFitW + uLowW + 100
				maxP := uFitP + uLowP + 100
				lines := []string{
					"compare_priority 10 20 10 50",
					"compare_priority 10 50 10 50",
					fmt.Sprintf("budget_set %d %d 40 4 2 %d", maxW, maxP, pillar.MomentumWireBaseBytes),
					"contract_clear",
					"user_clear",
					uBad1,
					uBad2,
					uLow,
					uFit,
					"select_run 1",
				}
				return lines, st
			},
		},
		{
			name: "rpc_batch_32003_tail_and_count_cap",
			build: func(st selRPCExState) ([]string, selRPCExState) {
				st.seq++
				lines := []string{
					"rpc_batch_pack 110 60,70,40",
					"rpc_batch_pack 180 60,70,40",
					"rpc_batch_count 0 5",
					"rpc_batch_count 5 5",
					"rpc_batch_count 6 5",
				}
				return lines, st
			},
		},
		{
			name: "http_concurrency_gate_cap_and_release",
			build: func(st selRPCExState) ([]string, selRPCExState) {
				st.seq++
				lines := []string{
					"http_gate_set 3 2",
					"http_gate_admit",
					"http_gate_admit",
					"http_gate_release",
					"http_gate_admit",
					"http_gate_default 255",
					"http_gate_default 256",
				}
				return lines, st
			},
		},
		{
			name: "ws_subscription_conn_and_global_caps",
			build: func(st selRPCExState) ([]string, selRPCExState) {
				st.seq++
				lines := []string{
					"ws_sub_set 2 5 1 4",
					"ws_sub_admit",
					"ws_sub_admit",
					"ws_sub_release",
					"ws_sub_admit",
				}
				return lines, st
			},
		},
	}
}

func buildSelectorRPCExhaustiveShard(alphabet []selRPCExAction, depth, totalShards, shard int) ([]selRPCScenario, string) {
	var scenarios []selRPCScenario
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
			st := selRPCExState{}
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
			scenarios = append(scenarios, selRPCScenario{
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

// TestBendSelectorRPCExhaustive runs Step 6 sharded exhaustive sequence comparison
// up to BEND_DEPTH across BEND_SHARDS shards, emitting the exact summary line
// validated by test/bend/summary.py. Returns cleanly without skipping when
// BEND_DEPTH is unset or 0.
func TestBendSelectorRPCExhaustive(t *testing.T) {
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

	alphabet := selRPCExhaustiveAlphabet()
	scenarios, namesDigest := buildSelectorRPCExhaustiveShard(alphabet, depth, totalShards, shard)
	steps, diff := runSelectorRPCScenarios(t, runner, scenarios)

	fmt.Printf("exhaustive: test=%s shard=%d/%d depth=%d steps=%d compared=%d names=%s different=%d\n",
		t.Name(), shard, totalShards, depth, steps, len(scenarios), namesDigest, diff)
}
