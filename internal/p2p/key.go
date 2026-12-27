package p2p

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zenon-network/go-zenon-v1/internal/crypto"
)

// NetworkPrivateKeyFilename is the canonical filename under <DataPath> storing
// the shared secp256k1 node private key as 64 lowercase ASCII hex characters (spec/08 §1.1).
const NetworkPrivateKeyFilename = "network-private-key"

// PrivateKey holds a 32-byte secp256k1 node scalar and its derived 64-byte NodeID.
// Shared across Legacy DevP2P and Modern libp2p transports.
type PrivateKey struct {
	raw [32]byte
	id  NodeID
}

// GeneratePrivateKey generates a fresh cryptographically random secp256k1 node key.
func GeneratePrivateKey() (*PrivateKey, error) {
	var scalar [32]byte
	defer clear(scalar[:])

	for i := 0; i < 64; i++ {
		if _, err := rand.Read(scalar[:]); err != nil {
			return nil, fmt.Errorf("p2p: reading CSPRNG: %w", err)
		}
		pub65, err := crypto.ScalarBaseMult(scalar)
		if err != nil {
			continue
		}
		k := &PrivateKey{}
		k.raw = scalar
		copy(k.id[:], pub65[1:65])
		return k, nil
	}
	return nil, fmt.Errorf("%w: failed to sample valid secp256k1 scalar", ErrInvalidPrivateKey)
}

// PrivateKeyFromBytes constructs a PrivateKey from a 32-byte big-endian secp256k1 scalar.
func PrivateKeyFromBytes(b []byte) (*PrivateKey, error) {
	if len(b) != 32 {
		return nil, fmt.Errorf("%w: expected 32 bytes, got %d", ErrInvalidPrivateKey, len(b))
	}
	var scalar [32]byte
	copy(scalar[:], b)
	pub65, err := crypto.ScalarBaseMult(scalar)
	if err != nil {
		clear(scalar[:])
		return nil, fmt.Errorf("%w: %v", ErrInvalidPrivateKey, err)
	}
	k := &PrivateKey{raw: scalar}
	copy(k.id[:], pub65[1:65])
	clear(scalar[:])
	return k, nil
}

// PrivateKeyFromHex parses a 64-char ASCII hex secp256k1 private key (trimming
// surrounding whitespace/newlines).
func PrivateKeyFromHex(s string) (*PrivateKey, error) {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) != 64 {
		return nil, fmt.Errorf("%w: expected 64 hex chars, got %d", ErrInvalidPrivateKey, len(trimmed))
	}
	raw, err := hex.DecodeString(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidPrivateKey, err)
	}
	defer clear(raw)
	return PrivateKeyFromBytes(raw)
}

// LoadPrivateKey loads a PrivateKey from path without creating or overwriting it.
func LoadPrivateKey(path string) (*PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	defer clear(data)
	return PrivateKeyFromHex(string(data))
}

// SavePrivateKey atomically persists key to path with 0600 permissions as 64
// lowercase ASCII hex characters, fsyncing both file and parent directory.
func SavePrivateKey(path string, key *PrivateKey) error {
	if key == nil {
		return fmt.Errorf("%w: nil key", ErrInvalidPrivateKey)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("p2p: creating key directory: %w", err)
	}

	tmpFile, err := os.CreateTemp(dir, ".network-private-key-*.tmp")
	if err != nil {
		return fmt.Errorf("p2p: creating temp key file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("p2p: chmod temp key file: %w", err)
	}

	hexBuf := make([]byte, 64)
	hex.Encode(hexBuf, key.raw[:])
	defer clear(hexBuf)

	if _, err := tmpFile.Write(hexBuf); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("p2p: writing temp key file: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("p2p: syncing temp key file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("p2p: closing temp key file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("p2p: renaming key file: %w", err)
	}
	cleanup = false

	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// LoadOrGeneratePrivateKey loads the key at path if present, or generates and
// atomically persists a new key when path does not exist. Corrupt existing key
// files return an error rather than being overwritten.
func LoadOrGeneratePrivateKey(path string) (*PrivateKey, error) {
	key, err := LoadPrivateKey(path)
	if err == nil {
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key, err = GeneratePrivateKey()
	if err != nil {
		return nil, err
	}
	if err := SavePrivateKey(path, key); err != nil {
		key.Zeroize()
		return nil, err
	}
	return key, nil
}

// Bytes returns a copy of the 32-byte private scalar. Callers must clear their
// copy once done.
func (k *PrivateKey) Bytes() [32]byte {
	return k.raw
}

// Hex returns the 64-char lowercase hex representation of the private scalar.
func (k *PrivateKey) Hex() string {
	return hex.EncodeToString(k.raw[:])
}

// NodeID returns the 64-byte uncompressed secp256k1 public key (X || Y).
func (k *PrivateKey) NodeID() NodeID {
	return k.id
}

// PublicKey65 returns the 65-byte uncompressed secp256k1 public key (0x04 || X || Y).
func (k *PrivateKey) PublicKey65() [65]byte {
	return k.id.Uncompressed65()
}

// CompressedPublicKey33 returns the 33-byte compressed secp256k1 public key.
func (k *PrivateKey) CompressedPublicKey33() ([33]byte, error) {
	return k.id.Compressed33()
}

// Zeroize scrubs the secret scalar bytes in place.
func (k *PrivateKey) Zeroize() {
	if k == nil {
		return
	}
	clear(k.raw[:])
}
