package wallet

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Official Zenon devnet-keygen 24-word mnemonic from spec/08 §4.2.
const devnetMnemonic = "abstract affair idle position alien fluid board ordinary exist afraid chapter wood wood guide sun walnut crew perfect place firm poverty model side million"

func TestKeyStoreDevnetMnemonicDerivationAndZeroize(t *testing.T) {
	t.Parallel()

	ks, err := NewKeyStoreFromMnemonic(devnetMnemonic)
	if err != nil {
		t.Fatalf("NewKeyStoreFromMnemonic(devnet): %v", err)
	}
	if len(ks.Entropy) != DefaultEntropyBytes || len(ks.Seed) != 64 {
		t.Fatalf("unexpected entropy/seed lengths: %d / %d", len(ks.Entropy), len(ks.Seed))
	}
	if ks.Mnemonic() != devnetMnemonic {
		t.Fatalf("mnemonic mismatch")
	}
	mnemCopy := ks.MnemonicBytes()
	if string(mnemCopy) != devnetMnemonic {
		t.Fatalf("MnemonicBytes mismatch")
	}
	clear(mnemCopy)

	// Derive accounts 0..9 (matching devnet-keygen spec/08 §4.2), all distinct user addresses.
	seen := make(map[types.Address]uint32, 10)
	var kp9 *KeyPair
	for i := uint32(0); i < 10; i++ {
		kp, err := ks.DeriveForIndexPath(i)
		if err != nil {
			t.Fatalf("DeriveForIndexPath(%d): %v", i, err)
		}
		if !kp.Address.IsUserAddress() || kp.Address.IsEmbeddedAddress() || kp.Address.IsZero() {
			t.Fatalf("index %d produced invalid user address %s", i, kp.Address)
		}
		if prev, dup := seen[kp.Address]; dup {
			t.Fatalf("duplicate address at index %d and %d", prev, i)
		}
		seen[kp.Address] = i
		if i == 0 && kp.Address != ks.BaseAddress {
			t.Fatalf("BaseAddress %s != index 0 address %s", ks.BaseAddress, kp.Address)
		}

		// Sign & verify round-trip
		msg := []byte("zenon devnet momentum")
		sig, err := kp.Sign(msg)
		if err != nil {
			t.Fatalf("Sign[%d]: %v", i, err)
		}
		if !kp.Verify(msg, sig[:]) {
			t.Fatalf("Verify[%d] rejected valid signature", i)
		}
		if i == 9 {
			kp9 = kp
		} else {
			kp.Zeroize()
		}
	}

	// FindAddress locates index 9 and rejects an address absent from 0..127.
	found, idx, err := ks.FindAddress(kp9.Address, MaxSearchIndex)
	if err != nil || idx != 9 || found.Address != kp9.Address {
		t.Fatalf("FindAddress(9) = (%v, %d, %v)", found, idx, err)
	}
	found.Zeroize()
	kp9.Zeroize()

	if _, _, err := ks.FindAddress(types.PillarContract, 16); !errors.Is(err, ErrAddressNotFound) {
		t.Fatalf("FindAddress(missing) err = %v, want %v", err, ErrAddressNotFound)
	}

	// P0-06: Verify all 5 valid BIP-39 entropy lengths (16, 20, 24, 28, 32 bytes -> 12/15/18/21/24 words)
	// work in KeyStore and invalid lengths fail.
	for _, entLen := range []int{16, 20, 24, 28, 32} {
		ent := bytes.Repeat([]byte{byte(0x20 + entLen)}, entLen)
		ksN, err := NewKeyStoreFromEntropy(ent)
		if err != nil {
			t.Fatalf("%d-byte entropy KeyStore failed: %v", entLen, err)
		}
		mnemB := ksN.MnemonicBytes()
		ksFromBytes, err := NewKeyStoreFromMnemonicBytes(mnemB)
		clear(mnemB)
		if err != nil {
			t.Fatalf("%d-byte NewKeyStoreFromMnemonicBytes failed: %v", entLen, err)
		}
		if ksFromBytes.BaseAddress != ksN.BaseAddress || !bytes.Equal(ksFromBytes.Seed, ksN.Seed) {
			t.Fatalf("%d-byte mnemonic round-trip diverged", entLen)
		}
		ksFromBytes.Zeroize()
		ksN.Zeroize()
	}
	for _, badLen := range []int{0, 12, 15, 17, 22, 31, 36} {
		if _, err := NewKeyStoreFromEntropy(make([]byte, badLen)); !errors.Is(err, ErrInvalidEntropyLength) {
			t.Fatalf("%d-byte entropy err = %v, want %v", badLen, err, ErrInvalidEntropyLength)
		}
	}

	// Verify Zeroize scrubs backing arrays in place (Entropy, Seed, mnemonicBuf, and derived KeyPair.Private)!
	kpDerived, err := ks.GetKeyPair(0)
	if err != nil {
		t.Fatalf("GetKeyPair(0): %v", err)
	}
	kpDerived2, err := ks.DeriveForIndex(0)
	if err != nil || kpDerived2.Address != kpDerived.Address {
		t.Fatalf("DeriveForIndex(0) = (%v, %v)", kpDerived2, err)
	}
	kpDerived2.Zeroize()

	privBacking := kpDerived.Private
	kpDerived.Zeroize()
	for i, b := range privBacking {
		if b != 0 {
			t.Fatalf("KeyPair.Private backing byte %d not zeroized: %#x", i, b)
		}
	}
	if kpDerived.Private != nil {
		t.Fatal("KeyPair.Zeroize did not nil Private slice")
	}

	entBacking := ks.Entropy
	seedBacking := ks.Seed
	mnemBacking := ks.mnemonicBuf
	if len(mnemBacking) == 0 || string(mnemBacking) != devnetMnemonic {
		t.Fatalf("mnemonicBuf not populated properly")
	}
	ks.Zeroize()
	for i, b := range entBacking {
		if b != 0 {
			t.Fatalf("Entropy backing byte %d not zeroized: %#x", i, b)
		}
	}
	for i, b := range seedBacking {
		if b != 0 {
			t.Fatalf("Seed backing byte %d not zeroized: %#x", i, b)
		}
	}
	for i, b := range mnemBacking {
		if b != 0 {
			t.Fatalf("mnemonicBuf backing byte %d not zeroized: %#x", i, b)
		}
	}
	if ks.BaseAddress != types.ZeroAddress || ks.Mnemonic() != "" || ks.MnemonicBytes() != nil || ks.mnemonicBuf != nil {
		t.Fatal("Zeroize did not clear BaseAddress/Mnemonic/mnemonicBuf")
	}
	if _, err := ks.DeriveForIndexPath(0); !errors.Is(err, ErrKeyStoreLocked) {
		t.Fatalf("DeriveForIndexPath after Zeroize err = %v, want %v", err, ErrKeyStoreLocked)
	}
	if _, err := ks.DeriveForIndex(0); !errors.Is(err, ErrKeyStoreLocked) {
		t.Fatalf("DeriveForIndex after Zeroize err = %v, want %v", err, ErrKeyStoreLocked)
	}
	if _, err := ks.GetKeyPair(0); !errors.Is(err, ErrKeyStoreLocked) {
		t.Fatalf("GetKeyPair after Zeroize err = %v, want %v", err, ErrKeyStoreLocked)
	}
	var emptyKS KeyStore
	if _, err := emptyKS.GetKeyPair(0); !errors.Is(err, ErrKeyStoreLocked) {
		t.Fatalf("empty KeyStore GetKeyPair err = %v, want %v", err, ErrKeyStoreLocked)
	}
}

