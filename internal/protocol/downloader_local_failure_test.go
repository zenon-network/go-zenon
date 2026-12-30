package protocol_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/protocol/pipeline"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// TestDownloaderVerifierInternalImportFailureKeepsHonestOrigin is the issue
// #74 / LUP-225 regression for the sync path: when importing a downloaded batch
// fails with vmerr.ErrVerifierInternal (e.g. this node cannot load the
// historical MomentumStore a delayed embedded receive is anchored at), the
// failure is local. The session must end WITHOUT disconnecting the honest
// origin, invoking OnDropPeer, or placing it on the 1-minute unproductive
// backoff, and the same origin must remain selectable so a later session
// retries the batch. A genuine validation verdict still drops the origin (the
// control case proves the harness observes drops).
//
// Since LUP-184 the Downloader caches only momentums that are what their hash
// names, and holds a rejection against the peer a *SideChainRejected names. So
// the delivered header carries its computed hash, the import callbacks take
// the batch's BatchAttribution, and the control verdict arrives the way
// ReorgManager reports it: attributed to the session origin whose hash list
// decides it.
func TestDownloaderVerifierInternalImportFailureKeepsHonestOrigin(t *testing.T) {
	genHash := makeHash(1)
	// The exact error chain VerifyAndApplyContractReceive returns during sync
	// when the delayed receive's MomentumAcknowledged snapshot is unavailable.
	historicalUnavailable := vmerr.NewAutoReceiveFailedGenerationMismatchError(
		vmerr.ErrAutoReceiveHashMismatch,
		vmerr.InternalError(fmt.Errorf("%w at %v: rollback patch unavailable",
			supervisor.ErrHistoricalMomentumStoreUnavailable, types.HashHeight{Hash: genHash, Height: 1})),
	)

	type stage int
	const (
		stageImportBatch stage = iota
		stagePreverify
		stageImportPreverified
	)

	cases := []struct {
		name     string
		stage    stage
		err      error
		wantDrop bool
	}{
		{"import_batch/historical_snapshot_unavailable", stageImportBatch, historicalUnavailable, false},
		{"import_batch/bare_verifier_internal", stageImportBatch, vmerr.InternalError(errors.New("pebble: read failed")), false},
		{"import_preverified/historical_snapshot_unavailable", stageImportPreverified, historicalUnavailable, false},
		{"preverify/verifier_internal", stagePreverify, vmerr.InternalError(errors.New("local preverify fault")), false},
		{"import_batch/validation_verdict_control", stageImportBatch, fmt.Errorf("wrapped: %w", vmerr.ErrMPreviousMissing), true},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clk := common.NewMockClock(time.Unix(int64(protoTestGenesisTs), 0).UTC())
			m2 := &nom.Momentum{Height: 2, PreviousHash: genHash, TimestampUnix: uint64(7400 + i)}
			m2.Hash = m2.ComputeHash()
			h2 := m2.Hash
			dm2 := &nom.DetailedMomentum{Momentum: m2}
			originID := makeNodeID(uint64(7400 + i))

			var head atomic.Uint64
			head.Store(1)
			var failImport atomic.Bool
			failImport.Store(true)
			var imports atomic.Int32
			var dropped atomic.Bool
			var misattributed atomic.Bool

			importOutcome := func(attr protocol.BatchAttribution) (protocol.ReorgOutcome, error) {
				imports.Add(1)
				// The origin both listed and delivered the only momentum.
				if attr.Session != originID || attr.DelivererAt(0) != originID {
					misattributed.Store(true)
				}
				if failImport.Load() {
					if tc.wantDrop {
						// ErrMPreviousMissing is a verdict the hash list decides:
						// ReorgManager holds it against the session peer.
						return protocol.ReorgOutcome{}, &protocol.SideChainRejected{
							OriginPeer:   attr.Session,
							MomentumHash: h2,
							Height:       2,
							Cause:        tc.err,
						}
					}
					return protocol.ReorgOutcome{}, tc.err
				}
				head.Store(2)
				return protocol.ReorgOutcome{Imported: 1, NewHeight: 2, NewHash: h2}, nil
			}

			cfg := protocol.DownloaderConfig{
				CurrentHead: func() (types.Hash, uint64) {
					if head.Load() >= 2 {
						return h2, 2
					}
					return genHash, 1
				},
				HasMomentum: func(h types.Hash) bool {
					return h == genHash || (h == h2 && head.Load() >= 2)
				},
				OnDropPeer: func(_ p2p.NodeID, _ p2p.DiscReason) { dropped.Store(true) },
				Clock:      clk,
			}
			if tc.stage == stageImportBatch {
				cfg.ImportBatch = func(_ context.Context, attr protocol.BatchAttribution, _ []*nom.DetailedMomentum) (protocol.ReorgOutcome, error) {
					return importOutcome(attr)
				}
			} else {
				cfg.PreverifyBatch = func(_ context.Context, batch []*nom.DetailedMomentum) ([]*pipeline.PreverifiedDetailed, error) {
					if tc.stage == stagePreverify && failImport.Load() {
						imports.Add(1)
						return nil, tc.err
					}
					return make([]*pipeline.PreverifiedDetailed, len(batch)), nil
				}
				cfg.ImportPreverified = func(_ context.Context, attr protocol.BatchAttribution, _ []*pipeline.PreverifiedDetailed) (protocol.ReorgOutcome, error) {
					if tc.stage == stagePreverify {
						head.Store(2)
						return protocol.ReorgOutcome{Imported: 1, NewHeight: 2, NewHash: h2}, nil
					}
					return importOutcome(attr)
				}
			}

			dl := protocol.NewDownloader(cfg)
			origin := &trackingSyncPeer{id: originID, headHash: h2, headHeight: 2}
			origin.onReqHashes = func(_, _ uint64) error {
				dl.DeliverHashes(origin.id, []types.Hash{h2})
				return nil
			}
			origin.onReqBlocks = func(_ []types.Hash) error {
				dl.DeliverBlocks(origin.id, []*nom.DetailedMomentum{dm2})
				return nil
			}
			dl.RegisterPeer(origin)

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			err := dl.SynchroniseWith(ctx, origin)
			if imports.Load() == 0 {
				t.Fatalf("import was never attempted (err=%v)", err)
			}
			if misattributed.Load() {
				t.Fatalf("import was not attributed to the origin as session and deliverer")
			}
			disc, reason := origin.isDisconnected()

			if tc.wantDrop {
				if !errors.Is(err, protocol.ErrSyncOriginRejected) || !disc || reason != p2p.DiscUselessPeer ||
					!dropped.Load() || !dl.IsUnproductive(origin.id) {
					t.Fatalf("validation verdict must drop origin: err=%v disc=%v reason=%v dropped=%v unproductive=%v",
						err, disc, reason, dropped.Load(), dl.IsUnproductive(origin.id))
				}
				return
			}

			if !errors.Is(err, vmerr.ErrVerifierInternal) || errors.Is(err, protocol.ErrSyncOriginRejected) {
				t.Fatalf("SynchroniseWith err = %v, want the local ErrVerifierInternal without ErrSyncOriginRejected", err)
			}
			if disc || dropped.Load() || dl.IsUnproductive(origin.id) {
				t.Fatalf("honest origin penalized on local ErrVerifierInternal: disconnected=%v (%v) dropped=%v unproductive=%v",
					disc, reason, dropped.Load(), dl.IsUnproductive(origin.id))
			}
			if peer, _, ok := dl.SelectSyncPeer(); !ok || peer.ID() != origin.id {
				t.Fatalf("honest origin must remain selectable for the retry session (ok=%v)", ok)
			}

			// Once the local condition clears, the next session with the SAME
			// origin imports the batch.
			failImport.Store(false)
			if err := dl.SynchroniseWith(ctx, origin); err != nil {
				t.Fatalf("retry session with the same origin: %v", err)
			}
			if head.Load() != 2 {
				t.Fatalf("retry session did not import the batch (head=%d)", head.Load())
			}
			if disc, _ := origin.isDisconnected(); disc || dropped.Load() || dl.IsUnproductive(origin.id) {
				t.Fatalf("honest origin penalized after retry: disconnected=%v dropped=%v unproductive=%v",
					disc, dropped.Load(), dl.IsUnproductive(origin.id))
			}
			if misattributed.Load() {
				t.Fatalf("retry import was not attributed to the origin as session and deliverer")
			}
		})
	}
}
