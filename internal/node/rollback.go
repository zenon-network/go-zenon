package node

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/points"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/storage/pebble"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

const (
	// DefaultRollbackChunkSize is the default number of momentums rolled back
	// per atomic Pebble batch during offline Rollback (symmetric with the 256-
	// momentum coalesced sync commit batch size).
	DefaultRollbackChunkSize uint64 = 256

	// MaxRollbackChunkSize bounds a single offline PopTo batch to avoid
	// unbounded in-memory patch merges on deep rollbacks.
	MaxRollbackChunkSize uint64 = 65536
)

// Offline rollback sentinel errors.
var (
	ErrNoChainData                 = errors.New("node: no chain database found in data directory")
	ErrEmptyChain                  = errors.New("node: nom database is empty (height 0)")
	ErrInvalidRollbackTarget       = errors.New("node: invalid rollback target")
	ErrRollbackTargetAboveFrontier = errors.New("node: rollback target height exceeds current frontier height")

	errStopCanonicalPatchScan = errors.New("node: stop canonical rollback patch scan")
)

// RollbackCacheAction describes how the auxiliary ChainCache DB was (or would
// be, under DryRun) reconciled with the rolled-back canonical nom frontier.
type RollbackCacheAction string

const (
	CacheActionUnchanged      RollbackCacheAction = "unchanged"
	CacheActionAbsent         RollbackCacheAction = "absent"
	CacheActionAlreadyAligned RollbackCacheAction = "already-aligned"
	CacheActionKeptPrefix     RollbackCacheAction = "kept-prefix"
	CacheActionPopped         RollbackCacheAction = "popped"
	CacheActionReset          RollbackCacheAction = "reset"
	CacheActionRebuilt        RollbackCacheAction = "rebuilt"
)

func cacheActionModifies(a RollbackCacheAction) bool {
	return a == CacheActionPopped || a == CacheActionReset || a == CacheActionRebuilt
}

// RollbackConsensusAction describes how the auxiliary consensus DB was (or
// would be, under DryRun) pruned after rolling back nom.
type RollbackConsensusAction string

const (
	ConsensusActionUnchanged RollbackConsensusAction = "unchanged"
	ConsensusActionAbsent    RollbackConsensusAction = "absent"
	ConsensusActionPruned    RollbackConsensusAction = "pruned"
)

// RollbackProgress reports live chunk progress during an offline Rollback.
type RollbackProgress struct {
	FromHeight      uint64
	TargetHeight    uint64
	CurrentHeight   uint64
	RolledBack      uint64
	TotalToRollback uint64
	ChunksCompleted uint64
}

// RollbackOptions configures an offline canonical chain rollback via Rollback.
// Exactly one of TargetHeight (>= 1) or Blocks (>= 1) must be non-zero.
type RollbackOptions struct {
	// TargetHeight is the exact canonical momentum height (>= 1) to roll back to.
	// Mutually exclusive with Blocks.
	TargetHeight uint64

	// Blocks is the number of momentums (> 0) to roll back from the current
	// frontier. Mutually exclusive with TargetHeight.
	Blocks uint64

	// ChunkSize is the number of momentums popped per atomic Pebble batch.
	// Zero defaults to DefaultRollbackChunkSize (256); values > MaxRollbackChunkSize
	// are rejected.
	ChunkSize uint64

	// DryRun opens nom, cache, and consensus read-only, validates the full
	// rollback patch and metadata range, computes the reconciliation and
	// compaction plan, and returns without modifying any database contents.
	// Acquiring <DataPath>/.lock on Unix may still create .lock and set directory
	// mode 0700.
	DryRun bool

	// RebuildCache backfills a behind cache or rebuilds an absent or
	// non-poppable cache (including rollbacks exceeding cache.RollbackCacheSize = 100
	// heights) immediately to TargetHeight. When false, an unreachable cache is
	// reset to height 0 so the next Node.Start rebuilds it automatically.
	RebuildCache bool

	// Compact manually compacts Pebble databases after rollback to reclaim
	// deleted key space immediately. During a rollback (TargetHeight < FromHeight),
	// nom and any modified auxiliary DBs are compacted; on an at-target retry
	// (TargetHeight == FromHeight), nom and any existing initialized auxiliary
	// DBs are compacted so interrupted compaction can be resumed cleanly.
	// Full-range compaction runs synchronously to completion once started.
	Compact bool

	// Params optionally overrides the consensus cadence used to compute the
	// period/epoch pruning boundary for the consensus DB. When nil, Alphanet
	// cadence anchored at the persisted height-1 genesis timestamp is used.
	Params *common.ProtocolParams

	// SharedCacheBytes optionally overrides Pebble SharedCache capacity.
	SharedCacheBytes int64

	// LogWriter optionally receives Pebble error/fatal log messages.
	LogWriter io.Writer

	// OnProgress is called synchronously after each committed nom rollback chunk.
	OnProgress func(RollbackProgress)
}

// RollbackResult summarizes the outcome (or dry-run plan) of Rollback.
type RollbackResult struct {
	DataPath        string
	FromHeight      uint64
	FromHash        types.Hash
	TargetHeight    uint64
	TargetHash      types.Hash
	CurrentHeight   uint64
	CurrentHash     types.Hash
	RolledBack      uint64
	ChunksCompleted uint64
	DryRun          bool
	NoOp            bool
	Compacted       bool
	CompactTargets  []string
	CacheAction     RollbackCacheAction
	CacheFromHeight uint64
	CacheToHeight   uint64
	ConsensusAction RollbackConsensusAction
}