func TestKeyFileEncryptDecryptSchemaAtomicWriteAndFastReject(t *testing.T) {
	t.Parallel()

	ks, err := NewKeyStoreFromMnemonic(devnetMnemonic)
	if err != nil {
		t.Fatal(err)
	}
	defer ks.Zeroize()

	const password = "devnet"
	const ts int64 = 1700000000

	kf, err := ks.EncryptAt(password, ts)
	if err != nil {
		t.Fatalf("EncryptAt: %v", err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "devnet-wallet.json")
	if err := kf.Write(path); err != nil {
		t.Fatalf("KeyFile.Write: %v", err)
	}

	// Verify 0600 permissions and no leftover .keyfile-*.tmp files.
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Fatalf("keyfile permissions = %o, want 0600", perm)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "devnet-wallet.json" {
		t.Fatalf("unexpected files in dir after atomic write: %v (err=%v)", entries, err)
	}

	// Verify exact JSON schema, 4-space indent, canonical key order, and NO trailing newline (P0-12).
	rawJSON, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(rawJSON) == 0 || rawJSON[len(rawJSON)-1] == '\n' {
		t.Fatalf("P0-12: keyfile must not have trailing newline, got tail %q", rawJSON[max(0, len(rawJSON)-4):])
	}
	if bytes.Contains(rawJSON, []byte("\t")) {
		t.Fatal("P0-12: keyfile must use 4-space indentation, not tabs")
	}
	if !bytes.Contains(rawJSON, []byte("\n    \"Path\":")) || !bytes.Contains(rawJSON, []byte("\n        \"cipherName\":")) {
		t.Fatalf("P0-12: unexpected indentation in keyfile:\n%s", string(rawJSON))
	}
	// Verify exact top-level key order: Path, baseAddress, crypto, version, timestamp
	assertKeyOrder := func(doc []byte, keys []string) {
		t.Helper()
		prev := -1
		for _, k := range keys {
			needle := []byte("\"" + k + "\":")
			idx := bytes.Index(doc, needle)
			if idx < 0 {
				t.Fatalf("missing key %q in keyfile JSON:\n%s", k, string(doc))
			}
			if idx <= prev {
				t.Fatalf("key %q out of canonical order in keyfile JSON:\n%s", k, string(doc))
			}
			prev = idx
		}
	}
	assertKeyOrder(rawJSON, []string{"Path", "baseAddress", "crypto", "version", "timestamp"})
	assertKeyOrder(rawJSON, []string{"cipherName", "kdf", "cipherData", "nonce", "argon2Params", "salt"})

	var schemaCheck map[string]any
	if err := json.Unmarshal(rawJSON, &schemaCheck); err != nil {
		t.Fatalf("invalid keyfile JSON: %v", err)
	}
	cryptoMap, ok := schemaCheck["crypto"].(map[string]any)
	if !ok {
		t.Fatal("crypto field is not a JSON object")
	}
	if cryptoMap["cipherName"] != "aes-256-gcm" || cryptoMap["kdf"] != "argon2.IDKey" {
		t.Fatalf("unexpected cipherName/kdf: %v", cryptoMap)
	}

	// ReadKeyFile + Decrypt round-trip
	loaded, err := ReadKeyFile(path)
	if err != nil {
		t.Fatalf("ReadKeyFile: %v", err)
	}
	decrypted, err := loaded.Decrypt(password)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	defer decrypted.Zeroize()
	if !bytes.Equal(decrypted.Entropy, ks.Entropy) ||
		!bytes.Equal(decrypted.Seed, ks.Seed) ||
		decrypted.Mnemonic() != ks.Mnemonic() ||
		decrypted.BaseAddress != ks.BaseAddress {
		t.Fatal("decrypted KeyStore does not match original")
	}

	// P0-06: Verify non-16/32 valid BIP-39 entropy lengths (20, 24, 28 bytes) round-trip through KeyFile Encrypt/Decrypt!
	for _, entLen := range []int{20, 24, 28} {
		ent := bytes.Repeat([]byte{byte(0x50 + entLen)}, entLen)
		ksLen, err := NewKeyStoreFromEntropy(ent)
		if err != nil {
			t.Fatalf("NewKeyStoreFromEntropy(%d): %v", entLen, err)
		}
		kfLen, err := ksLen.EncryptAt(password, ts)
		if err != nil {
			ksLen.Zeroize()
			t.Fatalf("EncryptAt(%d): %v", entLen, err)
		}
		decLen, err := kfLen.Decrypt(password)
		if err != nil {
			ksLen.Zeroize()
			t.Fatalf("Decrypt(%d): %v", entLen, err)
		}
		if !bytes.Equal(decLen.Entropy, ent) || decLen.BaseAddress != ksLen.BaseAddress || decLen.Mnemonic() != ksLen.Mnemonic() {
			ksLen.Zeroize()
			decLen.Zeroize()
			t.Fatalf("KeyFile round-trip mismatch for %d-byte entropy", entLen)
		}
		ksLen.Zeroize()
		decLen.Zeroize()
	}

	// Wrong password fails
	if _, err := loaded.Decrypt("wrong-password"); !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("wrong password err = %v, want %v", err, ErrDecryptFailed)
	}

	// Zero BaseAddress is accepted (go-zenon parity for keyfiles without baseAddress),
	// while a non-zero mismatched BaseAddress fails (and never returns a non-nil KeyStore).
	zeroAddrKF := *loaded
	zeroAddrKF.BaseAddress = types.ZeroAddress
	if decZero, err := zeroAddrKF.Decrypt(password); err != nil || decZero == nil {
		t.Fatalf("ZeroAddress baseAddress = (%v, %v), want valid KeyStore", decZero, err)
	} else {
		decZero.Zeroize()
	}
	badAddrKF := *loaded
	badAddrKF.BaseAddress = types.PillarContract
	if gotKS, err := badAddrKF.Decrypt(password); !errors.Is(err, ErrKeyFileAddressMismatch) || gotKS != nil {
		t.Fatalf("address mismatch = (%v, %v), want (nil, %v)", gotKS, err, ErrKeyFileAddressMismatch)
	}

	// Bad-nonce MUST fail BEFORE running Argon2id (fast rejection < 20ms)!
	badNonceKF := *loaded
	badNonceKF.Crypto.Nonce = HexBytes{1, 2, 3, 4}
	start := time.Now()
	if _, err := badNonceKF.Decrypt(password); !errors.Is(err, ErrInvalidNonceLength) {
		t.Fatalf("bad nonce err = %v, want %v", err, ErrInvalidNonceLength)
	}
	if elapsed := time.Since(start); elapsed > 20*time.Millisecond {
		t.Fatalf("bad nonce took %v; expected fast pre-Argon2id rejection", elapsed)
	}

	// Other header rejections before Argon2id
	badSaltKF := *loaded
	badSaltKF.Crypto.Argon2Params.Salt = HexBytes{1, 2, 3}
	if _, err := badSaltKF.Decrypt(password); !errors.Is(err, ErrInvalidSaltLength) {
		t.Fatalf("bad salt err = %v, want %v", err, ErrInvalidSaltLength)
	}
	badVerKF := *loaded
	badVerKF.Version = 2
	if _, err := badVerKF.Decrypt(password); !errors.Is(err, ErrUnsupportedKeyFileVersion) {
		t.Fatalf("bad version err = %v, want %v", err, ErrUnsupportedKeyFileVersion)
	}
	badCipherKF := *loaded
	badCipherKF.Crypto.CipherName = "aes-128-ctr"
	if _, err := badCipherKF.Decrypt(password); !errors.Is(err, ErrUnsupportedCipher) {
		t.Fatalf("bad cipher err = %v, want %v", err, ErrUnsupportedCipher)
	}
	badKDF := *loaded
	badKDF.Crypto.KDF = "scrypt"
	if _, err := badKDF.Decrypt(password); !errors.Is(err, ErrUnsupportedKDF) {
		t.Fatalf("bad kdf err = %v, want %v", err, ErrUnsupportedKDF)
	}
}

