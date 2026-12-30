package protocol_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/protocol"
	"github.com/zenon-network/go-zenon-v1/internal/protocol/pipeline"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// LUP-188 / #51: NewReorgManager and NewProtocolManager must not construct a
// momentum importer that silently skips producer authentication.

// depthSealVerifier reports a distinctive MaxReorgDepth so tests can prove the
// configured verifier (not the engine default of 30) is wired in. Its methods
// dereference the receiver, so a typed-nil *depthSealVerifier panics if any
// method is ever invoked on it.
type depthSealVerifier struct{ depth uint64 }

func (v *depthSealVerifier) VerifySeal(*chain.MomentumStore, *nom.Momentum) error {
	_ = v.depth
	return nil
}

func (v *depthSealVerifier) MaxReorgDepth(uint64, uint64) uint64 { return v.depth }

// countingRejectSealVerifier rejects every momentum's producer and counts how
// often it was consulted.
type countingRejectSealVerifier struct{ calls *atomic.Int32 }

func (v countingRejectSealVerifier) VerifySeal(*chain.MomentumStore, *nom.Momentum) error {
	v.calls.Add(1)
	return engine.ErrMProducerInvalid
}

func (countingRejectSealVerifier) MaxReorgDepth(frontier, finalized uint64) uint64 {
	return engine.EffectiveMaxReorgDepth(frontier, finalized)
}

const (
	sealTestDepth    uint64 = 7
	sealTestFrontier uint64 = 1_000
)

type sealCase struct {
	name      string
	seal      engine.SealVerifier
	wantErr   error
	wantDepth uint64 // EffectiveMaxReorgDepth(sealTestFrontier, 0) on success
}

func sealConstructorCases() []sealCase {
	var typedNil *depthSealVerifier
	defaultDepth := engine.EffectiveMaxReorgDepth(sealTestFrontier, 0)
	return []sealCase{
		{name: "nil verifier", seal: nil, wantErr: engine.ErrSealVerifierRequired},
		{name: "typed-nil verifier", seal: typedNil, wantErr: engine.ErrSealVerifierRequired},
		{name: "value verifier", seal: nopSealVerifier{}, wantDepth: defaultDepth},
		{name: "pointer verifier", seal: &depthSealVerifier{depth: sealTestDepth}, wantDepth: sealTestDepth},
	}
}

func TestNewReorgManagerRequiresSealVerifier(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()

	for _, tc := range sealConstructorCases() {
		t.Run(tc.name, func(t *testing.T) {
			rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
				MomentumPool: env.mp,
				NomStore:     env.nomStore,
				MomentumVM:   env.mvm,
				SealVerifier: tc.seal,
				Params:       env.params,
				Clock:        env.clock,
			})
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("NewReorgManager err = %v, want %v", err, tc.wantErr)
				}
				if rm != nil {
					t.Fatalf("NewReorgManager returned a non-nil ReorgManager alongside error %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewReorgManager: %v", err)
			}
			if got := rm.EffectiveMaxReorgDepth(sealTestFrontier, 0); got != tc.wantDepth {
				t.Fatalf("EffectiveMaxReorgDepth = %d, want %d", got, tc.wantDepth)
			}
		})
	}
}

// funcSealVerifier and mapSealVerifier have uncomparable dynamic types: `==`
// on two SealVerifier interfaces holding them panics at run time.
type funcSealVerifier func(*nom.Momentum) error

func (f funcSealVerifier) VerifySeal(_ *chain.MomentumStore, m *nom.Momentum) error { return f(m) }
func (funcSealVerifier) MaxReorgDepth(frontier, finalized uint64) uint64 {
	return engine.EffectiveMaxReorgDepth(frontier, finalized)
}

type mapSealVerifier map[uint64]struct{}

func (mapSealVerifier) VerifySeal(*chain.MomentumStore, *nom.Momentum) error { return nil }
func (mapSealVerifier) MaxReorgDepth(frontier, finalized uint64) uint64 {
	return engine.EffectiveMaxReorgDepth(frontier, finalized)
}