// Rollback rewinds the persisted canonical nom chain in cfg.DataPath offline to
// an earlier momentum height (down to height 1, genesis), bypassing the runtime
// in-memory finality watermark.
//
// Safety invariants:
//   - Never creates missing data directories or empty Pebble databases.
//   - Acquires the singleton <DataPath>/.lock flock before opening any Pebble
//     database, failing with ErrDataDirLocked if a znnd daemon is running.
//   - Opens nom read-only during preflight to validate the logical application
//     frontier, target momentum, height-hash metadata, and every canonical
//     [0x77] inverse rollback patch BEFORE opening nom writable or mutating any
//     database files.
//   - Executes PopTo in bounded atomic SyncWrites=true chunks so deep rollbacks
//     stay memory-bounded and ctx cancellation stops cleanly at an exact height.
//   - Reconciles auxiliary cache (popping within 100 heights, preserving valid
//     prefixes, resetting or rebuilding otherwise) and prunes post-target
//     period/epoch entries from consensus, including when re-run at the current
//     frontier after a late interruption.
func Rollback(ctx context.Context, cfg *Config, opts RollbackOptions) (res *RollbackResult, retErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, fmt.Errorf("%w: nil config", ErrInvalidConfig)
	}
	if opts.TargetHeight > 0 && opts.Blocks > 0 {
		return nil, fmt.Errorf("%w: TargetHeight and Blocks are mutually exclusive", ErrInvalidRollbackTarget)
	}
	if opts.TargetHeight == 0 && opts.Blocks == 0 {
		return nil, fmt.Errorf("%w: either TargetHeight (>= 1) or Blocks (> 0) is required", ErrInvalidRollbackTarget)
	}
	chunkSize := opts.ChunkSize
	if chunkSize == 0 {
		chunkSize = DefaultRollbackChunkSize
	}
	if chunkSize > MaxRollbackChunkSize {
		return nil, fmt.Errorf("%w: chunk size %d exceeds maximum %d", ErrInvalidRollbackTarget, chunkSize, MaxRollbackChunkSize)
	}

	normCfg := cfg.Clone()
	normCfg.Normalize()
	if normCfg.DataPath == "" {
		return nil, fmt.Errorf("%w: empty data path", ErrInvalidConfig)
	}

	// Verify DataPath and <DataPath>/nom exist BEFORE acquireDirLock so a typoed
	// path never creates empty directories or lock files.
	dataExists, err := dirExists(normCfg.DataPath)
	if err != nil {
		return nil, fmt.Errorf("node: stat data path %q: %w", normCfg.DataPath, err)
	}
	if !dataExists {
		return nil, fmt.Errorf("%w: data directory %q does not exist", ErrNoChainData, normCfg.DataPath)
	}
	nomDir := filepath.Join(normCfg.DataPath, "nom")
	nomExists, err := dirExists(nomDir)
	if err != nil {
		return nil, fmt.Errorf("node: stat nom db %q: %w", nomDir, err)
	}
	if !nomExists {
		return nil, fmt.Errorf("%w: %q does not exist", ErrNoChainData, nomDir)
	}

	// Acquire singleton OS flock so rollback never races a running znnd daemon.
	lock, err := acquireDirLock(normCfg.DataPath)
	if err != nil {
		return nil, err
	}
	defer func() {
		if relErr := lock.Release(); relErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("node: release data dir lock: %w", relErr))
		}
	}()

	// Re-check nomDir under the lock.
	nomExists, err = dirExists(nomDir)
	if err != nil {
		return nil, fmt.Errorf("node: stat nom db %q: %w", nomDir, err)
	}
	if !nomExists {
		return nil, fmt.Errorf("%w: %q does not exist", ErrNoChainData, nomDir)
	}

	_, _ = pebble.RaiseNoFileLimit(pebble.DefaultMaxOpenFiles)

	var pebbleLogger *pebble.FuncLogger
	if opts.LogWriter != nil {
		pebbleLogger = &pebble.FuncLogger{
			Error: func(format string, args ...interface{}) {
				_, _ = fmt.Fprintf(opts.LogWriter, "pebble error: "+format+"\n", args...)
			},
			Fatal: func(format string, args ...interface{}) {
				_, _ = fmt.Fprintf(opts.LogWriter, "pebble fatal: "+format+"\n", args...)
			},
		}
	}

	sizing := resolvePebbleSizing(normCfg, Options{SharedCacheBytes: opts.SharedCacheBytes}, nil, pebbleLogger)
	sharedCache := pebble.NewSharedCache(sizing.sharedCacheBytes)
	defer sharedCache.Unref()
	sizing.nomCfg.SharedCache = sharedCache
	sizing.auxCfg.SharedCache = sharedCache

	// Phase 1: Open nom READ-ONLY for preflight so any validation failure leaves
	// nom's Pebble directory completely untouched (no new WAL or OPTIONS file).
	roNomCfg := sizing.nomCfg
	roNomCfg.ReadOnly = true
	roNomCfg.ErrorIfNotExists = true
	nomDB, err := pebble.Open(nomDir, roNomCfg)
	if err != nil {
		if errors.Is(err, pebble.ErrDBDoesNotExist) {
			return nil, fmt.Errorf("%w: %q is not an initialized Pebble database", ErrNoChainData, nomDir)
		}
		return nil, fmt.Errorf("node: open nom pebble DB (read-only): %w", err)
	}
	nomDBClosed := false
	closeNomDB := func() error {
		if nomDBClosed || nomDB == nil {
			return nil
		}
		nomDBClosed = true
		return nomDB.Close()
	}
	defer func() {
		if closeErr := closeNomDB(); closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("node: close nom pebble DB: %w", closeErr))
		}
	}()

	nomStore, err := storage.NewVersionedStore(nomDB.AsKVEngine(), nomVersionedOptions(nil))
	if err != nil {
		return nil, fmt.Errorf("node: open nom VersionedStore (read-only): %w", err)
	}
	nomStoreClosed := false
	closeNomStore := func() error {
		if nomStoreClosed || nomStore == nil {
			return nil
		}
		nomStoreClosed = true
		return nomStore.Close()
	}
	defer func() {
		if closeErr := closeNomStore(); closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("node: close nom VersionedStore: %w", closeErr))
		}
	}()

	frontier := nomStore.Frontier()
	fromHeight := frontier.Height
	fromHash := frontier.Hash
	if fromHeight == 0 {
		return nil, ErrEmptyChain
	}

	var targetHeight uint64
	if opts.Blocks > 0 {
		if opts.Blocks >= fromHeight {
			return nil, fmt.Errorf("%w: cannot roll back %d blocks from height %d (minimum target height is 1, genesis)",
				ErrInvalidRollbackTarget, opts.Blocks, fromHeight)
		}
		targetHeight = fromHeight - opts.Blocks
	} else {
		targetHeight = opts.TargetHeight
	}
	if targetHeight == 0 {
		return nil, fmt.Errorf("%w: target height must be >= 1 (height 1 is genesis)", ErrInvalidRollbackTarget)
	}
	if targetHeight > fromHeight {
		return nil, fmt.Errorf("%w: target=%d frontier=%d", ErrRollbackTargetAboveFrontier, targetHeight, fromHeight)
	}

	// Verify the logical application frontier ([0x00]) matches VersionedStore's
	// metadata frontier on EVERY run (including same-height retries), so a prior
	// uncertain canonical state is never silently accepted as aligned.
	if err := verifyFrontierMomentum(nomStore, fromHeight, fromHash); err != nil {
		return nil, fmt.Errorf("%w: %v", chain.ErrCanonicalStateUncertain, err)
	}

	m1, targetMom, err := loadRollbackAnchorMomentums(nomStore, targetHeight)
	if err != nil {
		return nil, err
	}
	metaTargetHash, err := nomStore.HashAtHeight(targetHeight)
	if err != nil {
		return nil, fmt.Errorf("node: read height-hash metadata at target height %d: %w", targetHeight, err)
	}
	if metaTargetHash != targetMom.Hash {
		return nil, fmt.Errorf("node: height-hash metadata mismatch at target height %d (meta=%s momentum=%s)",
			targetHeight, metaTargetHash, targetMom.Hash)
	}

	res = &RollbackResult{
		DataPath:        normCfg.DataPath,
		FromHeight:      fromHeight,
		FromHash:        fromHash,
		TargetHeight:    targetHeight,
		TargetHash:      targetMom.Hash,
		CurrentHeight:   fromHeight,
		CurrentHash:     fromHash,
		DryRun:          opts.DryRun,
		CacheAction:     CacheActionUnchanged,
		ConsensusAction: ConsensusActionUnchanged,
	}

	// Pre-flight integrity verification BEFORE opening nom writable or mutating
	// any database files: verifies patch wire encoding, contiguous height-hash
	// metadata, and required canonical frontier/index inverse entries.
	if targetHeight < fromHeight {
		if err := nomStore.VerifyRollbackRangeWithCheck(ctx, targetHeight, validateCanonicalNomRollbackPatch); err != nil {
			return nil, fmt.Errorf("node: pre-flight rollback verification failed: %w", err)
		}
	}

	cacheDir := filepath.Join(normCfg.DataPath, "cache")
	cacheExists, err := dirExists(cacheDir)
	if err != nil {
		return nil, fmt.Errorf("node: stat cache db %q: %w", cacheDir, err)
	}
	consensusDir := filepath.Join(normCfg.DataPath, "consensus")
	consensusExists, err := dirExists(consensusDir)
	if err != nil {
		return nil, fmt.Errorf("node: stat consensus db %q: %w", consensusDir, err)
	}

	if opts.DryRun {
		cacheInitialized, consensusInitialized, err := planDryRunAuxActions(
			ctx, res, nomStore, cacheDir, cacheExists, consensusDir, consensusExists,
			sizing.auxCfg, opts, m1, targetMom,
		)
		if err != nil {
			return nil, err
		}
		if opts.Compact {
			res.CompactTargets = plannedCompactTargets(
				targetHeight == fromHeight,
				cacheActionModifies(res.CacheAction),
				cacheInitialized,
				res.ConsensusAction == ConsensusActionPruned,
				consensusInitialized,
			)
		}
		res.NoOp = targetHeight == fromHeight &&
			!cacheActionModifies(res.CacheAction) &&
			res.ConsensusAction != ConsensusActionPruned &&
			!opts.Compact
		return res, nil
	}

	// Phase 2: Reopen nom writable ONLY when nom itself will be mutated (PopTo
	// or Compact). For same-height runs without Compact, keep nom strictly
	// read-only while reconciling auxiliary DBs.
	if targetHeight < fromHeight || opts.Compact {
		if err := closeNomStore(); err != nil {
			return nil, fmt.Errorf("node: close read-only nom VersionedStore: %w", err)
		}
		if err := closeNomDB(); err != nil {
			return nil, fmt.Errorf("node: close read-only nom pebble DB: %w", err)
		}

		rwNomCfg := sizing.nomCfg
		rwNomCfg.ReadOnly = false
		rwNomCfg.ErrorIfNotExists = true
		nomDB, err = pebble.Open(nomDir, rwNomCfg)
		if err != nil {
			return nil, fmt.Errorf("node: open nom pebble DB: %w", err)
		}
		nomDBClosed = false

		nomStore, err = storage.NewVersionedStore(nomDB.AsKVEngine(), nomVersionedOptions(nil))
		if err != nil {
			return nil, fmt.Errorf("node: open nom VersionedStore: %w", err)
		}
		nomStoreClosed = false
	}

	// Step nom down in bounded atomic SyncWrites=true chunks when rolling back.
	if targetHeight < fromHeight {
		totalToRollback := fromHeight - targetHeight
		for cur := nomStore.Height(); cur > targetHeight; cur = nomStore.Height() {
			if err := ctx.Err(); err != nil {
				f := nomStore.Frontier()
				res.CurrentHeight = f.Height
				res.CurrentHash = f.Hash
				res.RolledBack = fromHeight - f.Height
				return res, err
			}
			next := targetHeight
			if cur-targetHeight > chunkSize {
				next = cur - chunkSize
			}
			if err := nomStore.PopTo(next); err != nil {
				f := nomStore.Frontier()
				res.CurrentHeight = f.Height
				res.CurrentHash = f.Hash
				res.RolledBack = fromHeight - f.Height
				return res, fmt.Errorf("node: rollback nom chunk %d -> %d: %w", cur, next, err)
			}
			res.ChunksCompleted++
			f := nomStore.Frontier()
			res.CurrentHeight = f.Height
			res.CurrentHash = f.Hash
			res.RolledBack = fromHeight - f.Height
			if opts.OnProgress != nil {
				opts.OnProgress(RollbackProgress{
					FromHeight:      fromHeight,
					TargetHeight:    targetHeight,
					CurrentHeight:   f.Height,
					RolledBack:      res.RolledBack,
					TotalToRollback: totalToRollback,
					ChunksCompleted: res.ChunksCompleted,
				})
			}
		}

		// Post-rollback canonical frontier verification.
		postFrontier := nomStore.Frontier()
		if postFrontier.Height != targetHeight || postFrontier.Hash != targetMom.Hash {
			return res, fmt.Errorf("%w: nom frontier after rollback is (%d, %s), want (%d, %s)",
				chain.ErrCanonicalStateUncertain, postFrontier.Height, postFrontier.Hash, targetHeight, targetMom.Hash)
		}
		if err := verifyFrontierMomentum(nomStore, targetHeight, targetMom.Hash); err != nil {
			return res, fmt.Errorf("%w: %v", chain.ErrCanonicalStateUncertain, err)
		}
	}

	// Always reconcile auxiliary ChainCache and consensus DBs — including when
	// re-run at TargetHeight == FromHeight after an earlier late interruption.
	cacheModified, cacheAlreadyCompacted, cacheInitialized, err := reconcileCacheAfterRollback(
		ctx, res, nomStore, cacheDir, cacheExists, sizing.auxCfg, opts,
	)
	if err != nil {
		return res, err
	}

	consensusPruned, consensusInitialized, err := pruneConsensusAfterRollback(
		ctx, res, consensusDir, consensusExists, sizing.auxCfg, opts.Params, m1, targetMom,
	)
	if err != nil {
		return res, err
	}

	// Optional manual compaction of Pebble databases.
	if opts.Compact {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		// Close nomStore first so every retired MVCC snapshot (including
		// idle-debounced views from chunked PopTo) is released before compacting
		// nomDB; otherwise old snapshots would pin deleted tombstones.
		if err := closeNomStore(); err != nil {
			return res, fmt.Errorf("node: close nom VersionedStore before compact: %w", err)
		}
		if err := nomDB.Compact([]byte{0x00}, []byte{0xff}); err != nil {
			return res, fmt.Errorf("node: compact nom DB: %w", err)
		}
		res.CompactTargets = append(res.CompactTargets, "nom")

		atTarget := targetHeight == fromHeight
		wantCacheCompact := !cacheAlreadyCompacted && (cacheModified || (atTarget && cacheInitialized))
		if wantCacheCompact {
			if err := compactPebbleDir(cacheDir, sizing.auxCfg); err != nil {
				return res, fmt.Errorf("node: compact cache DB: %w", err)
			}
			res.CompactTargets = append(res.CompactTargets, "cache")
		}

		wantConsensusCompact := consensusPruned || (atTarget && consensusInitialized)
		if wantConsensusCompact {
			if err := compactPebbleDir(consensusDir, sizing.auxCfg); err != nil {
				return res, fmt.Errorf("node: compact consensus DB: %w", err)
			}
			res.CompactTargets = append(res.CompactTargets, "consensus")
		}
		res.Compacted = true
	}

	res.NoOp = res.RolledBack == 0 && !cacheModified && !consensusPruned && !res.Compacted
	return res, nil
}