func TestManagerLifecycleConcurrencyAndStopZeroize(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	ks, err := NewRandomKeyStore()
	if err != nil {
		t.Fatal(err)
	}
	kp3, err := ks.DeriveForIndexPath(3)
	if err != nil {
		t.Fatal(err)
	}
	targetAddr := kp3.Address
	kp3.Zeroize()

	kf, err := ks.Encrypt("secret-pass")
	if err != nil {
		t.Fatal(err)
	}
	ks.Zeroize()

	walletPath := filepath.Join(dir, "validator.json")
	if err := kf.Write(walletPath); err != nil {
		t.Fatal(err)
	}
	// Hidden temp file & subdirectory should be ignored by ListKeyFiles.
	if err := os.WriteFile(filepath.Join(dir, ".keyfile-stale.tmp"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "subdir"), 0700); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(dir)
	files, err := mgr.ListKeyFiles()
	if err != nil || len(files) != 1 || files[0] != walletPath {
		t.Fatalf("ListKeyFiles = (%v, %v), want [%s]", files, err, walletPath)
	}

	opened, err := mgr.Open("validator.json", "secret-pass")
	if err != nil {
		t.Fatalf("Manager.Open: %v", err)
	}
	entBacking := opened.Entropy

	if got, ok := mgr.Get("validator.json"); !ok || got != opened {
		t.Fatal("Manager.Get did not find open keystore")
	}
	if gotAbs, ok := mgr.Get(walletPath); !ok || gotAbs != opened {
		t.Fatal("Manager.Get(abs) did not find open keystore")
	}

	// Verify Close zeroizes and removes, and re-opening works before Stop.
	if !mgr.Close(walletPath) {
		t.Fatal("Manager.Close returned false for open keystore")
	}
	if _, ok := mgr.Get("validator.json"); ok {
		t.Fatal("Manager.Get returned closed keystore")
	}
	for i, b := range entBacking {
		if b != 0 {
			t.Fatalf("Manager.Close did not zeroize entropy byte %d", i)
		}
	}
	opened, err = mgr.Open("validator.json", "secret-pass")
	if err != nil {
		t.Fatalf("Manager.Open after Close: %v", err)
	}
	entBacking = opened.Entropy

	// Concurrent reads + Stop under -race
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 5; i++ {
				if kp, _, idx, err := mgr.FindAddress(targetAddr); err == nil {
					if idx != 3 || kp.Address != targetAddr {
						t.Errorf("FindAddress mismatch: idx=%d", idx)
					}
					kp.Zeroize()
				}
				if kp, err := opened.DeriveForIndexPath(0); err == nil {
					kp.Zeroize()
				}
			}
		}()
	}

	time.Sleep(time.Millisecond)
	mgr.Stop()
	mgr.Stop() // idempotent
	wg.Wait()

	// Backing entropy slice must be zeroized after Stop()!
	for i, b := range entBacking {
		if b != 0 {
			t.Fatalf("Manager.Stop did not zeroize entropy byte %d", i)
		}
	}

	// Opening after Stop returns ErrManagerStopped
	if _, err := mgr.Open("validator.json", "secret-pass"); !errors.Is(err, ErrManagerStopped) {
		t.Fatalf("Open after Stop err = %v, want %v", err, ErrManagerStopped)
	}
}

