//go:build bendrules

package bend_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/storage/pebble"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

const (
	storageTraceRelPath      = "test/bend/storage_overlay/trace.bend"
	storageDefaultRandomSeed = int64(20260402)
	maxStorageBatchLines     = 450
)

// -----------------------------------------------------------------------------
// Bijective encoding helpers between Bend Nat keys/values/addrs and Go bytes
// -----------------------------------------------------------------------------

func storageModelKey(k uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], k)
	return b[:]
}

func decodeStorageModelKey(b []byte) (uint64, error) {
	if len(b) != 8 {
		return 0, fmt.Errorf("invalid model key len %d", len(b))
	}
	return binary.BigEndian.Uint64(b), nil
}

func storageModelVal(v uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], v)
	return b[:]
}

func decodeStorageModelVal(b []byte) (uint64, error) {
	if len(b) != 8 {
		return 0, fmt.Errorf("invalid model val len %d", len(b))
	}
	return binary.BigEndian.Uint64(b), nil
}

func storageModelAddr(a uint64) types.Address {
	var addr types.Address
	addr[0] = 0x00
	binary.BigEndian.PutUint64(addr[12:20], a)
	return addr
}

func storageModelHash(seed uint64) types.Hash {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], seed)
	return types.NewHash(buf[:])
}

func showMaybeU64(val uint64, ok bool) string {
	if !ok {
		return "None"
	}
	return fmt.Sprintf("Some=%d", val)
}

// showGoPatch formats a *storage.Patch in exact trace.bend format ("-" or
// "P:k:v,D:k,...") preserving the exact order emitted by p.Entries() so any
// sorting fault in FlatOverlay.Changes() surfaces immediately as bend-diff.
func showGoPatch(p *storage.Patch) (string, error) {
	entries := p.Entries()
	if len(entries) == 0 {
		return "-", nil
	}
	parts := make([]string, 0, len(entries))
	for _, e := range entries {
		k, err := decodeStorageModelKey(e.Key)
		if err != nil {
			return "", err
		}
		if e.Deleted {
			parts = append(parts, fmt.Sprintf("D:%d", k))
		} else {
			v, err := decodeStorageModelVal(e.Value)
			if err != nil {
				return "", err
			}
			parts = append(parts, fmt.Sprintf("P:%d:%d", k, v))
		}
	}
	return strings.Join(parts, ","), nil
}

func parseKVCSVToMap(s string) ([][2]uint64, error) {
	if s == "" || s == "-" {
		return nil, nil
	}
	items := strings.Split(s, ",")
	out := make([][2]uint64, 0, len(items))
	for _, it := range items {
		parts := strings.Split(it, ":")
		if len(parts) != 2 {
			return nil, fmt.Errorf("bad kv item %q", it)
		}
		k, err := strconv.ParseUint(parts[0], 10, 64)
		if err != nil {
			return nil, err
		}
		v, err := strconv.ParseUint(parts[1], 10, 64)
		if err != nil {
			return nil, err
		}
		out = append(out, [2]uint64{k, v})
	}
	return out, nil
}

func parsePatchCSVToGo(s string) (*storage.Patch, error) {
	p := storage.NewPatch()
	if s == "" || s == "-" {
		return p, nil
	}
	for _, it := range strings.Split(s, ",") {
		parts := strings.Split(it, ":")
		if len(parts) < 2 {
			return nil, fmt.Errorf("bad patch item %q", it)
		}
		switch parts[0] {
		case "P":
			if len(parts) != 3 {
				return nil, fmt.Errorf("bad put item %q", it)
			}
			k, err := strconv.ParseUint(parts[1], 10, 64)
			if err != nil {
				return nil, err
			}
			v, err := strconv.ParseUint(parts[2], 10, 64)
			if err != nil {
				return nil, err
			}
			p.Put(storageModelKey(k), storageModelVal(v))
		case "D":
			if len(parts) != 2 {
				return nil, fmt.Errorf("bad del item %q", it)
			}
			k, err := strconv.ParseUint(parts[1], 10, 64)
			if err != nil {
				return nil, err
			}
			p.Delete(storageModelKey(k))
		default:
			return nil, fmt.Errorf("unknown patch tag %q", parts[0])
		}
	}
	return p, nil
}