func plannedCompactTargets(atTarget, cacheModifies, cacheInitialized, consensusPrunes, consensusInitialized bool) []string {
	targets := []string{"nom"}
	if cacheModifies || (atTarget && cacheInitialized) {
		targets = append(targets, "cache")
	}
	if consensusPrunes || (atTarget && consensusInitialized) {
		targets = append(targets, "consensus")
	}
	return targets
}

// validateCanonicalNomRollbackPatch verifies that a canonical nom inverse
// rollback patch at height >= 2 restores the exact prior frontier identifier
// [0x00] and deletes the height's momentum hash index [0x01]||curHash and
// height index [0x02]||be_u64(height). rawPatch must already have passed full
// canonical wire validation via storage.ValidatePatchBytes.
func validateCanonicalNomRollbackPatch(height uint64, curHash, prevHash types.Hash, rawPatch []byte) error {
	if height < 2 {
		return nil
	}
	if len(rawPatch) == 0 {
		return fmt.Errorf("%w: canonical rollback patch at height %d is empty", storage.ErrCorruptPatch, height)
	}

	wantFrontierVal := nom.SerializeHashHeightProto(types.HashHeight{Hash: prevHash, Height: height - 1})
	var wantHashKey [1 + types.HashSize]byte
	wantHashKey[0] = chain.PrefixHeightByHash
	copy(wantHashKey[1:], curHash[:])
	var wantHeightKey [9]byte
	wantHeightKey[0] = chain.PrefixEntryByHeight
	binary.BigEndian.PutUint64(wantHeightKey[1:9], height)

	var seenFrontier, seenHashIdx, seenHeightIdx bool
	err := storage.ForEachPatchBytes(rawPatch, func(key, value []byte, deleted bool) error {
		if len(key) == 0 {
			return nil
		}
		if key[0] > chain.PrefixEntryByHeight {
			return errStopCanonicalPatchScan
		}
		switch key[0] {
		case chain.KeyFrontierIdentifier:
			if len(key) == 1 && !deleted && bytes.Equal(value, wantFrontierVal) {
				seenFrontier = true
			}
		case chain.PrefixHeightByHash:
			if deleted && bytes.Equal(key, wantHashKey[:]) {
				seenHashIdx = true
			}
		case chain.PrefixEntryByHeight:
			if deleted && bytes.Equal(key, wantHeightKey[:]) {
				seenHeightIdx = true
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStopCanonicalPatchScan) {
		return err
	}
	if !seenFrontier || !seenHashIdx || !seenHeightIdx {
		return fmt.Errorf("%w: canonical rollback patch at height %d missing required frontier/index inverse entries (frontier=%v hashIdx=%v heightIdx=%v)",
			storage.ErrCorruptPatch, height, seenFrontier, seenHashIdx, seenHeightIdx)
	}
	return nil
}

func dirExists(path string) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if !info.IsDir() {
		return false, fmt.Errorf("%q exists but is not a directory", path)
	}
	return true, nil
}

func loadRollbackAnchorMomentums(nomStore *storage.VersionedStore, targetHeight uint64) (m1, target *nom.Momentum, err error) {
	view := nomStore.AcquireView()
	if view == nil {
		return nil, nil, storage.ErrClosed
	}
	defer view.Release()

	ms := chain.NewMomentumStoreReader(view, nil, nil, nil)
	m1, err = ms.ByHeight(1)
	if err != nil {
		return nil, nil, fmt.Errorf("node: read height-1 genesis momentum: %w", err)
	}
	if m1 == nil || m1.Height != 1 {
		return nil, nil, fmt.Errorf("node: height-1 genesis momentum missing from nom store")
	}

	if targetHeight == 1 {
		target = m1
	} else {
		target, err = ms.ByHeight(targetHeight)
		if err != nil {
			return nil, nil, fmt.Errorf("node: read target momentum at height %d: %w", targetHeight, err)
		}
		if target == nil || target.Height != targetHeight {
			return nil, nil, fmt.Errorf("node: target momentum at height %d missing from nom store", targetHeight)
		}
	}
	if target.Hash == types.ZeroHash {
		return nil, nil, fmt.Errorf("node: target momentum at height %d has zero hash", targetHeight)
	}
	return m1, target, nil
}

func verifyFrontierMomentum(nomStore *storage.VersionedStore, wantHeight uint64, wantHash types.Hash) error {
	view := nomStore.AcquireView()
	if view == nil {
		return storage.ErrClosed
	}
	defer view.Release()

	ms := chain.NewMomentumStoreReader(view, nil, nil, nil)
	front, err := ms.Frontier()
	if err != nil {
		return fmt.Errorf("read frontier momentum: %w", err)
	}
	if front == nil || front.Height != wantHeight || front.Hash != wantHash {
		return fmt.Errorf("frontier momentum mismatch (got=%v want=(%d,%s))", front, wantHeight, wantHash)
	}
	return nil
}

func planCacheAction(
	ctx context.Context,
	cc *cache.ChainCache,
	nomStore *storage.VersionedStore,
	targetHeight uint64,
	targetHash types.Hash,
	rebuildCache bool,
) (action RollbackCacheAction, fromH, toH uint64, needsResetBeforeRebuild bool, err error) {
	cacheH := cc.Height()
	cacheHash := cc.Hash()
	fromH = cacheH

	switch {
	case cacheH == 0:
		if rebuildCache {
			return CacheActionRebuilt, 0, targetHeight, false, nil
		}
		return CacheActionUnchanged, 0, 0, false, nil

	case cacheH == targetHeight:
		if cacheHash == targetHash {
			return CacheActionAlreadyAligned, cacheH, cacheH, false, nil
		}
		if rebuildCache {
			return CacheActionRebuilt, cacheH, targetHeight, true, nil
		}
		return CacheActionReset, cacheH, 0, false, nil

	case cacheH < targetHeight:
		nomHash, hErr := nomStore.HashAtHeight(cacheH)
		if hErr != nil && !errors.Is(hErr, storage.ErrNotFound) {
			return "", cacheH, 0, false, hErr
		}
		if hErr == nil && nomHash == cacheHash {
			if rebuildCache {
				return CacheActionRebuilt, cacheH, targetHeight, false, nil
			}
			return CacheActionKeptPrefix, cacheH, cacheH, false, nil
		}
		if rebuildCache {
			return CacheActionRebuilt, cacheH, targetHeight, true, nil
		}
		return CacheActionReset, cacheH, 0, false, nil

	default: // cacheH > targetHeight
		cacheHashAtTarget, hErr := cc.HashAt(targetHeight)
		if hErr != nil && !errors.Is(hErr, storage.ErrNotFound) && !errors.Is(hErr, types.ErrInvalidHashLength) {
			return "", cacheH, 0, false, hErr
		}
		if hErr == nil && cacheHashAtTarget == targetHash {
			vErr := cc.VerifyRollbackRange(ctx, targetHeight)
			if vErr == nil {
				return CacheActionPopped, cacheH, targetHeight, false, nil
			}
			if !errors.Is(vErr, storage.ErrNotFound) && !errors.Is(vErr, storage.ErrCorruptPatch) && !errors.Is(vErr, types.ErrInvalidHashLength) {
				return "", cacheH, 0, false, vErr
			}
		}
		if rebuildCache {
			return CacheActionRebuilt, cacheH, targetHeight, true, nil
		}
		return CacheActionReset, cacheH, 0, false, nil
	}
}

func planDryRunAuxActions(
	ctx context.Context,
	res *RollbackResult,
	nomStore *storage.VersionedStore,
	cacheDir string,
	cacheExists bool,
	consensusDir string,
	consensusExists bool,
	auxCfg pebble.Config,
	opts RollbackOptions,
	m1 *nom.Momentum,
	targetMom *nom.Momentum,
) (cacheInitialized bool, consensusInitialized bool, retErr error) {
	consensusInitialized, err := planDryRunConsensusAction(res, consensusDir, consensusExists, auxCfg, opts.Params, m1, targetMom)
	if err != nil {
		return false, false, err
	}

	if !cacheExists {
		if opts.RebuildCache {
			res.CacheAction = CacheActionRebuilt
			res.CacheFromHeight = 0
			res.CacheToHeight = res.TargetHeight
		} else {
			res.CacheAction = CacheActionAbsent
		}
		return false, consensusInitialized, nil
	}

	roAux := auxCfg
	roAux.ReadOnly = true
	roAux.ErrorIfNotExists = true
	cacheDB, err := pebble.Open(cacheDir, roAux)
	if err != nil {
		if errors.Is(err, pebble.ErrDBDoesNotExist) {
			if opts.RebuildCache {
				res.CacheAction = CacheActionRebuilt
				res.CacheFromHeight = 0
				res.CacheToHeight = res.TargetHeight
			} else {
				res.CacheAction = CacheActionAbsent
			}
			return false, consensusInitialized, nil
		}
		return false, consensusInitialized, fmt.Errorf("node: open cache pebble DB (read-only): %w", err)
	}
	defer func() {
		if closeErr := cacheDB.Close(); closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("node: close cache pebble DB: %w", closeErr))
		}
	}()

	cc, err := cache.NewChainCache(cacheDB.AsKVEngine())
	if err != nil {
		return false, consensusInitialized, fmt.Errorf("node: open ChainCache (read-only): %w", err)
	}
	defer func() {
		if closeErr := cc.Close(); closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("node: close ChainCache: %w", closeErr))
		}
	}()

	action, fromH, toH, _, err := planCacheAction(ctx, cc, nomStore, res.TargetHeight, res.TargetHash, opts.RebuildCache)
	if err != nil {
		return false, consensusInitialized, fmt.Errorf("node: inspect ChainCache rollback plan: %w", err)
	}
	res.CacheAction = action
	res.CacheFromHeight = fromH
	res.CacheToHeight = toH
	return true, consensusInitialized, nil
}