func TestArgon2idReferenceAndZenonKeyFileCompatibility(t *testing.T) {
	t.Parallel()

	// Official PHC reference Argon2id vector with m=65536.
	gotPHC := argon2.IDKey([]byte("password"), []byte("somesalt"), 2, 65536, 1, 32)
	const wantPHC = "09316115d5cf24ed5a15a31a3ba326e5cf32edc24702987c02b6566f61913cf7"
	if hex.EncodeToString(gotPHC) != wantPHC {
		t.Fatalf("argon2.IDKey PHC vector = %x, want %s", gotPHC, wantPHC)
	}

	// Zenon wallet parameters (t=1, m=65536, p=4, keyLen=32) golden vector matching
	// pre-refactor keyfiles and legacy go-zenon.
	gotZenon := argon2.IDKey([]byte("devnet"), []byte("0123456789abcdef"), Argon2Time, Argon2Memory, Argon2Threads, Argon2KeyLen)
	const wantZenon = "c41dc16d259b78164dc85532c3bf6415cfe443e309fdad1c269de028ba452c7a"
	if hex.EncodeToString(gotZenon) != wantZenon {
		t.Fatalf("argon2.IDKey Zenon vector = %x, want %s", gotZenon, wantZenon)
	}

	// Decrypt a fixed golden Zenon KeyFile JSON fixture generated before switching
	// to golang.org/x/crypto/argon2, verifying byte-for-byte on-disk compatibility.
	wantKS, err := NewKeyStoreFromMnemonic(devnetMnemonic)
	if err != nil {
		t.Fatalf("NewKeyStoreFromMnemonic: %v", err)
	}
	defer wantKS.Zeroize()

	const goldenKeyFileJSON = `{
		"Path": "",
		"baseAddress": "z1qq9n7fpaqd8lpcljandzmx4xtku9w4ftwyg0mq",
		"crypto": {
			"cipherName": "aes-256-gcm",
			"kdf": "argon2.IDKey",
			"cipherData": "0x96afe4566ca2eeed97903ee8a58f0fab9b6914fbf2469fab1a9818d62e73efb4b8faf51a029dfe1de92368d67819341d",
			"nonce": "0x000102030405060708090a0b",
			"argon2Params": {
				"salt": "0x30313233343536373839616263646566"
			}
		},
		"version": 1,
		"timestamp": 1700000000
	}`
	var kf KeyFile
	if err := json.Unmarshal([]byte(goldenKeyFileJSON), &kf); err != nil {
		t.Fatalf("json.Unmarshal golden keyfile: %v", err)
	}
	if kf.BaseAddress != wantKS.BaseAddress {
		t.Fatalf("golden baseAddress = %s, want %s", kf.BaseAddress, wantKS.BaseAddress)
	}
	gotKS, err := kf.Decrypt("devnet")
	if err != nil {
		t.Fatalf("Decrypt golden keyfile: %v", err)
	}
	defer gotKS.Zeroize()
	if !bytes.Equal(gotKS.Entropy, wantKS.Entropy) ||
		!bytes.Equal(gotKS.Seed, wantKS.Seed) ||
		gotKS.Mnemonic() != devnetMnemonic ||
		gotKS.BaseAddress != wantKS.BaseAddress {
		t.Fatalf("golden keyfile decrypted keystore mismatch")
	}
}

