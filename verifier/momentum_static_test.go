package verifier

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"testing"

	"github.com/zenon-network/go-zenon/chain/nom"
	"github.com/zenon-network/go-zenon/common/types"
)

// signedStaticMomentum returns an internally consistent momentum signed by a
// fresh key: the advertised hash matches the content and the signature
// verifies under the carried public key, so MomentumStatic accepts it.
func signedStaticMomentum(t *testing.T) *nom.Momentum {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	momentum := &nom.Momentum{
		Version:         1,
		ChainIdentifier: 1,
		PreviousHash:    types.NewHash([]byte("previous")),
		Height:          2,
		TimestampUnix:   1700000000,
		Data:            nil,
		Content:         nom.MomentumContent{},
		ChangesHash:     types.NewHash([]byte("changes")),
	}
	momentum.Hash = momentum.ComputeHash()
	momentum.PublicKey = public
	momentum.Signature = ed25519.Sign(private, momentum.Hash.Bytes())
	return momentum
}

// A public key whose length is not the ed25519 size is a deterministic
// property of the momentum's bytes: every node rejects the same bytes the
// same way. MomentumStatic must therefore classify it as a validation
// verdict (ErrMSignatureInvalid, matching the account-block verifier), not
// as ErrVerifierInternal, which is reserved for local or transient failures
// and is excluded from the protocol layer's rejection memory and peer
// quarantine.
func TestMomentumStatic_BadPublicKeyLength_IsValidationError(t *testing.T) {
	for _, length := range []int{1, 31, 33, 64} {
		t.Run(fmt.Sprintf("%d-byte-key", length), func(t *testing.T) {
			momentum := signedStaticMomentum(t)
			momentum.PublicKey = make(ed25519.PublicKey, length)

			err := MomentumStatic(momentum)
			if err == nil {
				t.Fatal("expected a rejection for a bad public-key length, got nil")
			}
			if !IsValidationError(err) {
				t.Fatalf("bad public-key length must be a validation error, got %v", err)
			}
			if !errors.Is(err, ErrMSignatureInvalid) {
				t.Fatalf("expected ErrMSignatureInvalid, got %v", err)
			}
			if errors.Is(err, ErrVerifierInternal) {
				t.Fatalf("a deterministic property of the bytes is not an internal failure: %v", err)
			}
		})
	}
}

// Controls: the neighbouring verdicts keep their meaning.
func TestMomentumStatic_BadPublicKeyLength_Controls(t *testing.T) {
	if err := MomentumStatic(signedStaticMomentum(t)); err != nil {
		t.Fatalf("a valid momentum must pass, got %v", err)
	}

	wrongSignature := signedStaticMomentum(t)
	wrongSignature.Signature = make([]byte, ed25519.SignatureSize)
	if err := MomentumStatic(wrongSignature); !errors.Is(err, ErrMSignatureInvalid) || !IsValidationError(err) {
		t.Fatalf("a well-formed but wrong signature must stay ErrMSignatureInvalid, got %v", err)
	}

	missingKey := signedStaticMomentum(t)
	missingKey.PublicKey = nil
	if err := MomentumStatic(missingKey); !errors.Is(err, ErrMPublicKeyMissing) {
		t.Fatalf("an empty public key must stay ErrMPublicKeyMissing, got %v", err)
	}

	missingSignature := signedStaticMomentum(t)
	missingSignature.Signature = nil
	if err := MomentumStatic(missingSignature); !errors.Is(err, ErrMSignatureMissing) {
		t.Fatalf("an empty signature must stay ErrMSignatureMissing, got %v", err)
	}
}