func parseBatchCSVToGo(s string) ([]*storage.Patch, error) {
	if s == "" || s == "EMPTY" {
		return nil, nil
	}
	items := strings.Split(s, ";")
	out := make([]*storage.Patch, 0, len(items))
	for _, it := range items {
		p, err := parsePatchCSVToGo(it)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// -----------------------------------------------------------------------------
// Stateful Go Node State Machine Driving Real storage & cache Implementations
// -----------------------------------------------------------------------------

type storageNodeState struct {
	usePebble bool
	shared    *pebble.SharedCache

	ovBase *storage.MemEngine
	ovHot  *storage.HotStateCache
	ov     *storage.FlatOverlay

	vsPebble *pebble.DB
	vsEng    storage.KVEngine
	vsHot    *storage.HotStateCache
	vs       *storage.VersionedStore
	vsSeq    uint64

	ccPebble *pebble.DB
	ccEng    storage.KVEngine
	cc       *cache.ChainCache
	ccSeq    uint64
}

func newStorageNodeState(usePebble bool) (*storageNodeState, error) {
	st := &storageNodeState{usePebble: usePebble}
	if usePebble {
		st.shared = pebble.NewSharedCache(8 << 20)
	}
	if err := st.resetAll(); err != nil {
		st.closeAll()
		return nil, err
	}
	return st, nil
}

func (st *storageNodeState) closeOverlay() {
	if st.ovBase != nil {
		_ = st.ovBase.Close()
		st.ovBase = nil
	}
	st.ovHot = nil
	st.ov = nil
}

func (st *storageNodeState) closeVS() {
	if st.vs != nil {
		_ = st.vs.Close()
		st.vs = nil
	}
	if st.vsPebble != nil {
		_ = st.vsPebble.Close()
		st.vsPebble = nil
		st.vsEng = nil
	} else if st.vsEng != nil {
		_ = st.vsEng.Close()
		st.vsEng = nil
	}
	st.vsHot = nil
}

func (st *storageNodeState) closeCC() {
	if st.cc != nil {
		_ = st.cc.Close()
		st.cc = nil
	}
	if st.ccPebble != nil {
		_ = st.ccPebble.Close()
		st.ccPebble = nil
		st.ccEng = nil
	} else if st.ccEng != nil {
		_ = st.ccEng.Close()
		st.ccEng = nil
	}
}

func (st *storageNodeState) closeAll() {
	st.closeOverlay()
	st.closeVS()
	st.closeCC()
	if st.shared != nil {
		st.shared.Unref()
		st.shared = nil
	}
}

func (st *storageNodeState) resetOverlay(baseCSV, hotCSV string) error {
	st.closeOverlay()
	basePairs, err := parseKVCSVToMap(baseCSV)
	if err != nil {
		return err
	}
	hotPairs, err := parseKVCSVToMap(hotCSV)
	if err != nil {
		return err
	}

	eng := storage.NewMemEngine()
	if len(basePairs) > 0 {
		b := eng.NewBatch()
		for _, kv := range basePairs {
			if err := b.Set(storageModelKey(kv[0]), storageModelVal(kv[1])); err != nil {
				_ = b.Close()
				_ = eng.Close()
				return err
			}
		}
		if err := b.Commit(false); err != nil {
			_ = b.Close()
			_ = eng.Close()
			return err
		}
		_ = b.Close()
	}

	hot := storage.NewHotStateCache(256 << 10)
	for _, kv := range hotPairs {
		hot.Put(storageModelKey(kv[0]), storageModelVal(kv[1]))
	}

	st.ovBase = eng
	st.ovHot = hot
	st.ov = storage.NewFlatOverlay(eng, hot, nil)
	return nil
}

func (st *storageNodeState) resetVS() error {
	st.closeVS()
	var eng storage.KVEngine
	if st.usePebble {
		cfg := pebble.DefaultConfig(st.shared)
		cfg.MemTableSize = 4 << 20
		db, err := pebble.OpenMemory(cfg)
		if err != nil {
			return fmt.Errorf("pebble.OpenMemory(vs): %w", err)
		}
		st.vsPebble = db
		eng = db.AsKVEngine()
	} else {
		eng = storage.NewMemEngine()
	}
	hot := storage.NewHotStateCache(256 << 10)
	opts := storage.DefaultVersionedOptions()
	opts.HotCache = hot
	vs, err := storage.NewVersionedStore(eng, opts)
	if err != nil {
		if st.vsPebble != nil {
			_ = st.vsPebble.Close()
			st.vsPebble = nil
		} else {
			_ = eng.Close()
		}
		return err
	}
	st.vsEng = eng
	st.vsHot = hot
	st.vs = vs
	return nil
}

func (st *storageNodeState) resetCC() error {
	st.closeCC()
	var eng storage.KVEngine
	if st.usePebble {
		cfg := pebble.DefaultConfig(st.shared)
		cfg.MemTableSize = 4 << 20
		db, err := pebble.OpenMemory(cfg)
		if err != nil {
			return fmt.Errorf("pebble.OpenMemory(cc): %w", err)
		}
		st.ccPebble = db
		eng = db.AsKVEngine()
	} else {
		eng = storage.NewMemEngine()
	}
	cc, err := cache.NewChainCache(eng)
	if err != nil {
		if st.ccPebble != nil {
			_ = st.ccPebble.Close()
			st.ccPebble = nil
		} else {
			_ = eng.Close()
		}
		return err
	}
	st.ccEng = eng
	st.cc = cc
	return nil
}

func (st *storageNodeState) resetAll() error {
	if err := st.resetOverlay("-", "-"); err != nil {
		return err
	}
	if err := st.resetVS(); err != nil {
		return err
	}
	return st.resetCC()
}

// computeReadOnlyRollback exercises real VersionedStore.Add rollback computation
// on an isolated MemEngine seeded with st.vs's current frontier snapshot so
// vs_rollback leaves st.vs untouched.
func (st *storageNodeState) computeReadOnlyRollback(p *storage.Patch) (*storage.Patch, error) {
	view := st.vs.AcquireView()
	if view == nil {
		return nil, storage.ErrClosed
	}
	defer view.Release()

	tmpEng := storage.NewMemEngine()
	defer tmpEng.Close()
	tmpVS, err := storage.NewVersionedStore(tmpEng, storage.DefaultVersionedOptions())
	if err != nil {
		return nil, err
	}
	defer tmpVS.Close()

	seed := storage.NewPatch()
	it, err := view.NewIter(nil, nil)
	if err != nil {
		return nil, err
	}
	for ok := it.First(); ok; ok = it.Next() {
		seed.Put(it.Key(), it.Value())
	}
	iterErr := it.Error()
	closeErr := it.Close()
	if iterErr != nil {
		return nil, iterErr
	}
	if closeErr != nil {
		return nil, closeErr
	}

	if err := tmpVS.Add(1, storageModelHash(1), seed); err != nil {
		return nil, err
	}
	if err := tmpVS.Add(2, storageModelHash(2), p); err != nil {
		return nil, err
	}
	return tmpVS.GetRollbackPatch(2)
}

func (st *storageNodeState) advanceCCTo(targetHeight uint64, nomPatch *storage.Patch) error {
	cur := st.cc.Height()
	if targetHeight <= cur {
		return fmt.Errorf("ChainCache command height %d <= current height %d (must be strictly increasing)", targetHeight, cur)
	}
	for h := cur + 1; h < targetHeight; h++ {
		st.ccSeq++
		if err := st.cc.Add(h, storageModelHash(st.ccSeq), nil); err != nil {
			return err
		}
	}
	st.ccSeq++
	return st.cc.Add(targetHeight, storageModelHash(st.ccSeq), nomPatch)
}

// hasCCEntryAt checks physical presence of [0x55] || BeneficiaryQsrKey(addr, h)
// in st.ccEng (matching model.bend's cache_has_entry).
func (st *storageNodeState) hasCCEntryAt(addr types.Address, h uint64) (bool, error) {
	key := cache.BeneficiaryQsrKey(addr, h)
	var physBuf [64]byte
	phys := storage.AppendPrefixedKey(physBuf[:0], []byte{storage.PrefixFrontier}, key[:])
	_, closer, err := st.ccEng.Get(phys)
	if err != nil {
		if closer != nil {
			_ = closer.Close()
		}
		if errors.Is(err, storage.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if err := closer.Close(); err != nil {
		return false, err
	}
	return true, nil
}

// hasCCEntryLE checks whether any physical entry <= target exists for addr
// under [0x55] || BeneficiaryQsrPrefix(addr) so cc_find distinguishes Zero
// (present empty-slice marker) from None (no entry <= target).
func (st *storageNodeState) hasCCEntryLE(addr types.Address, target uint64) (bool, error) {
	pref := cache.BeneficiaryQsrPrefix(addr)
	lower := storage.AppendPrefixedKey(nil, []byte{storage.PrefixFrontier}, pref[:])
	upper := storage.PrefixUpperBound(lower)
	it, err := st.ccEng.NewIter(lower, upper)
	if err != nil {
		return false, err
	}
	defer it.Close()

	wantLen := 1 + len(pref) + 8
	for ok := it.First(); ok; ok = it.Next() {
		k := it.Key()
		if len(k) != wantLen {
			continue
		}
		h := binary.BigEndian.Uint64(k[1+len(pref):])
		if h <= target {
			return true, nil
		}
		break
	}
	return false, it.Error()
}

// finalityBoundCheck reports a violation of the Law 19 invariant
// FinalizedHeight() <= Height(): a finalized height must always be committed,
// so HashAtHeight must resolve it.
func (st *storageNodeState) finalityBoundCheck(op string) string {
	fin, height := st.vs.FinalizedHeight(), st.vs.Height()
	if fin > height {
		return fmt.Sprintf("after %s FinalizedHeight=%d above Height=%d", op, fin, height)
	}
	if _, err := st.vs.HashAtHeight(fin); err != nil {
		return fmt.Sprintf("after %s HashAtHeight(FinalizedHeight=%d): %v", op, fin, err)
	}
	return ""
}

// evalLine executes one storage_overlay/trace.bend command against the real Go
// implementations and returns (traceLine, checkErr, unreadableErr).
func (st *storageNodeState) evalLine(line string) (string, string, string) {
	toks := strings.Fields(line)
	if len(toks) == 0 {
		return "", "", "empty command line"
	}
	cmd, args := toks[0], toks[1:]

	switch cmd {
	case "reset_all":
		if err := st.resetAll(); err != nil {
			return "", "", fmt.Sprintf("reset_all: %v", err)
		}
		return "reset_all ok", "", ""

	case "ov_reset_all":
		if err := st.resetOverlay("-", "-"); err != nil {
			return "", "", fmt.Sprintf("ov_reset_all: %v", err)
		}
		return "ov_reset_all ok", "", ""

	case "ov_init":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("ov_init bad args: %v", args)
		}
		if err := st.resetOverlay(args[0], args[1]); err != nil {
			return "", "", fmt.Sprintf("ov_init: %v", err)
		}
		return "ov_init ok", "", ""

	case "ov_put":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("ov_put bad args: %v", args)
		}
		k, err1 := strconv.ParseUint(args[0], 10, 64)
		v, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("ov_put parse error: %v / %v", err1, err2)
		}
		st.ov.Put(storageModelKey(k), storageModelVal(v))
		return "ov_put ok", "", ""

	case "ov_del":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("ov_del bad args: %v", args)
		}
		k, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("ov_del parse error: %v", err)
		}
		st.ov.Delete(storageModelKey(k))
		return "ov_del ok", "", ""

	case "ov_save":
		st.ov.Save()
		return "ov_save ok", "", ""

	case "ov_reset":
		st.ov.Reset()
		return "ov_reset ok", "", ""

	case "ov_done":
		st.ov.Done()
		return "ov_done ok", "", ""

	case "ov_get":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("ov_get bad args: %v", args)
		}
		k, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("ov_get parse error: %v", err)
		}
		raw, ok, err := st.ov.Get(storageModelKey(k))
		if err != nil {
			return "", "", fmt.Sprintf("ov.Get(%d): %v", k, err)
		}
		if !ok {
			return "ov_get None", "", ""
		}
		v, err := decodeStorageModelVal(raw)
		if err != nil {
			return "", "", fmt.Sprintf("ov_get decode: %v", err)
		}
		return fmt.Sprintf("ov_get Some=%d", v), "", ""

	case "ov_changes":
		p := st.ov.Changes()
		s, err := showGoPatch(p)
		if err != nil {
			return "", "", fmt.Sprintf("ov_changes format: %v", err)
		}
		var checkErr string
		entries := p.Entries()
		for i := 1; i < len(entries); i++ {
			if bytes.Compare(entries[i-1].Key, entries[i].Key) >= 0 {
				checkErr = fmt.Sprintf("FlatOverlay.Changes() emitted unsorted keys at index %d", i)
				break
			}
		}
		return "ov_changes " + s, checkErr, ""

	case "ov_ab_changes":
		p := st.ov.ChangesExcluding(storageModelKey(0), storageModelKey(1), storageModelKey(2))
		s, err := showGoPatch(p)
		if err != nil {
			return "", "", fmt.Sprintf("ov_ab_changes format: %v", err)
		}
		return "ov_ab_changes " + s, "", ""

	case "ov_mom_changes":
		p := st.ov.ChangesExcluding(storageModelKey(0), storageModelKey(1), storageModelKey(2))
		s, err := showGoPatch(p)
		if err != nil {
			return "", "", fmt.Sprintf("ov_mom_changes format: %v", err)
		}
		return "ov_mom_changes " + s, "", ""

	case "vs_reset":
		if err := st.resetVS(); err != nil {
			return "", "", fmt.Sprintf("vs_reset: %v", err)
		}
		return "vs_reset ok", "", ""

	case "vs_add":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("vs_add bad args: %v", args)
		}
		p, err := parsePatchCSVToGo(args[0])
		if err != nil {
			return "", "", fmt.Sprintf("vs_add parse: %v", err)
		}
		nextH := st.vs.Height() + 1
		st.vsSeq++
		if err := st.vs.Add(nextH, storageModelHash(st.vsSeq), p); err != nil {
			return "", "", fmt.Sprintf("vs.Add(%d): %v", nextH, err)
		}
		return fmt.Sprintf("vs_add h=%d", st.vs.Height()), "", ""

	case "vs_add_ov":
		p := st.ov.Changes()
		nextH := st.vs.Height() + 1
		st.vsSeq++
		if err := st.vs.Add(nextH, storageModelHash(st.vsSeq), p); err != nil {
			return "", "", fmt.Sprintf("vs.Add(ov, %d): %v", nextH, err)
		}
		return fmt.Sprintf("vs_add_ov h=%d", st.vs.Height()), "", ""

	case "vs_batch_add":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("vs_batch_add bad args: %v", args)
		}
		patches, err := parseBatchCSVToGo(args[0])
		if err != nil {
			return "", "", fmt.Sprintf("vs_batch_add parse: %v", err)
		}
		bc, err := st.vs.NewBatchCommitter()
		if err != nil {
			return "", "", fmt.Sprintf("NewBatchCommitter: %v", err)
		}
		curH := st.vs.Height()
		for _, p := range patches {
			curH++
			st.vsSeq++
			if err := bc.Stage(curH, storageModelHash(st.vsSeq), p); err != nil {
				bc.Abort()
				return "", "", fmt.Sprintf("bc.Stage(%d): %v", curH, err)
			}
		}
		if err := bc.Commit(); err != nil {
			return "", "", fmt.Sprintf("bc.Commit: %v", err)
		}
		return fmt.Sprintf("vs_batch_add h=%d", st.vs.Height()), "", ""

	case "vs_pop":
		oldH := st.vs.Height()
		fin := st.vs.FinalizedHeight()
		err := st.vs.Pop()
		var checkErr string
		if oldH == 0 {
			if !errors.Is(err, storage.ErrEmptyStore) {
				checkErr = fmt.Sprintf("Pop on empty store returned %v, want ErrEmptyStore", err)
			}
		} else if oldH <= fin {
			if !errors.Is(err, storage.ErrBelowFinalizedHeight) {
				checkErr = fmt.Sprintf("Pop at h=%d <= fin=%d returned %v, want ErrBelowFinalizedHeight", oldH, fin, err)
			}
		} else if err != nil {
			return "", "", fmt.Sprintf("vs.Pop(%d): %v", oldH, err)
		}
		if checkErr == "" {
			checkErr = st.finalityBoundCheck("vs_pop")
		}
		return fmt.Sprintf("vs_pop h=%d", st.vs.Height()), checkErr, ""

	case "vs_pop_n":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("vs_pop_n bad args: %v", args)
		}
		n, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("vs_pop_n parse: %v", err)
		}
		for i := uint64(0); i < n; i++ {
			err := st.vs.Pop()
			if errors.Is(err, storage.ErrEmptyStore) || errors.Is(err, storage.ErrBelowFinalizedHeight) {
				break
			}
			if err != nil {
				return "", "", fmt.Sprintf("vs_pop_n step %d: %v", i, err)
			}
		}
		return fmt.Sprintf("vs_pop_n h=%d", st.vs.Height()), st.finalityBoundCheck("vs_pop_n"), ""

	case "vs_fin":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("vs_fin bad args: %v", args)
		}
		h, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("vs_fin parse: %v", err)
		}
		// Law 19 / LUP-210: the watermark advances to h iff fin < h <= height,
		// and otherwise stays put; it never exceeds the committed height.
		oldFin, height := st.vs.FinalizedHeight(), st.vs.Height()
		st.vs.SetFinalizedHeight(h)
		fin := st.vs.FinalizedHeight()
		want := oldFin
		if oldFin < h && h <= height {
			want = h
		}
		checkErr := ""
		if fin != want {
			checkErr = fmt.Sprintf("SetFinalizedHeight(%d) at height=%d fin=%d left fin=%d, want %d (advance iff fin < h <= height)",
				h, height, oldFin, fin, want)
		} else {
			checkErr = st.finalityBoundCheck("vs_fin")
		}
		return fmt.Sprintf("vs_fin fin=%d", fin), checkErr, ""

	case "vs_get":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("vs_get bad args: %v", args)
		}
		k, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("vs_get parse: %v", err)
		}
		view := st.vs.AcquireView()
		if view == nil {
			return "", "", "vs.AcquireView returned nil"
		}
		frRaw, frOK, err := view.GetBytes(storageModelKey(k))
		view.Release()
		if err != nil {
			return "", "", fmt.Sprintf("view.GetBytes(%d): %v", k, err)
		}
		var frVal uint64
		if frOK {
			frVal, err = decodeStorageModelVal(frRaw)
			if err != nil {
				return "", "", fmt.Sprintf("vs_get decode frontier: %v", err)
			}
		}
		hotRaw, hotOK := st.vsHot.Get(storageModelKey(k))
		var hotVal uint64
		if hotOK {
			hotVal, err = decodeStorageModelVal(hotRaw)
			if err != nil {
				return "", "", fmt.Sprintf("vs_get decode hot: %v", err)
			}
		}
		var checkErr string
		if frOK != hotOK || (frOK && frVal != hotVal) {
			checkErr = fmt.Sprintf("vs_get(%d) frontier=(%d,%v) disagrees with hot=(%d,%v)", k, frVal, frOK, hotVal, hotOK)
		}
		return fmt.Sprintf("vs_get fr=%s hot=%s", showMaybeU64(frVal, frOK), showMaybeU64(hotVal, hotOK)), checkErr, ""

	case "vs_has_patch":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("vs_has_patch bad args: %v", args)
		}
		h, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", "", fmt.Sprintf("vs_has_patch parse: %v", err)
		}
		has := false
		if h > 0 {
			if _, errF := st.vs.GetForwardPatch(h); errF == nil {
				has = true
			} else if !errors.Is(errF, storage.ErrNotFound) {
				return "", "", fmt.Sprintf("GetForwardPatch(%d): %v", h, errF)
			}
			if !has {
				if _, errR := st.vs.GetRollbackPatch(h); errR == nil {
					has = true
				} else if !errors.Is(errR, storage.ErrNotFound) {
					return "", "", fmt.Sprintf("GetRollbackPatch(%d): %v", h, errR)
				}
			}
		}
		return "vs_has_patch " + bendBool(has), "", ""

	case "vs_height":
		return fmt.Sprintf("vs_height %d", st.vs.Height()), "", ""

	case "vs_rollback":
		if len(args) != 1 {
			return "", "", fmt.Sprintf("vs_rollback bad args: %v", args)
		}
		p, err := parsePatchCSVToGo(args[0])
		if err != nil {
			return "", "", fmt.Sprintf("vs_rollback parse: %v", err)
		}
		rb, err := st.computeReadOnlyRollback(p)
		if err != nil {
			return "", "", fmt.Sprintf("computeReadOnlyRollback: %v", err)
		}
		s, err := showGoPatch(rb)
		if err != nil {
			return "", "", fmt.Sprintf("vs_rollback format: %v", err)
		}
		return "vs_rollback " + s, "", ""

	case "cc_reset":
		if err := st.resetCC(); err != nil {
			return "", "", fmt.Sprintf("cc_reset: %v", err)
		}
		return "cc_reset ok", "", ""

	case "cc_put":
		if len(args) != 3 {
			return "", "", fmt.Sprintf("cc_put bad args: %v", args)
		}
		a, err1 := strconv.ParseUint(args[0], 10, 64)
		h, err2 := strconv.ParseUint(args[1], 10, 64)
		v, err3 := strconv.ParseUint(args[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || v == 0 {
			return "", "", fmt.Sprintf("cc_put invalid args: %v", args)
		}
		addr := storageModelAddr(a)
		nomKey := cache.NomBeneficiaryQsrKey(addr)
		val32 := common.FromUint64(v).ToBytes32()
		nomPatch := storage.NewPatch()
		nomPatch.Put(nomKey[:], val32[:])
		if err := st.advanceCCTo(h, nomPatch); err != nil {
			return "", "", fmt.Sprintf("cc_put(%d, %d, %d): %v", a, h, v, err)
		}
		return "cc_put ok", "", ""

	case "cc_del":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("cc_del bad args: %v", args)
		}
		a, err1 := strconv.ParseUint(args[0], 10, 64)
		h, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("cc_del invalid args: %v", args)
		}
		addr := storageModelAddr(a)
		nomKey := cache.NomBeneficiaryQsrKey(addr)
		nomPatch := storage.NewPatch()
		nomPatch.Delete(nomKey[:])
		if err := st.advanceCCTo(h, nomPatch); err != nil {
			return "", "", fmt.Sprintf("cc_del(%d, %d): %v", a, h, err)
		}
		return "cc_del ok", "", ""

	case "cc_prune":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("cc_prune bad args: %v", args)
		}
		a, err1 := strconv.ParseUint(args[0], 10, 64)
		ack, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("cc_prune invalid args: %v", args)
		}
		if err := st.cc.PruneAccountCache(storageModelAddr(a), ack); err != nil {
			return "", "", fmt.Sprintf("PruneAccountCache(%d, %d): %v", a, ack, err)
		}
		return "cc_prune ok", "", ""

	case "cc_find":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("cc_find bad args: %v", args)
		}
		a, err1 := strconv.ParseUint(args[0], 10, 64)
		target, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("cc_find invalid args: %v", args)
		}
		addr := storageModelAddr(a)
		qsr, err := st.cc.GetBeneficiaryFusedQsr(addr, target)
		if err != nil {
			return "", "", fmt.Sprintf("GetBeneficiaryFusedQsr(%d, %d): %v", a, target, err)
		}
		if !qsr.IsZero() {
			return "cc_find Val=" + qsr.String(), "", ""
		}
		hasLE, err := st.hasCCEntryLE(addr, target)
		if err != nil {
			return "", "", fmt.Sprintf("hasCCEntryLE(%d, %d): %v", a, target, err)
		}
		if hasLE {
			return "cc_find Zero", "", ""
		}
		return "cc_find None", "", ""

	case "cc_has":
		if len(args) != 2 {
			return "", "", fmt.Sprintf("cc_has bad args: %v", args)
		}
		a, err1 := strconv.ParseUint(args[0], 10, 64)
		h, err2 := strconv.ParseUint(args[1], 10, 64)
		if err1 != nil || err2 != nil {
			return "", "", fmt.Sprintf("cc_has invalid args: %v", args)
		}
		has, err := st.hasCCEntryAt(storageModelAddr(a), h)
		if err != nil {
			return "", "", fmt.Sprintf("hasCCEntryAt(%d, %d): %v", a, h, err)
		}
		return "cc_has " + bendBool(has), "", ""

	default:
		return "", "", fmt.Sprintf("unknown storage_overlay command %q", cmd)
	}
}

