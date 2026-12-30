package wallet

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/zenon-network/go-zenon-v1/internal/types"
)

const (
	KeyFileVersion           = 1
	KeyFileCipherName        = "aes-256-gcm"
	KeyFileKDF               = "argon2.IDKey"
	Argon2Time        uint32 = 1
	Argon2Memory      uint32 = 65536
	Argon2Threads     uint8  = 4
	Argon2KeyLen      uint32 = 32
	Argon2SaltLen            = 16
	GCMNonceLen              = 12
	GCMTagLen                = 16
	KeyFileAAD               = "zenon"
)

var (
	ErrUnsupportedKeyFileVersion = errors.New("wallet: unsupported keyfile version")
	ErrUnsupportedCipher         = errors.New("wallet: unsupported keyfile cipher")
	ErrUnsupportedKDF            = errors.New("wallet: unsupported keyfile KDF")
	ErrInvalidNonceLength        = errors.New("wallet: invalid AES-GCM nonce length (must be 12 bytes)")
	ErrInvalidSaltLength         = errors.New("wallet: invalid Argon2id salt length (must be 16 bytes)")
	ErrInvalidCipherData         = errors.New("wallet: invalid keyfile cipherData")
	ErrDecryptFailed             = errors.New("wallet: keyfile decryption failed")
	ErrKeyFileAddressMismatch    = errors.New("wallet: decrypted baseAddress does not match keyfile baseAddress")
	ErrEmptyKeyFilePath          = errors.New("wallet: empty keyfile path")
	ErrInvalidHexBytes           = errors.New("wallet: invalid 0x-prefixed hex string")
)

// HexBytes encodes and decodes raw bytes as a "0x"-prefixed lowercase hex JSON string.
type HexBytes []byte

// MarshalJSON implements json.Marshaler.
func (h HexBytes) MarshalJSON() ([]byte, error) {
	out := make([]byte, len(h)*2+4)
	out[0] = '"'
	out[1] = '0'
	out[2] = 'x'
	hex.Encode(out[3:len(out)-1], h)
	out[len(out)-1] = '"'
	return out, nil
}

// UnmarshalJSON implements json.Unmarshaler.
func (h *HexBytes) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		*h = nil
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	if !strings.HasPrefix(s, "0x") && !strings.HasPrefix(s, "0X") {
		return ErrInvalidHexBytes
	}
	raw, err := hex.DecodeString(s[2:])
	if err != nil {
		return ErrInvalidHexBytes
	}
	*h = raw
	return nil
}

// Argon2Params stores the Argon2id salt parameter in a Zenon KeyFile.
type Argon2Params struct {
	Salt HexBytes `json:"salt"`
}

// CryptoData stores the AES-256-GCM ciphertext, nonce, and Argon2id parameters in a Zenon KeyFile.
// Field declaration order matches canonical on-disk keyfile JSON key order:
// cipherName, kdf, cipherData, nonce, argon2Params.
type CryptoData struct {
	CipherName   string       `json:"cipherName"`
	KDF          string       `json:"kdf"`
	CipherData   HexBytes     `json:"cipherData"`
	Nonce        HexBytes     `json:"nonce"`
	Argon2Params Argon2Params `json:"argon2Params"`
}

// KeyFile represents the on-disk JSON wallet file format (spec/03 §1.6, spec/04 §3.4).
// Field declaration order matches canonical on-disk keyfile JSON key order:
// Path, baseAddress, crypto, version, timestamp.
type KeyFile struct {
	Path        string        `json:"Path"`
	BaseAddress types.Address `json:"baseAddress"`
	Crypto      CryptoData    `json:"crypto"`
	Version     int           `json:"version"`
	Timestamp   int64         `json:"timestamp"`
}

// Encrypt encrypts ks's raw entropy into a KeyFile using the current Unix timestamp.
func (ks *KeyStore) Encrypt(password string) (*KeyFile, error) {
	return ks.EncryptAt(password, time.Now().Unix())
}

// deriveFileKey runs Argon2id and immediately releases its 64 MiB work area
// back to the runtime/OS: golang.org/x/crypto/argon2 does not clear its
// working buffers, and the final 1024-byte block alone yields the AES key via
// a single unkeyed BLAKE2b-256 hash. FreeOSMemory forces GC and scavenges
// unused spans (releasing pages rather than overwriting physical RAM in place),
// closing the post-Zeroize heap-dump exposure window.
func deriveFileKey(password, salt []byte) []byte {
	key := argon2.IDKey(password, salt, Argon2Time, Argon2Memory, Argon2Threads, Argon2KeyLen)
	debug.FreeOSMemory()
	return key
}

