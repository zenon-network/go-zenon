package node

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// TestNomVersionedOptionsWiresNomKnownNewKey pins the production nom store to
// storage.IsNomKnownNewKey (LUP-204, #82). DefaultVersionedOptions leaves
// KnownNewKey nil, so the nom store must opt in explicitly, and must use the
// classifier that excludes the overwritable sender-mailbox receiving-block key.
func TestNomVersionedOptionsWiresNomKnownNewKey(t *testing.T) {
	t.Parallel()

	if storage.DefaultVersionedOptions().KnownNewKey != nil {
		t.Fatalf("storage.DefaultVersionedOptions().KnownNewKey must be nil for generic stores")
	}

	hot := storage.NewHotStateCache(1 << 20)
	opts := nomVersionedOptions(hot)
	if opts.KnownNewKey == nil {
		t.Fatalf("nom store KnownNewKey is nil; write-once rollback fast path lost")
	}
	if got, want := reflect.ValueOf(opts.KnownNewKey).Pointer(), reflect.ValueOf(storage.IsNomKnownNewKey).Pointer(); got != want {
		t.Fatalf("nom store KnownNewKey is not storage.IsNomKnownNewKey")
	}
	if opts.HotCache != hot || !opts.SyncWrites || !opts.FullDelete || !opts.StoreForwardPatches {
		t.Fatalf("nom store options = %+v, want HotCache wired, SyncWrites, FullDelete and StoreForwardPatches", opts)
	}

	cat := func(parts ...[]byte) []byte {
		var out []byte
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	addr := bytes.Repeat([]byte{0x00}, 20)
	hash := bytes.Repeat([]byte{0xab}, 32)
	height := []byte{0, 0, 0, 0, 0, 0, 0, 7}
	receivingBlock := cat([]byte{0x04}, addr, []byte{0x06}, hash)
	writeOnce := map[string][]byte{
		"momentum heightByHash":   cat([]byte{0x01}, hash),
		"momentum entryByHeight":  cat([]byte{0x02}, height),
		"account heightByHash":    cat([]byte{0x03}, addr, []byte{0x01}, hash),
		"account entryByHeight":   cat([]byte{0x03}, addr, []byte{0x02}, height),
		"account receivedBlock":   cat([]byte{0x03}, addr, []byte{0x06}, hash),
		"mailbox unreceived":      cat([]byte{0x04}, addr, []byte{0x04}, hash),
		"blockConfirmationHeight": cat([]byte{0x05}, hash),
		"accountHeaderByHash":     cat([]byte{0x09}, hash),
	}
	for name, k := range writeOnce {
		if !opts.KnownNewKey(k) {
			t.Fatalf("%s: nom KnownNewKey=false, want true (write-once fast path)", name)
		}
	}
	if opts.KnownNewKey(receivingBlock) {
		t.Fatalf("sender-mailbox receiving-block key must not take the KnownNewKey fast path")
	}

	// End to end on the production options: two receives of one send write the
	// receiving-block key twice; popping the second restores the first.
	opts.SyncWrites = false // MemEngine; durability is irrelevant here
	eng := storage.NewMemEngine()
	defer eng.Close()
	store, err := storage.NewVersionedStore(eng, opts)
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	defer store.Close()

	first, second := []byte("receive-by-Y"), []byte("receive-by-X")
	for h, val := range [][]byte{first, second} {
		p := storage.NewPatch()
		p.Put(receivingBlock, val)
		if err := store.Add(uint64(h+1), types.Hash{byte(h + 1)}, p); err != nil {
			t.Fatalf("Add(%d): %v", h+1, err)
		}
	}
	if err := store.Pop(); err != nil {
		t.Fatalf("Pop(2->1): %v", err)
	}
	v := store.AcquireView()
	got, ok, err := v.GetBytes(receivingBlock)
	v.Release()
	if err != nil || !ok || !bytes.Equal(got, first) {
		t.Fatalf("after Pop(2->1): receiving block = (%q, %v, %v), want (%q, true, nil)", got, ok, err, first)
	}
}