func planDryRunConsensusAction(
	res *RollbackResult,
	consensusDir string,
	consensusExists bool,
	auxCfg pebble.Config,
	params *common.ProtocolParams,
	m1 *nom.Momentum,
	targetMom *nom.Momentum,
) (initialized bool, retErr error) {
	if !consensusExists {
		res.ConsensusAction = ConsensusActionAbsent
		return false, nil
	}

	targetTick, targetEpoch, err := computeConsensusPruneBounds(params, m1, targetMom)
	if err != nil {
		return false, err
	}

	roAux := auxCfg
	roAux.ReadOnly = true
	roAux.ErrorIfNotExists = true
	consensusDB, err := pebble.Open(consensusDir, roAux)
	if err != nil {
		if errors.Is(err, pebble.ErrDBDoesNotExist) {
			res.ConsensusAction = ConsensusActionAbsent
			return false, nil
		}
		return false, fmt.Errorf("node: open consensus pebble DB (read-only): %w", err)
	}
	defer func() {
		if closeErr := consensusDB.Close(); closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("node: close consensus pebble DB: %w", closeErr))
		}
	}()

	hasKeys, err := hasConsensusEntriesToPrune(consensusDB, targetTick, targetEpoch)
	if err != nil {
		return false, fmt.Errorf("node: inspect consensus prune bounds: %w", err)
	}
	if hasKeys {
		res.ConsensusAction = ConsensusActionPruned
	} else {
		res.ConsensusAction = ConsensusActionUnchanged
	}
	return true, nil
}

