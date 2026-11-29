package protocol_test

import (
	"errors"
	"testing"

	"github.com/zenon-network/go-zenon/chain/nom"
	"github.com/zenon-network/go-zenon/common"
	"github.com/zenon-network/go-zenon/protocol"
	"github.com/zenon-network/go-zenon/verifier"
	"github.com/zenon-network/go-zenon/zenon/mock"
)

// badKeyMomentum returns a momentum that passes every check MomentumStatic
// runs before the signature check (its advertised hash matches its content,
// and neither the hash nor the empty-key check covers the key) and fails
// only because its public key is not the ed25519 size. The key is truncated
// after signing: ComputeHash does not cover the public key, so the momentum
// stays internally consistent.
func badKeyMomentum(t *testing.T, momentum *nom.Momentum) *nom.Momentum {
	t.Helper()
	momentum.PublicKey = momentum.PublicKey[:31]
	return momentum
}

// A momentum with a malformed public-key length is rejected on a consensus
// check like any other invalid momentum: the rejection is typed and keeps
// its cause, nothing is rolled back, the serving peer is quarantined, and
// the same bytes are refused before any validation when offered again.
// Before the classification fix this case was reported as
// verifier.ErrVerifierInternal, which the protocol layer excludes from the
// rejection memory and the quarantine, so the same bytes could be
// re-served indefinitely.
func TestInsertChain_BadPublicKeyLengthSideChainIsRememberedAndQuarantinesThePeer(t *testing.T) {
	z := mock.NewMockZenon(t)
	defer z.StopPanic()
	z.InsertMomentumsTo(6)
	counting, bridge := newSideChainBridge(z)
	before := snapshotChain(t, z.Chain())

	target := momentumAt(t, z.Chain(), 5)
	head := badKeyMomentum(t, producerMomentum(t, z, target, 6))
	batch := append(detailedOf(head), invalidTail(head, 7)...)

	_, err := bridge.InsertChain(batch)
	var rejected *protocol.SideChainRejected
	if !errors.As(err, &rejected) {
		t.Fatalf("expected a SideChainRejected, got %v", err)
	}
	if !errors.Is(err, verifier.ErrMSignatureInvalid) {
		t.Fatalf("the rejection must keep the validation cause, got %v", err)
	}
	if errors.Is(err, verifier.ErrVerifierInternal) {
		t.Fatalf("a deterministic property of the bytes is not an internal failure: %v", err)
	}
	common.Expect(t, rejected.Momentum, head.Identifier())
	common.Expect(t, counting.rollbacks, 0)
	expectChainEquals(t, z.Chain(), before)
	expectQuarantinedBy(t, bridge, err, true)

	_, err = bridge.InsertChain(batch)
	if !errors.Is(err, protocol.ErrSideChainKnownInvalid) {
		t.Fatalf("expected the same bytes to be refused as known invalid, got %v", err)
	}
	expectQuarantinedBy(t, bridge, err, true)
	common.Expect(t, counting.rollbacks, 0)
	expectChainEquals(t, z.Chain(), before)
}

// The same classification holds on the extension path: a bad-key candidate
// following a committed valid prefix is a typed rejection with its
// validation cause, the prefix stays, the serving peer is quarantined, and
// the bytes are remembered.
func TestInsertChain_BadPublicKeyLengthExtensionIsRememberedAndQuarantinesThePeer(t *testing.T) {
	z := mock.NewMockZenon(t)
	defer z.StopPanic()
	z.InsertMomentumsTo(6)
	extension := buildFork(t, z, 6, 7, 1)
	_, bridge := newSideChainBridge(z)

	invalid := badKeyMomentum(t, producerMomentum(t, z, extension[0].Momentum, 8))
	batch := append(extension, detailedOf(invalid)...)

	index, err := bridge.InsertChain(batch)
	var rejected *protocol.SideChainRejected
	if !errors.As(err, &rejected) {
		t.Fatalf("expected a SideChainRejected, got %v", err)
	}
	if !errors.Is(err, verifier.ErrMSignatureInvalid) {
		t.Fatalf("the rejection must keep the validation cause, got %v", err)
	}
	if errors.Is(err, verifier.ErrVerifierInternal) {
		t.Fatalf("a deterministic property of the bytes is not an internal failure: %v", err)
	}
	common.Expect(t, index, 1)
	common.Expect(t, rejected.Momentum, invalid.Identifier())
	expectFrontierAt(t, z.Chain(), extension[0].Momentum)
	expectQuarantinedBy(t, bridge, err, true)

	_, err = bridge.InsertChain(batch)
	if !errors.Is(err, protocol.ErrSideChainKnownInvalid) {
		t.Fatalf("expected the same bytes to be refused as known invalid, got %v", err)
	}
	expectQuarantinedBy(t, bridge, err, true)
	expectFrontierAt(t, z.Chain(), extension[0].Momentum)
}