// EncryptAt encrypts ks's raw entropy into a KeyFile with an explicit Unix timestamp.
func (ks *KeyStore) EncryptAt(password string, timestamp int64) (*KeyFile, error) {
	if ks == nil {
		return nil, ErrKeyStoreLocked
	}
	ks.mu.RLock()
	if !isValidEntropyLength(len(ks.Entropy)) {
		ks.mu.RUnlock()
		return nil, ErrKeyStoreLocked
	}
	entCopy := make([]byte, len(ks.Entropy))
	copy(entCopy, ks.Entropy)
	baseAddr := ks.BaseAddress
	ks.mu.RUnlock()
	defer clear(entCopy)

	salt := make([]byte, Argon2SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	nonce := make([]byte, GCMNonceLen)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}

	pwBytes := []byte(password)
	defer clear(pwBytes)
	key := deriveFileKey(pwBytes, salt)
	clear(pwBytes)
	defer clear(key)

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	ciphertext := gcm.Seal(nil, nonce, entCopy, []byte(KeyFileAAD))

	return &KeyFile{
		BaseAddress: baseAddr,
		Crypto: CryptoData{
			Argon2Params: Argon2Params{Salt: salt},
			CipherData:   ciphertext,
			CipherName:   KeyFileCipherName,
			KDF:          KeyFileKDF,
			Nonce:        nonce,
		},
		Timestamp: timestamp,
		Version:   KeyFileVersion,
	}, nil
}

// ValidateHeader validates KeyFile metadata, cipher/KDF identifiers, 12-byte GCM nonce,
// and 16-byte Argon2id salt BEFORE running Argon2id (preventing slow CPU/RAM DoS on corrupt files).
func (kf *KeyFile) ValidateHeader() error {
	if kf == nil {
		return ErrInvalidCipherData
	}
	if kf.Version != KeyFileVersion {
		return ErrUnsupportedKeyFileVersion
	}
	if kf.Crypto.CipherName != KeyFileCipherName {
		return ErrUnsupportedCipher
	}
	if kf.Crypto.KDF != KeyFileKDF {
		return ErrUnsupportedKDF
	}
	if len(kf.Crypto.Nonce) != GCMNonceLen {
		return ErrInvalidNonceLength
	}
	if len(kf.Crypto.Argon2Params.Salt) != Argon2SaltLen {
		return ErrInvalidSaltLength
	}
	if len(kf.Crypto.CipherData) < GCMTagLen {
		return ErrInvalidCipherData
	}
	return nil
}

// Decrypt validates the KeyFile header (including 12-byte nonce before Argon2id),
// decrypts the entropy using Argon2id + AES-256-GCM (AAD="zenon"), reconstructs the KeyStore,
// and verifies that the derived BaseAddress matches kf.BaseAddress.
func (kf *KeyFile) Decrypt(password string) (*KeyStore, error) {
	if err := kf.ValidateHeader(); err != nil {
		return nil, err
	}

	pwBytes := []byte(password)
	defer clear(pwBytes)
	key := deriveFileKey(pwBytes, kf.Crypto.Argon2Params.Salt)
	clear(pwBytes)
	defer clear(key)

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	entropy, err := gcm.Open(nil, kf.Crypto.Nonce, kf.Crypto.CipherData, []byte(KeyFileAAD))
	if err != nil {
		return nil, ErrDecryptFailed
	}
	defer clear(entropy)

	ks, err := NewKeyStoreFromEntropy(entropy)
	if err != nil {
		return nil, err
	}
	if kf.BaseAddress != types.ZeroAddress && ks.BaseAddress != kf.BaseAddress {
		ks.Zeroize()
		return nil, ErrKeyFileAddressMismatch
	}
	return ks, nil
}

// Write atomically persists kf to path using a 0600 temp file (.keyfile-*.tmp),
// fsyncing file contents, renaming into place, and fsyncing the parent directory.
func (kf *KeyFile) Write(path string) error {
	if kf == nil {
		return ErrInvalidCipherData
	}
	if path == "" {
		path = kf.Path
	}
	if path == "" {
		return ErrEmptyKeyFilePath
	}

	cleanPath := filepath.Clean(path)
	dir := filepath.Dir(cleanPath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}

	toWrite := *kf
	toWrite.Path = cleanPath
	data, err := json.MarshalIndent(&toWrite, "", "    ")
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".keyfile-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(0600); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, cleanPath); err != nil {
		return err
	}
	cleanup = false

	dirFile, err := os.Open(dir)
	if err == nil {
		_ = dirFile.Sync()
		_ = dirFile.Close()
	}

	kf.Path = cleanPath
	return nil
}

// ReadKeyFile reads and unmarshals a Zenon KeyFile from disk.
func ReadKeyFile(path string) (*KeyFile, error) {
	if path == "" {
		return nil, ErrEmptyKeyFilePath
	}
	cleanPath := filepath.Clean(path)
	data, err := os.ReadFile(cleanPath)
	if err != nil {
		return nil, err
	}
	var kf KeyFile
	if err := json.Unmarshal(data, &kf); err != nil {
		return nil, err
	}
	kf.Path = cleanPath
	return &kf, nil
}
