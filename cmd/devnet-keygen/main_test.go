package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/tyler-smith/go-bip39"

	"github.com/zenon-network/go-zenon/wallet"
)

// testKeyStore builds the devnet keystore from the fixed dev mnemonic so
// the test does not depend on external files.
func testKeyStore(t *testing.T) *wallet.KeyStore {
	t.Helper()
	entropy, err := bip39.EntropyFromMnemonic(devMnemonic)
	if err != nil {
		t.Fatal(err)
	}
	ks, err := keystoreFromEntropy(entropy)
	if err != nil {
		t.Fatal(err)
	}
	return ks
}

// TestWriteKeystoreRoundtrip checks the serialized v0.0.10 container
// path, then loads the output through the wallet manager, unlocks it and
// checks the identity. ReadKeyFile still replaces Path with the scanned
// location at runtime.
func TestWriteKeystoreRoundtrip(t *testing.T) {
	ks := testKeyStore(t)
	wantAddr := ks.BaseAddress
	dir := t.TempDir()
	dst := filepath.Join(dir, wantAddr.String())

	if err := writeKeystore(ks, wantAddr, dst); err != nil {
		t.Fatalf("writeKeystore: %v", err)
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	var serialized struct {
		Path string
	}
	if err := json.Unmarshal(data, &serialized); err != nil {
		t.Fatal(err)
	}
	wantPath := "/root/.znn/wallet/" + wantAddr.String()
	if serialized.Path != wantPath {
		t.Fatalf("serialized Path = %q, want %q", serialized.Path, wantPath)
	}
	info, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("keyfile permissions = %o, want 600", got)
	}

	m := wallet.New(&wallet.Config{WalletDir: dir})
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	got, err := m.GetKeyFileAndDecrypt(dst, devPassword)
	if err != nil {
		t.Fatalf("GetKeyFileAndDecrypt: %v", err)
	}
	if got.BaseAddress != wantAddr {
		t.Fatalf("BaseAddress = %s, want %s", got.BaseAddress, wantAddr)
	}
}