func reconcileCacheAfterRollback(
	ctx context.Context,
	res *RollbackResult,
	nomStore *storage.VersionedStore,
	cacheDir string,
	cacheExists bool,
	auxCfg pebble.Config,
	opts RollbackOptions,
) (modified bool, alreadyCompacted bool, initialized bool, retErr error) {
	if !cacheExists && !opts.RebuildCache {
		res.CacheAction = CacheActionAbsent
		return false, false, false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, false, false, err
	}

	openCfg := auxCfg
	if !opts.RebuildCache {
		// Never initialize a fresh Pebble DB inside an empty cache/ directory
		// unless RebuildCache was explicitly requested.
		openCfg.ErrorIfNotExists = true
	}
	cacheDB, err := pebble.Open(cacheDir, openCfg)
	if err != nil {
		if !opts.RebuildCache && errors.Is(err, pebble.ErrDBDoesNotExist) {
			res.CacheAction = CacheActionAbsent
			return false, false, false, nil
		}
		return false, false, false, fmt.Errorf("node: open cache pebble DB: %w", err)
	}
	defer func() {
		if closeErr := cacheDB.Close(); closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("node: close cache pebble DB: %w", closeErr))
		}
	}()

	cc, err := cache.NewChainCache(cacheDB.AsKVEngine())
	if err != nil {
		return false, false, false, fmt.Errorf("node: open ChainCache: %w", err)
	}
	defer func() {
		if closeErr := cc.Close(); closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("node: close ChainCache: %w", closeErr))
		}
	}()

	action, fromH, toH, needsReset, err := planCacheAction(ctx, cc, nomStore, res.TargetHeight, res.TargetHash, opts.RebuildCache)
	if err != nil {
		return false, false, true, fmt.Errorf("node: plan ChainCache reconciliation: %w", err)
	}
	res.CacheFromHeight = fromH

	switch action {
	case CacheActionUnchanged, CacheActionAlreadyAligned, CacheActionKeptPrefix:
		res.CacheAction = action
		res.CacheToHeight = toH
		return false, false, true, nil

	case CacheActionPopped:
		if err := cc.PopTo(res.TargetHeight); err != nil {
			return false, false, true, fmt.Errorf("node: pop ChainCache to %d: %w", res.TargetHeight, err)
		}
		if cc.Height() != res.TargetHeight || cc.Hash() != res.TargetHash {
			return false, false, true, fmt.Errorf("node: ChainCache frontier after pop is (%d, %s), want (%d, %s)",
				cc.Height(), cc.Hash(), res.TargetHeight, res.TargetHash)
		}
		res.CacheAction = CacheActionPopped
		res.CacheToHeight = res.TargetHeight
		return true, false, true, nil

	case CacheActionReset:
		if err := cc.Reset(); err != nil {
			return false, false, true, fmt.Errorf("node: reset ChainCache: %w", err)
		}
		res.CacheAction = CacheActionReset
		res.CacheToHeight = 0
		return true, false, true, nil

	case CacheActionRebuilt:
		if needsReset {
			if err := cc.Reset(); err != nil {
				return false, false, true, fmt.Errorf("node: reset ChainCache before rebuild: %w", err)
			}
		}
		src := chain.NewNomMomentumSource(nomStore)
		var backfilled uint64
		if opts.Compact {
			// Defer compaction until after cc.Close() drains all retired MVCC
			// snapshots so tombstones from reset/backfill are fully reclaimed.
			backfilled, err = cc.InitContextNoCompact(ctx, src)
		} else {
			backfilled, err = cc.InitContext(ctx, src)
		}
		res.CacheAction = CacheActionRebuilt
		res.CacheToHeight = cc.Height()
		if err != nil {
			return true, false, true, fmt.Errorf("node: rebuild ChainCache: %w", err)
		}
		return true, !opts.Compact && backfilled > 0, true, nil

	default:
		return false, false, true, fmt.Errorf("node: unexpected cache rollback action %q", action)
	}
}