// TestNewReorgManagerRequiresPipelineSealPolicyMatch closes the bypasses where
// a ReorgManager and the Pipeline it routes frontier extensions through
// disagree about seal verification. Frontier extensions are committed by the
// Pipeline's verifier, while side-chain pre-rollback checks and MaxReorgDepth
// use the ReorgManager's, so any disagreement lets one path accept what the
// other rejects.
func TestNewReorgManagerRequiresPipelineSealPolicyMatch(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()

	newPipe := func(t *testing.T, seal engine.SealVerifier) *pipeline.Pipeline {
		t.Helper()
		p, err := pipeline.New(pipeline.Config{
			MomentumPool: env.mp,
			NomStore:     env.nomStore,
			MomentumVM:   env.mvm,
			SealVerifier: seal,
			Params:       env.params,
			Clock:        env.clock,
		})
		if err != nil {
			t.Fatalf("pipeline.New: %v", err)
		}
		return p
	}
	var calls atomic.Int32
	verifier := &depthSealVerifier{depth: sealTestDepth}
	twin := &depthSealVerifier{depth: sealTestDepth} // same type and contents, different instance
	rejecter := countingRejectSealVerifier{calls: &calls}
	fnV := funcSealVerifier(func(*nom.Momentum) error { return nil })
	fnOther := funcSealVerifier(func(*nom.Momentum) error { return engine.ErrMProducerInvalid })
	mapV := mapSealVerifier{1: {}}
	mapOther := mapSealVerifier{1: {}}

	securePipe := newPipe(t, verifier)
	zeroPipe := &pipeline.Pipeline{} // uninitialized pipeline with nil sealVerifier
	rejectPipe := newPipe(t, rejecter)
	funcPipe := newPipe(t, fnV)
	mapPipe := newPipe(t, mapV)

	cases := []struct {
		name    string
		seal    engine.SealVerifier
		pipe    *pipeline.Pipeline
		wantErr error // nil: accepted
	}{
		{name: "verifying reorg, zero-value pipeline with nil verifier", seal: verifier, pipe: zeroPipe, wantErr: protocol.ErrPipelineSealVerifierMismatch},
		{name: "distinct verifier instance of the same type", seal: twin, pipe: securePipe, wantErr: protocol.ErrPipelineSealVerifierMismatch},
		{name: "rejecting reorg verifier, accepting pipeline verifier", seal: rejecter, pipe: securePipe, wantErr: protocol.ErrPipelineSealVerifierMismatch},
		{name: "accepting reorg verifier, rejecting pipeline verifier", seal: verifier, pipe: rejectPipe, wantErr: protocol.ErrPipelineSealVerifierMismatch},
		// Funcs cannot be proven identical, so even a shared func verifier
		// fails closed (and must not panic).
		{name: "shared func verifier", seal: fnV, pipe: funcPipe, wantErr: protocol.ErrPipelineSealVerifierMismatch},
		{name: "different func verifiers", seal: fnOther, pipe: funcPipe, wantErr: protocol.ErrPipelineSealVerifierMismatch},
		{name: "distinct maps with equal contents", seal: mapOther, pipe: mapPipe, wantErr: protocol.ErrPipelineSealVerifierMismatch},
		{name: "func reorg verifier, map pipeline verifier", seal: fnV, pipe: mapPipe, wantErr: protocol.ErrPipelineSealVerifierMismatch},
		{name: "shared pointer verifier", seal: verifier, pipe: securePipe},
		{name: "equal value verifier", seal: countingRejectSealVerifier{calls: &calls}, pipe: rejectPipe},
		{name: "shared map verifier", seal: mapV, pipe: mapPipe},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rm, err := protocol.NewReorgManager(protocol.ReorgConfig{
				MomentumPool: env.mp,
				NomStore:     env.nomStore,
				MomentumVM:   env.mvm,
				SealVerifier: tc.seal,
				Pipeline:     tc.pipe,
				Params:       env.params,
				Clock:        env.clock,
			})
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) || rm != nil {
					t.Fatalf("NewReorgManager = (%v, %v), want (nil, %v)", rm, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewReorgManager: %v", err)
			}
		})
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("constructing ReorgManagers consulted a SealVerifier %d times, want 0", n)
	}
}