// -----------------------------------------------------------------------------
// Batched storage_overlay/trace.bend Runner (splits strictly on scenario bounds)
// -----------------------------------------------------------------------------

type storageScenario struct {
	name      string
	usePebble bool
	lines     []string // executed sequentially starting from clean reset_all
}

func runStorageTraceChunk(runner *bendRunner, cmdLines []string) ([]string, error) {
	tmpDir, err := os.MkdirTemp("", "go-zenon-bend-storage-*")
	if err != nil {
		return nil, fmt.Errorf("mkdirtemp: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	if err := os.Chmod(tmpDir, 0o755); err != nil {
		return nil, fmt.Errorf("chmod temp dir: %w", err)
	}

	cmdPath := filepath.Join(tmpDir, "cmds.txt")
	payload := strings.Join(cmdLines, "\n") + "\n"
	if err := os.WriteFile(cmdPath, []byte(payload), 0o644); err != nil {
		return nil, fmt.Errorf("write commands file: %w", err)
	}

	var cmd *exec.Cmd
	if runner.mode == "native" {
		cmd = exec.Command(runner.bendBin, storageTraceRelPath, "file", cmdPath)
		cmd.Dir = runner.repoRoot
		cmd.Env = append(os.Environ(), "BEND_NO_TELEMETRY=1")
	} else {
		cmd = exec.Command(
			"docker", "run", "--rm", "--network", "none",
			"-v", runner.repoRoot+":/work:ro",
			"-v", tmpDir+":/bendio:ro",
			runner.image,
			storageTraceRelPath, "file", "/bendio/cmds.txt",
		)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("bend storage_overlay trace failed (%v): stderr=%q", err, strings.TrimSpace(stderr.String()))
	}

	rawLines := strings.Split(stdout.String(), "\n")
	lines := make([]string, 0, len(cmdLines))
	for _, ln := range rawLines {
		cleaned := strings.TrimSpace(strings.TrimRight(ln, "\r"))
		if cleaned != "" {
			lines = append(lines, cleaned)
		}
	}
	if len(lines) != len(cmdLines) {
		return nil, fmt.Errorf("storage_overlay trace line count mismatch: got %d, want %d (stderr=%q)",
			len(lines), len(cmdLines), strings.TrimSpace(stderr.String()))
	}
	return lines, nil
}

func runStorageScenarios(t *testing.T, runner *bendRunner, scenarios []storageScenario) (totalSteps int, different int) {
	t.Helper()

	memState, err := newStorageNodeState(false)
	if err != nil {
		emitUnreadable(t, "setup-mem", err.Error())
		return 0, len(scenarios)
	}
	defer memState.closeAll()

	var pebbleState *storageNodeState
	defer func() {
		if pebbleState != nil {
			pebbleState.closeAll()
		}
	}()

	// Pack complete scenarios (each prefixed with reset_all) into chunks so
	// Bend's stateful trace is never split mid-scenario.
	idx := 0
	for idx < len(scenarios) {
		var chunkScenarios []storageScenario
		var chunkLines []string
		for idx < len(scenarios) {
			sc := scenarios[idx]
			needed := 1 + len(sc.lines)
			if len(chunkScenarios) > 0 && len(chunkLines)+needed > maxStorageBatchLines {
				break
			}
			chunkScenarios = append(chunkScenarios, sc)
			chunkLines = append(chunkLines, "reset_all")
			chunkLines = append(chunkLines, sc.lines...)
			idx++
		}

		modelLines, err := runStorageTraceChunk(runner, chunkLines)
		if err != nil {
			emitUnreadable(t, chunkScenarios[0].name, err.Error())
			different += len(chunkScenarios)
			totalSteps += len(chunkLines)
			continue
		}

		cursor := 0
		for _, sc := range chunkScenarios {
			state := memState
			if sc.usePebble {
				if pebbleState == nil {
					pebbleState, err = newStorageNodeState(true)
					if err != nil {
						emitUnreadable(t, sc.name, err.Error())
						different++
						cursor += 1 + len(sc.lines)
						continue
					}
				}
				state = pebbleState
			}

			scLines := make([]string, 0, 1+len(sc.lines))
			scLines = append(scLines, "reset_all")
			scLines = append(scLines, sc.lines...)

			scDiff := false
			for stepIdx, cmdLine := range scLines {
				modelLine := modelLines[cursor]
				cursor++
				totalSteps++

				nodeLine, checkErr, unreadableErr := state.evalLine(cmdLine)
				if unreadableErr != "" {
					emitUnreadable(t, sc.name, unreadableErr)
					scDiff = true
					continue
				}
				if strings.HasPrefix(modelLine, "err ") {
					emitUnreadable(t, sc.name, fmt.Sprintf("model returned error %q for %q", modelLine, cmdLine))
					scDiff = true
					continue
				}
				if nodeLine != modelLine {
					emitDiff(t, sc.name, nodeLine, modelLine)
					scDiff = true
				}
				if checkErr != "" {
					emitCheck(t, sc.name, stepIdx, checkErr)
					scDiff = true
				}
			}
			if scDiff {
				different++
			}
		}
	}
	return totalSteps, different
}

// -----------------------------------------------------------------------------
// Written Scenarios (covering all 24 laws, all 5 Go -overlay faults, & Pebble)
// -----------------------------------------------------------------------------

func writtenStorageOverlayScenarios() []storageScenario {
	return []storageScenario{
		// Fault #1 target: FlatOverlay.Get MUST honor Deleted tombstones over hot & base.
		{
			name: "overlay-delete-hides-base-and-hot",
			lines: []string{
				"ov_init 10:100,11:200 10:100",
				"ov_get 10",
				"ov_get 11",
				"ov_del 10",
				"ov_del 11",
				"ov_get 10",
				"ov_get 11",
				"ov_put 10 300",
				"ov_get 10",
				"ov_changes",
			},
		},
		// Fault #2 target: FlatOverlay.Reset MUST rewind only to checkpoint (not 0),
		// preserving pre-Save writes (e.g. SequencerPopFront), and Reset without Save is a no-op.
		{
			name: "overlay-save-reset-preserves-pre-save",
			lines: []string{
				"ov_init 10:100 10:100",
				"ov_put 6 55",
				"ov_reset",
				"ov_get 6",
				"ov_save",
				"ov_put 6 99",
				"ov_put 7 77",
				"ov_del 10",
				"ov_save",
				"ov_put 8 88",
				"ov_done",
				"ov_reset",
				"ov_get 6",
				"ov_get 7",
				"ov_get 8",
				"ov_get 10",
				"ov_save",
				"ov_put 9 91",
				"ov_done",
				"ov_reset",
				"ov_get 9",
				"ov_changes",
			},
		},
		// Fault #3 target: FlatOverlay.Changes() MUST sort canonically ascending across
		// >= 12 distinct keys inserted out-of-order (making accidental map order < 1e-9).
		{
			name: "overlay-changes-canonical-sort-12keys",
			lines: []string{
				"ov_put 20 200",
				"ov_put 3 30",
				"ov_put 17 170",
				"ov_put 1 10",
				"ov_put 14 140",
				"ov_put 9 90",
				"ov_put 2 20",
				"ov_put 11 110",
				"ov_put 6 60",
				"ov_put 19 190",
				"ov_put 4 40",
				"ov_put 13 130",
				"ov_put 9 95", // overwrite dedup
				"ov_del 14",   // delete dedup
				"ov_changes",
			},
		},
		{
			name: "overlay-changes-canonical-sort-16keys",
			lines: []string{
				"ov_put 31 1",
				"ov_put 15 2",
				"ov_put 24 3",
				"ov_put 7 4",
				"ov_put 29 5",
				"ov_put 12 6",
				"ov_put 18 7",
				"ov_put 5 8",
				"ov_put 22 9",
				"ov_put 10 10",
				"ov_put 27 11",
				"ov_put 8 12",
				"ov_put 25 13",
				"ov_put 16 14",
				"ov_put 21 15",
				"ov_put 6 16",
				"ov_changes",
			},
		},
		// SetFrontier exclusion boundaries (account block vs momentum ChangesHash).
		{
			name: "overlay-set-frontier-boundaries",
			lines: []string{
				"ov_put 0 1",
				"ov_put 1 2",
				"ov_put 2 3",
				"ov_put 3 4",
				"ov_put 4 5",
				"ov_put 5 6",
				"ov_put 6 70",
				"ov_del 7",
				"ov_changes",
				"ov_ab_changes",
				"ov_mom_changes",
			},
		},
		// VersionedStore: RollbackPatch left-inverse across Put/Overwrite/Delete/Nonexistent,
		// Pop cleans [0x66]/[0x77], HotStateCache coherence after Pop, FinalityWatermark.
		{
			name: "vs-add-rollback-pop-hotcache-finality",
			lines: []string{
				"vs_add P:10:100,P:11:110",
				"vs_rollback P:10:200,D:11,D:12,P:13:130",
				"vs_add P:10:200,D:11,D:12,P:13:130",
				"vs_get 10",
				"vs_get 11",
				"vs_get 12",
				"vs_get 13",
				"vs_has_patch 2",
				"vs_pop",
				"vs_height",
				"vs_has_patch 2",
				"vs_has_patch 1",
				"vs_get 10",
				"vs_get 11",
				"vs_get 12",
				"vs_get 13",
				"vs_fin 1",
				"vs_pop",
				"vs_height",
				"vs_get 10",
			},
		},
		// VersionedStore: BatchCommitter coalesced multi-height commit & PopN.
		{
			name: "vs-batch-committer-and-pop-n",
			lines: []string{
				"vs_batch_add P:6:10,P:7:20;P:6:30,D:7,P:8:40;D:6,P:9:50",
				"vs_height",
				"vs_get 6",
				"vs_get 7",
				"vs_get 8",
				"vs_get 9",
				"vs_has_patch 3",
				"vs_pop_n 2",
				"vs_height",
				"vs_has_patch 2",
				"vs_has_patch 3",
				"vs_has_patch 1",
				"vs_get 6",
				"vs_get 7",
				"vs_get 8",
				"vs_get 9",
			},
		},
		// Law 19 / LUP-210: the FinalityWatermark only advances to a committed
		// height. A stale advance computed before a rollback (above the
		// rolled-back height) is ignored rather than finalizing a height that
		// no longer exists, and so never blocks rollbacks the real watermark
		// still allows.
		{
			name: "vs-finality-bounded-by-height",
			lines: []string{
				"vs_fin 1",
				"vs_add P:6:10",
				"vs_add P:7:20",
				"vs_add P:6:30,D:7",
				"vs_add P:8:40",
				"vs_fin 6",
				"vs_fin 2",
				"vs_pop",
				"vs_fin 4",
				"vs_height",
				"vs_pop",
				"vs_pop",
				"vs_height",
				"vs_get 6",
				"vs_get 7",
				"vs_fin 1",
				"vs_fin 2",
				"vs_fin 3",
				"vs_add P:7:50",
				"vs_fin 3",
				"vs_pop",
				"vs_height",
				"vs_pop_n 3",
				"vs_height",
				"vs_get 7",
			},
		},
		{
			name:      "vs-finality-bounded-by-height-pebble",
			usePebble: true,
			lines: []string{
				"vs_add P:6:10",
				"vs_add P:7:20",
				"vs_add P:8:30",
				"vs_fin 2",
				"vs_pop",
				"vs_fin 3",
				"vs_pop",
				"vs_pop",
				"vs_height",
				"vs_fin 3",
				"vs_add P:9:40",
				"vs_fin 3",
				"vs_pop",
				"vs_height",
			},
		},
		// Overlay -> VersionedStore integration (vs_add_ov).
		{
			name: "overlay-into-versioned-store",
			lines: []string{
				"ov_put 10 500",
				"ov_put 6 60",
				"vs_add_ov",
				"ov_reset_all",
				"ov_del 10",
				"ov_put 12 120",
				"vs_add_ov",
				"vs_get 10",
				"vs_get 12",
				"vs_pop",
				"vs_get 10",
				"vs_get 12",
			},
		},
		// Fault #4 target: pruneAccountCache MUST keep newest baseline <= ackHeight (keys[:len-1])
		// and never touch > ackHeight or other beneficiaries.
		{
			name: "cache-prune-preserves-baseline-and-other-addr",
			lines: []string{
				"cc_put 1 2 10",
				"cc_put 2 3 99",
				"cc_put 1 5 20",
				"cc_put 1 8 30",
				"cc_prune 1 6",
				"cc_has 1 2",
				"cc_has 1 5",
				"cc_has 1 8",
				"cc_has 2 3",
				"cc_find 1 1",
				"cc_find 1 5",
				"cc_find 1 6",
				"cc_find 1 7",
				"cc_find 1 8",
				"cc_find 2 3",
				"cc_find 2 6",
			},
		},
		// Fault #5 target: cacheExtractor.Delete MUST write present empty-slice zero-marker
		// so findValue at >= h stops with Zero instead of returning stale pre-cancel QSR.
		{
			name: "cache-delete-writes-zero-marker",
			lines: []string{
				"cc_put 1 2 50",
				"cc_find 1 2",
				"cc_del 1 5",
				"cc_has 1 5",
				"cc_find 1 4",
				"cc_find 1 5",
				"cc_find 1 6",
				"cc_prune 1 6",
				"cc_has 1 2",
				"cc_has 1 5",
				"cc_find 1 6",
			},
		},
		// End-to-end Pebble-backed differential scenario (pebble.OpenMemory + AsKVEngine)!
		{
			name:      "pebble-end-to-end-overlay-vs-cache",
			usePebble: true,
			lines: []string{
				"ov_init 10:100 10:100",
				"ov_put 6 55",
				"ov_save",
				"ov_put 6 99",
				"ov_del 10",
				"ov_get 10",
				"ov_reset",
				"ov_get 6",
				"ov_get 10",
				"ov_put 14 140",
				"ov_put 8 80",
				"ov_changes",
				"vs_add_ov",
				"vs_batch_add P:6:77,D:8,P:15:150;P:6:88,D:14",
				"vs_height",
				"vs_get 6",
				"vs_get 8",
				"vs_get 14",
				"vs_get 15",
				"vs_pop_n 2",
				"vs_height",
				"vs_get 6",
				"vs_get 8",
				"vs_get 14",
				"vs_get 15",
				"vs_fin 1",
				"vs_pop",
				"vs_height",
				"cc_put 1 2 40",
				"cc_put 2 3 88",
				"cc_del 1 5",
				"cc_find 1 4",
				"cc_find 1 5",
				"cc_find 1 9",
				"cc_prune 1 6",
				"cc_has 1 2",
				"cc_has 1 5",
				"cc_has 2 3",
				"cc_find 1 6",
				"cc_find 2 9",
			},
		},
	}
}

func randomStorageOverlayScenarios(count int, seed int64) []storageScenario {
	if count <= 0 {
		return nil
	}
	rng := rand.New(rand.NewSource(seed))
	out := make([]storageScenario, 0, count)
	for i := 0; i < count; i++ {
		var lines []string
		// Seed overlay with small random base & hot entries.
		lines = append(lines, fmt.Sprintf("ov_init 10:%d,11:%d 10:%d", 10+rng.Intn(90), 10+rng.Intn(90), 10+rng.Intn(90)))
		ccHeight := uint64(0)
		for step := 0; step < 8; step++ {
			switch rng.Intn(12) {
			case 0:
				k := uint64(rng.Intn(16))
				v := uint64(1 + rng.Intn(200))
				lines = append(lines, fmt.Sprintf("ov_put %d %d", k, v), fmt.Sprintf("ov_get %d", k))
			case 1:
				k := uint64(rng.Intn(16))
				lines = append(lines, fmt.Sprintf("ov_del %d", k), fmt.Sprintf("ov_get %d", k))
			case 2:
				k := uint64(6 + rng.Intn(8))
				lines = append(lines, "ov_save", fmt.Sprintf("ov_put %d %d", k, 1+rng.Intn(200)), "ov_reset", fmt.Sprintf("ov_get %d", k))
			case 3:
				k := uint64(6 + rng.Intn(8))
				lines = append(lines, "ov_save", fmt.Sprintf("ov_put %d %d", k, 1+rng.Intn(200)), "ov_done", "ov_changes")
			case 4:
				lines = append(lines, "ov_ab_changes", "ov_mom_changes")
			case 5:
				k1 := uint64(6 + rng.Intn(4))
				k2 := k1 + 1 + uint64(rng.Intn(4))
				lines = append(lines, fmt.Sprintf("vs_add P:%d:%d,D:%d", k1, 1+rng.Intn(200), k2), fmt.Sprintf("vs_get %d", k1), fmt.Sprintf("vs_get %d", k2))
			case 6:
				lines = append(lines, "vs_add_ov", "vs_height")
			case 7:
				k1 := uint64(6 + rng.Intn(4))
				k2 := k1 + 1 + uint64(rng.Intn(4))
				lines = append(lines, fmt.Sprintf("vs_batch_add P:%d:%d;P:%d:%d,D:%d", k1, 1+rng.Intn(200), k1, 1+rng.Intn(200), k2), fmt.Sprintf("vs_get %d", k1))
			case 8:
				lines = append(lines, "vs_pop", fmt.Sprintf("vs_get %d", 6+rng.Intn(6)), fmt.Sprintf("vs_has_patch %d", 1+rng.Intn(4)))
			case 9:
				lines = append(lines, fmt.Sprintf("vs_fin %d", rng.Intn(3)), "vs_pop", "vs_height")
			case 10:
				ccHeight += uint64(1 + rng.Intn(3))
				a := uint64(1 + rng.Intn(2))
				if rng.Intn(3) == 0 {
					lines = append(lines, fmt.Sprintf("cc_del %d %d", a, ccHeight))
				} else {
					lines = append(lines, fmt.Sprintf("cc_put %d %d %d", a, ccHeight, 1+rng.Intn(200)))
				}
				lines = append(lines, fmt.Sprintf("cc_find %d %d", a, ccHeight), fmt.Sprintf("cc_has %d %d", a, ccHeight))
			default:
				a := uint64(1 + rng.Intn(2))
				ack := ccHeight
				if ack > 0 && rng.Intn(2) == 0 {
					ack--
				}
				lines = append(lines, fmt.Sprintf("cc_prune %d %d", a, ack), fmt.Sprintf("cc_find %d %d", a, ack))
			}
		}
		out = append(out, storageScenario{
			name:      fmt.Sprintf("rand-%03d", i),
			usePebble: i == 0, // also run 1 random scenario on Pebble
			lines:     lines,
		})
	}
	return out
}

// TestBendStorageOverlay runs Step 4 (written + BEND_RANDOM differential
// scenarios, including Pebble-backed scenarios) and Step 5 (with BEND_RANDOM=0
// under go test -overlay fault injection) against
// test/bend/storage_overlay/trace.bend.
func TestBendStorageOverlay(t *testing.T) {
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
	seed, err := parseEnvInt64("BEND_SEED", storageDefaultRandomSeed)
	if err != nil {
		emitUnreadable(t, "setup", fmt.Sprintf("invalid BEND_SEED: %v", err))
		return
	}

	scenarios := writtenStorageOverlayScenarios()
	scenarios = append(scenarios, randomStorageOverlayScenarios(randomCount, seed)...)

	steps, diff := runStorageScenarios(t, runner, scenarios)
	t.Logf("storage_overlay differential: scenarios=%d steps=%d different=%d (mode=%s random=%d seed=%d)",
		len(scenarios), steps, diff, runner.mode, randomCount, seed)
}

// -----------------------------------------------------------------------------
// Step 6: Sharded Exhaustive Enumeration (TestBendStorageOverlayExhaustive)
// -----------------------------------------------------------------------------

type storageExState struct {
	step     uint64
	ccHeight uint64
}

type storageExAction struct {
	name  string
	build func(st storageExState) ([]string, storageExState)
}

func storageOverlayAlphabet() []storageExAction {
	return []storageExAction{
		{
			name: "ov_put",
			build: func(st storageExState) ([]string, storageExState) {
				k := uint64(6 + (st.step % 5))
				v := uint64(10 + st.step*7)
				st.step++
				return []string{fmt.Sprintf("ov_put %d %d", k, v), fmt.Sprintf("ov_get %d", k)}, st
			},
		},
		{
			name: "ov_del",
			build: func(st storageExState) ([]string, storageExState) {
				k := uint64(10 + (st.step % 2))
				st.step++
				return []string{fmt.Sprintf("ov_del %d", k), fmt.Sprintf("ov_get %d", k)}, st
			},
		},
		{
			name: "ov_save_reset",
			build: func(st storageExState) ([]string, storageExState) {
				k := uint64(6 + (st.step % 3))
				st.step++
				return []string{
					"ov_save",
					fmt.Sprintf("ov_put %d %d", k, 90+st.step),
					"ov_del 10",
					"ov_reset",
					fmt.Sprintf("ov_get %d", k),
					"ov_get 10",
				}, st
			},
		},
		{
			name: "ov_save_done",
			build: func(st storageExState) ([]string, storageExState) {
				k := uint64(7 + (st.step % 4))
				st.step++
				return []string{
					"ov_save",
					fmt.Sprintf("ov_put %d %d", k, 50+st.step),
					"ov_done",
					"ov_changes",
				}, st
			},
		},
		{
			name: "ov_sf_split",
			build: func(st storageExState) ([]string, storageExState) {
				st.step++
				return []string{
					"ov_put 0 1",
					"ov_put 3 2",
					"ov_ab_changes",
					"ov_mom_changes",
				}, st
			},
		},
		{
			name: "vs_add_put",
			build: func(st storageExState) ([]string, storageExState) {
				k := uint64(6 + (st.step % 3))
				v := uint64(20 + st.step*5)
				st.step++
				return []string{
					fmt.Sprintf("vs_add P:%d:%d", k, v),
					fmt.Sprintf("vs_get %d", k),
					"vs_height",
				}, st
			},
		},
		{
			name: "vs_add_del",
			build: func(st storageExState) ([]string, storageExState) {
				k := uint64(6 + (st.step % 3))
				st.step++
				return []string{
					fmt.Sprintf("vs_add D:%d,D:15", k),
					fmt.Sprintf("vs_get %d", k),
					"vs_get 15",
				}, st
			},
		},
		{
			name: "vs_add_ov",
			build: func(st storageExState) ([]string, storageExState) {
				st.step++
				return []string{
					fmt.Sprintf("ov_put 8 %d", 30+st.step),
					"vs_add_ov",
					"vs_get 8",
				}, st
			},
		},
		{
			name: "vs_batch_2",
			build: func(st storageExState) ([]string, storageExState) {
				v1 := uint64(40 + st.step)
				v2 := uint64(80 + st.step)
				st.step++
				return []string{
					fmt.Sprintf("vs_batch_add P:6:%d;P:6:%d,P:9:%d", v1, v2, v1),
					"vs_get 6",
					"vs_get 9",
					"vs_height",
				}, st
			},
		},
		{
			name: "vs_pop",
			build: func(st storageExState) ([]string, storageExState) {
				st.step++
				return []string{
					"vs_pop",
					"vs_get 6",
					"vs_height",
				}, st
			},
		},
		{
			name: "vs_fin_pop",
			build: func(st storageExState) ([]string, storageExState) {
				st.step++
				return []string{
					"vs_fin 1",
					"vs_pop",
					"vs_height",
				}, st
			},
		},
		{
			name: "cc_put_del_prune",
			build: func(st storageExState) ([]string, storageExState) {
				h1 := st.ccHeight + 2
				h2 := h1 + 3
				a := uint64(1 + (st.step % 2))
				st.ccHeight = h2
				st.step++
				return []string{
					fmt.Sprintf("cc_put %d %d %d", a, h1, 10+st.step),
					fmt.Sprintf("cc_del %d %d", a, h2),
					fmt.Sprintf("cc_find %d %d", a, h2),
					fmt.Sprintf("cc_prune %d %d", a, h2),
					fmt.Sprintf("cc_has %d %d", a, h1),
					fmt.Sprintf("cc_has %d %d", a, h2),
					fmt.Sprintf("cc_find %d %d", a, h2),
				}, st
			},
		},
	}
}

func buildStorageExhaustiveShard(alphabet []storageExAction, depth, totalShards, shard int) ([]storageScenario, string) {
	var scenarios []storageScenario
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
			lines := []string{"ov_init 10:100,11:110 10:100"}
			st := storageExState{}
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
			scenarios = append(scenarios, storageScenario{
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

// TestBendStorageOverlayExhaustive runs Step 6 sharded exhaustive sequence
// comparison up to BEND_DEPTH across BEND_SHARDS shards, emitting the exact
// summary line validated by test/bend/summary.py.
// Returns cleanly without skipping when BEND_DEPTH is unset or 0.
func TestBendStorageOverlayExhaustive(t *testing.T) {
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

	alphabet := storageOverlayAlphabet()
	scenarios, namesDigest := buildStorageExhaustiveShard(alphabet, depth, totalShards, shard)
	steps, diff := runStorageScenarios(t, runner, scenarios)

	fmt.Printf("exhaustive: test=%s shard=%d/%d depth=%d steps=%d compared=%d names=%s different=%d\n",
		t.Name(), shard, totalShards, depth, steps, len(scenarios), namesDigest, diff)
}