func computeConsensusPruneBounds(params *common.ProtocolParams, m1, targetMom *nom.Momentum) (targetTick, targetEpoch uint64, err error) {
	var ticker election.Ticker
	if params != nil {
		ticker = election.NewTickerFromParams(params)
		if ticker.GenesisTs == 0 {
			ticker.GenesisTs = m1.TimestampUnix
		}
	} else {
		ticker = election.NewTicker(m1.TimestampUnix)
	}

	targetTick, err = ticker.ToTick(targetMom.TimestampUnix)
	if errors.Is(err, election.ErrElectionBeforeGenesis) {
		targetTick = 0
	} else if err != nil {
		return 0, 0, fmt.Errorf("node: rollback compute target tick: %w", err)
	}

	targetEpoch, err = ticker.ToEpoch(targetMom.TimestampUnix)
	if errors.Is(err, election.ErrElectionBeforeGenesis) {
		targetEpoch = 0
	} else if err != nil {
		return 0, 0, fmt.Errorf("node: rollback compute target epoch: %w", err)
	}
	return targetTick, targetEpoch, nil
}

func hasKeyInRange(db *pebble.DB, start, end []byte) (bool, error) {
	it, err := db.NewIter(start, end)
	if err != nil {
		return false, err
	}
	found := it.First()
	iterErr := it.Error()
	closeErr := it.Close()
	if iterErr != nil {
		return false, iterErr
	}
	if closeErr != nil {
		return false, closeErr
	}
	return found, nil
}