// TestReorgManagerFrontierExtensionUsesSharedVerifier is the end-to-end
// regression for two disagreeing non-nil verifiers: a frontier extension is
// committed by the Pipeline, so a ReorgManager whose SealVerifier rejects the
// batch must never be paired with a Pipeline whose verifier accepts it.
func TestReorgManagerFrontierExtensionUsesSharedVerifier(t *testing.T) {
	newPipe := func(t *testing.T, env *protoTestEnv, seal engine.SealVerifier) *pipeline.Pipeline {
		t.Helper()
		p, err := pipeline.New(pipeline.Config{
			MomentumPool: env.mp,
			NomStore:     env.nomStore,
			HotCache:     env.hotCache,
			MomentumVM:   env.mvm,
			SealVerifier: seal,
			Params:       env.params,
			Clock:        env.clock,
		})
		if err != nil {
			t.Fatalf("pipeline.New: %v", err)
		}
		return p
	}
	newRM := func(env *protoTestEnv, seal engine.SealVerifier, pipe *pipeline.Pipeline) (*protocol.ReorgManager, error) {
		return protocol.NewReorgManager(protocol.ReorgConfig{
			MomentumPool: env.mp,
			NomStore:     env.nomStore,
			AccountPool:  env.ap,
			MomentumVM:   env.mvm,
			SealVerifier: seal,
			Pipeline:     pipe,
			Params:       env.params,
			Clock:        env.clock,
		})
	}

	t.Run("disagreeing verifiers are refused", func(t *testing.T) {
		env := newProtoTestEnv(t, nil)
		defer env.close()
		var calls atomic.Int32
		rejecter := countingRejectSealVerifier{calls: &calls}
		accepter := &depthSealVerifier{depth: sealTestDepth}

		rm, err := newRM(env, rejecter, newPipe(t, env, accepter))
		if !errors.Is(err, protocol.ErrPipelineSealVerifierMismatch) || rm != nil {
			// Before LUP-188's policy check this succeeded and ApplyBatch
			// committed the batch below through the accepting Pipeline.
			if rm != nil {
				batch := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 2, 10)
				out, aerr := rm.ApplyBatch(context.Background(), makeNodeID(5201), batch)
				t.Logf("ApplyBatch through mismatched pipeline: imported=%d err=%v height=%d", out.Imported, aerr, env.mp.Height())
			}
			t.Fatalf("NewReorgManager(reject, pipeline(accept)) = (%v, %v), want (nil, ErrPipelineSealVerifierMismatch)", rm, err)
		}
		if rm, err := newRM(env, accepter, newPipe(t, env, rejecter)); !errors.Is(err, protocol.ErrPipelineSealVerifierMismatch) || rm != nil {
			t.Fatalf("NewReorgManager(accept, pipeline(reject)) = (%v, %v), want (nil, ErrPipelineSealVerifierMismatch)", rm, err)
		}
	})

	t.Run("shared rejecting verifier rejects the frontier extension", func(t *testing.T) {
		env := newProtoTestEnv(t, nil)
		defer env.close()
		var calls atomic.Int32
		rejecter := countingRejectSealVerifier{calls: &calls}
		pipe := newPipe(t, env, rejecter)
		rm, err := newRM(env, pipe.SealVerifier(), pipe)
		if err != nil {
			t.Fatalf("NewReorgManager: %v", err)
		}
		batch := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 2, 10)
		peer := makeNodeID(5202)
		if _, err := rm.ApplyBatch(context.Background(), peer, batch); !errors.Is(err, vmerr.ErrMProducerInvalid) {
			t.Fatalf("ApplyBatch err = %v, want ErrMProducerInvalid", err)
		}
		if calls.Load() == 0 {
			t.Fatalf("shared SealVerifier was never consulted")
		}
		if h := env.mp.Height(); h != 1 {
			t.Fatalf("frontier height = %d after rejected extension, want 1", h)
		}
		if !rm.Quarantine().IsQuarantined(peer) {
			t.Fatalf("peer delivering unauthenticated momentums was not quarantined")
		}
	})

	t.Run("shared accepting verifier imports the frontier extension", func(t *testing.T) {
		env := newProtoTestEnv(t, nil)
		defer env.close()
		accepter := &depthSealVerifier{depth: sealTestDepth}
		rm, err := newRM(env, accepter, newPipe(t, env, accepter))
		if err != nil {
			t.Fatalf("NewReorgManager: %v", err)
		}
		batch := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 2, 10)
		out, err := rm.ApplyBatch(context.Background(), makeNodeID(5203), batch)
		if err != nil {
			t.Fatalf("ApplyBatch: %v", err)
		}
		if out.Imported != len(batch) || env.mp.Height() != 3 {
			t.Fatalf("Imported=%d height=%d, want %d/3", out.Imported, env.mp.Height(), len(batch))
		}
		if got := rm.EffectiveMaxReorgDepth(sealTestFrontier, 0); got != sealTestDepth {
			t.Fatalf("EffectiveMaxReorgDepth = %d, want %d", got, sealTestDepth)
		}
	})
}