// scanHeapDumpForObjectSize walks a Go 1.7+ runtime/debug.WriteHeapDump stream
// through tagEOF, failing on any short read, malformed record, or truncation,
// and reports total heap objects scanned and how many matched targetSize bytes.
func scanHeapDumpForObjectSize(dump []byte, targetSize uint64) (objects int, matches int, err error) {
	const header = "go1.7 heap dump\n"
	if len(dump) < len(header) || string(dump[:len(header)]) != header {
		return 0, 0, fmt.Errorf("missing or truncated heap dump header (len=%d)", len(dump))
	}
	r := bytes.NewReader(dump[len(header):])
	readUvarint := func() (uint64, error) {
		v, err := binary.ReadUvarint(r)
		if err != nil {
			return 0, fmt.Errorf("truncated varint: %w", err)
		}
		return v, nil
	}
	skipInts := func(n int) error {
		for i := 0; i < n; i++ {
			if _, err := readUvarint(); err != nil {
				return err
			}
		}
		return nil
	}
	skipBytes := func() (uint64, error) {
		n, err := readUvarint()
		if err != nil {
			return 0, err
		}
		if n > uint64(r.Len()) {
			return 0, fmt.Errorf("truncated byte range: want %d bytes, have %d", n, r.Len())
		}
		if _, err := r.Seek(int64(n), io.SeekCurrent); err != nil {
			return 0, err
		}
		return n, nil
	}
	skipFields := func() error {
		for {
			kind, err := readUvarint()
			if err != nil {
				return err
			}
			switch kind {
			case 0: // fieldKindEol
				return nil
			case 1, 2, 3: // fieldKindPtr, fieldKindIface, fieldKindEface
				if _, err := readUvarint(); err != nil {
					return err
				}
			default:
				return fmt.Errorf("unknown heap dump field kind %d", kind)
			}
		}
	}

	for {
		tag, err := readUvarint()
		if err != nil {
			return objects, matches, fmt.Errorf("truncated before tagEOF: %w", err)
		}
		switch tag {
		case 0: // tagEOF
			if r.Len() != 0 {
				return objects, matches, fmt.Errorf("unexpected %d trailing bytes after tagEOF", r.Len())
			}
			return objects, matches, nil
		case 1: // tagObject: addr, memrange, fields
			if err := skipInts(1); err != nil {
				return objects, matches, err
			}
			size, err := skipBytes()
			if err != nil {
				return objects, matches, err
			}
			if err := skipFields(); err != nil {
				return objects, matches, err
			}
			objects++
			if size == targetSize {
				matches++
			}
		case 2: // tagOtherRoot: desc, ptr
			if _, err := skipBytes(); err != nil {
				return objects, matches, err
			}
			if err := skipInts(1); err != nil {
				return objects, matches, err
			}
		case 3: // tagType: addr, size, name, indirect
			if err := skipInts(2); err != nil {
				return objects, matches, err
			}
			if _, err := skipBytes(); err != nil {
				return objects, matches, err
			}
			if err := skipInts(1); err != nil {
				return objects, matches, err
			}
		case 4: // tagGoroutine
			if err := skipInts(8); err != nil {
				return objects, matches, err
			}
			if _, err := skipBytes(); err != nil {
				return objects, matches, err
			}
			if err := skipInts(4); err != nil {
				return objects, matches, err
			}
		case 5: // tagStackFrame
			if err := skipInts(3); err != nil {
				return objects, matches, err
			}
			if _, err := skipBytes(); err != nil {
				return objects, matches, err
			}
			if err := skipInts(3); err != nil {
				return objects, matches, err
			}
			if _, err := skipBytes(); err != nil {
				return objects, matches, err
			}
			if err := skipFields(); err != nil {
				return objects, matches, err
			}
		case 6: // tagParams
			if err := skipInts(4); err != nil {
				return objects, matches, err
			}
			if _, err := skipBytes(); err != nil {
				return objects, matches, err
			}
			if _, err := skipBytes(); err != nil {
				return objects, matches, err
			}
			if err := skipInts(1); err != nil {
				return objects, matches, err
			}
		case 7, 11: // tagFinalizer, tagQueuedFinalizer
			if err := skipInts(5); err != nil {
				return objects, matches, err
			}
		case 8, 17: // tagItab, tagAllocSample
			if err := skipInts(2); err != nil {
				return objects, matches, err
			}
		case 9: // tagOSThread
			if err := skipInts(3); err != nil {
				return objects, matches, err
			}
		case 10: // tagMemStats: 24 scalar fields + 256 PauseNs + NumGC
			if err := skipInts(281); err != nil {
				return objects, matches, err
			}
		case 12, 13: // tagData, tagBSS
			if err := skipInts(1); err != nil {
				return objects, matches, err
			}
			if _, err := skipBytes(); err != nil {
				return objects, matches, err
			}
			if err := skipFields(); err != nil {
				return objects, matches, err
			}
		case 14: // tagDefer
			if err := skipInts(7); err != nil {
				return objects, matches, err
			}
		case 15: // tagPanic
			if err := skipInts(6); err != nil {
				return objects, matches, err
			}
		case 16: // tagMemProf
			if err := skipInts(2); err != nil {
				return objects, matches, err
			}
			nstk, err := readUvarint()
			if err != nil {
				return objects, matches, err
			}
			for i := uint64(0); i < nstk; i++ {
				if _, err := skipBytes(); err != nil {
					return objects, matches, err
				}
				if _, err := skipBytes(); err != nil {
					return objects, matches, err
				}
				if err := skipInts(1); err != nil {
					return objects, matches, err
				}
			}
			if err := skipInts(2); err != nil {
				return objects, matches, err
			}
		default:
			return objects, matches, fmt.Errorf("unknown heap dump record tag %d", tag)
		}
	}
}