func hasConsensusEntriesToPrune(db *pebble.DB, targetTick, targetEpoch uint64) (bool, error) {
	startPeriod := points.PeriodPointKey(targetTick)
	if found, err := hasKeyInRange(db, startPeriod[:], []byte{points.PrefixPeriodPoint + 1}); err != nil || found {
		return found, err
	}
	startEpoch := points.EpochPointKey(targetEpoch)
	return hasKeyInRange(db, startEpoch[:], []byte{points.PrefixEpochPoint + 1})
}

func pruneConsensusAfterRollback(
	ctx context.Context,
	res *RollbackResult,
	consensusDir string,
	consensusExists bool,
	auxCfg pebble.Config,
	params *common.ProtocolParams,
	m1 *nom.Momentum,
	targetMom *nom.Momentum,
) (pruned bool, initialized bool, retErr error) {
	if !consensusExists {
		res.ConsensusAction = ConsensusActionAbsent
		return false, false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, false, err
	}

	targetTick, targetEpoch, err := computeConsensusPruneBounds(params, m1, targetMom)
	if err != nil {
		return false, false, err
	}

	openCfg := auxCfg
	openCfg.ErrorIfNotExists = true
	consensusDB, err := pebble.Open(consensusDir, openCfg)
	if err != nil {
		if errors.Is(err, pebble.ErrDBDoesNotExist) {
			res.ConsensusAction = ConsensusActionAbsent
			return false, false, nil
		}
		return false, false, fmt.Errorf("node: open consensus pebble DB: %w", err)
	}
	defer func() {
		if closeErr := consensusDB.Close(); closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("node: close consensus pebble DB: %w", closeErr))
		}
	}()

	hasKeys, err := hasConsensusEntriesToPrune(consensusDB, targetTick, targetEpoch)
	if err != nil {
		return false, true, fmt.Errorf("node: inspect consensus prune bounds: %w", err)
	}
	if !hasKeys {
		res.ConsensusAction = ConsensusActionUnchanged
		return false, true, nil
	}

	batch := consensusDB.NewBatch()
	startPeriod := points.PeriodPointKey(targetTick)
	endPeriod := []byte{points.PrefixPeriodPoint + 1}
	if err := batch.DeleteRange(startPeriod[:], endPeriod); err != nil {
		_ = batch.Close()
		return false, true, fmt.Errorf("node: prune consensus period points: %w", err)
	}

	startEpoch := points.EpochPointKey(targetEpoch)
	endEpoch := []byte{points.PrefixEpochPoint + 1}
	if err := batch.DeleteRange(startEpoch[:], endEpoch); err != nil {
		_ = batch.Close()
		return false, true, fmt.Errorf("node: prune consensus epoch points: %w", err)
	}

	if err := batch.Commit(true); err != nil {
		_ = batch.Close()
		return false, true, fmt.Errorf("node: commit consensus prune batch: %w", err)
	}
	if err := batch.Close(); err != nil {
		return false, true, fmt.Errorf("node: close consensus prune batch: %w", err)
	}

	res.ConsensusAction = ConsensusActionPruned
	return true, true, nil
}

func compactPebbleDir(dir string, cfg pebble.Config) (retErr error) {
	openCfg := cfg
	openCfg.ErrorIfNotExists = true
	db, err := pebble.Open(dir, openCfg)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			retErr = errors.Join(retErr, closeErr)
		}
	}()
	// Use explicit [0x00, 0xff] bounds rather than (nil, nil) so databases wiped
	// empty via DeleteRange (e.g., reset ChainCache) still compact away range
	// tombstones instead of returning early on !it.First().
	return db.Compact([]byte{0x00}, []byte{0xff})
}