func TestNewProtocolManagerRequiresSealVerifier(t *testing.T) {
	env := newProtoTestEnv(t, nil)
	defer env.close()

	for _, tc := range sealConstructorCases() {
		t.Run(tc.name, func(t *testing.T) {
			pm, err := protocol.NewProtocolManager(protocol.ManagerConfig{
				MomentumPool: env.mp,
				NomStore:     env.nomStore,
				AccountPool:  env.ap,
				Supervisor:   env.sup,
				MomentumVM:   env.mvm,
				SealVerifier: tc.seal,
				Params:       env.params,
				Clock:        env.clock,
			})
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("NewProtocolManager err = %v, want %v", err, tc.wantErr)
				}
				if pm != nil {
					t.Fatalf("NewProtocolManager returned a non-nil ProtocolManager alongside error %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewProtocolManager: %v", err)
			}
			// The Pipeline and the ReorgManager share one verifier policy.
			if !engine.SameSealVerifier(pm.Pipeline().SealVerifier(), tc.seal) {
				t.Fatalf("Pipeline().SealVerifier = %#v, want the configured %#v", pm.Pipeline().SealVerifier(), tc.seal)
			}
			if got := pm.ReorgManager().EffectiveMaxReorgDepth(sealTestFrontier, 0); got != tc.wantDepth {
				t.Fatalf("ReorgManager().EffectiveMaxReorgDepth = %d, want %d", got, tc.wantDepth)
			}
		})
	}

	if _, err := protocol.NewProtocolManager(protocol.ManagerConfig{SealVerifier: &depthSealVerifier{}}); !errors.Is(err, protocol.ErrManagerNotConfigured) {
		t.Fatalf("NewProtocolManager with empty config err = %v, want ErrManagerNotConfigured", err)
	}
}

// TestProtocolManagerImportEnforcesSealVerifier proves the SealVerifier given
// to NewProtocolManager is consulted when a peer's batch is imported.
func TestProtocolManagerImportEnforcesSealVerifier(t *testing.T) {
	newPM := func(t *testing.T, env *protoTestEnv, seal engine.SealVerifier) *protocol.ProtocolManager {
		t.Helper()
		pm, err := protocol.NewProtocolManager(protocol.ManagerConfig{
			MomentumPool: env.mp,
			NomStore:     env.nomStore,
			HotCache:     env.hotCache,
			AccountPool:  env.ap,
			Supervisor:   env.sup,
			MomentumVM:   env.mvm,
			SealVerifier: seal,
			Params:       env.params,
			Clock:        env.clock,
		})
		if err != nil {
			t.Fatalf("NewProtocolManager: %v", err)
		}
		return pm
	}

	t.Run("rejecting verifier", func(t *testing.T) {
		env := newProtoTestEnv(t, nil)
		defer env.close()
		var calls atomic.Int32
		pm := newPM(t, env, countingRejectSealVerifier{calls: &calls})

		batch := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 2, 10)
		peer := makeNodeID(5101)
		_, err := pm.ReorgManager().ApplyBatch(context.Background(), peer, batch)
		if !errors.Is(err, vmerr.ErrMProducerInvalid) {
			t.Fatalf("ApplyBatch err = %v, want ErrMProducerInvalid", err)
		}
		if calls.Load() == 0 {
			t.Fatalf("SealVerifier was never consulted during import")
		}
		if h := env.mp.Height(); h != 1 {
			t.Fatalf("frontier height = %d after rejected import, want 1", h)
		}
		if !pm.ReorgManager().Quarantine().IsQuarantined(peer) {
			t.Fatalf("peer delivering unauthenticated momentums was not quarantined")
		}
	})

	t.Run("accepting test verifier control", func(t *testing.T) {
		env := newProtoTestEnv(t, nil)
		defer env.close()
		pm := newPM(t, env, nopSealVerifier{})

		batch := buildForkChain(t, env.producer, env.params.ChainIdentifier(), env.genesis, 2, 10)
		out, err := pm.ReorgManager().ApplyBatch(context.Background(), makeNodeID(5102), batch)
		if err != nil {
			t.Fatalf("ApplyBatch with nopSealVerifier: %v", err)
		}
		if out.Imported != len(batch) || env.mp.Height() != 3 {
			t.Fatalf("nopSealVerifier import: Imported=%d height=%d, want %d/3", out.Imported, env.mp.Height(), len(batch))
		}
	})
}