func TestArgon2idWorkAreaReleasedFromHeapDump(t *testing.T) {
	// Not t.Parallel(): debug.WriteHeapDump inspects the whole process heap.
	// Clear any prior test allocations before establishing our baseline.
	debug.FreeOSMemory()

	const workAreaBytes = uint64(Argon2Memory) * 1024

	assertNoArgon2WorkAreaInHeap := func(label string) []byte {
		t.Helper()
		f, err := os.CreateTemp(t.TempDir(), "heap-*")
		if err != nil {
			t.Fatalf("%s: CreateTemp: %v", label, err)
		}
		path := f.Name()
		debug.WriteHeapDump(f.Fd())
		if err := f.Close(); err != nil {
			t.Fatalf("%s: close heap dump: %v", label, err)
		}
		dump, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s: read heap dump: %v", label, err)
		}

		objects, matches, err := scanHeapDumpForObjectSize(dump, workAreaBytes)
		if err != nil {
			t.Fatalf("%s: incomplete or invalid heap dump: %v", label, err)
		}
		if objects == 0 {
			t.Fatalf("%s: parsed 0 heap objects from dump", label)
		}
		if matches != 0 {
			t.Fatalf("%s: found %d 64 MiB Argon2id work area object(s) still present in heap dump (dump size %d bytes)", label, matches, len(dump))
		}
		return dump
	}

	ks, err := NewKeyStoreFromEntropy(bytes.Repeat([]byte{0x5a}, 32))
	if err != nil {
		t.Fatalf("NewKeyStoreFromEntropy: %v", err)
	}
	kf, err := ks.EncryptAt("pw", 1)
	if err != nil {
		t.Fatalf("EncryptAt: %v", err)
	}
	ks.Zeroize()
	dump := assertNoArgon2WorkAreaInHeap("after EncryptAt + Zeroize")

	// Verify truncated dumps fail loudly instead of passing vacuously.
	for _, cut := range []int{0, 8, len(dump) / 2, len(dump) - 1} {
		if _, _, err := scanHeapDumpForObjectSize(dump[:cut], workAreaBytes); err == nil {
			t.Fatalf("truncated heap dump of length %d unexpectedly parsed cleanly", cut)
		}
	}

	got, err := kf.Decrypt("pw")
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	got.Zeroize()
	assertNoArgon2WorkAreaInHeap("after Decrypt + Zeroize")
}
