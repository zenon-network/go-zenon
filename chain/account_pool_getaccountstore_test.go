package chain

import (
	"testing"

	"github.com/zenon-network/go-zenon/chain/nom"
	"github.com/zenon-network/go-zenon/common"
	"github.com/zenon-network/go-zenon/common/db"
	"github.com/zenon-network/go-zenon/common/types"
)

// GetAccountStore is a read: an address with no manager has no pooled
// versions, and the only version a freshly created manager could serve is
// the stable frontier, which the stable check above the miss path already
// answers. So the miss answer is nil and computing it must not allocate a
// manager or open a second stable account DB. Before the fix the miss path
// went through getAccountManager, which did both and could still only
// return nil; the empty manager then sat in the pool until the next
// momentum rebuild, and verifier.getContext calls GetAccountStore for
// every incoming block, so rejected blocks targeting unseen addresses each
// left one behind.
func TestAccountPool_GetAccountStore_UnknownAddressDoesNotAllocate(t *testing.T) {
	stable := &countingStable{}
	ap := newAccountPool(stable)
	address := types.Address{0, 1}

	store := ap.GetAccountStore(address, types.HashHeight{Hash: types.NewHash([]byte("h")), Height: 7})
	if store != nil {
		t.Fatalf("expected nil store for an unknown address, got %v", store)
	}
	if len(ap.managers) != 0 {
		t.Fatalf("a read must not populate the manager map, got %d managers", len(ap.managers))
	}
	if stable.opened != 1 {
		t.Fatalf("a miss must open the stable account DB exactly once (the stable check), opened %d", stable.opened)
	}
}

// Controls: the hit paths are unchanged — the stable frontier is served
// without touching the manager map, a pooled version is served through its
// manager, and a known manager with an unknown identifier still answers nil
// without growing the pool.
func TestAccountPool_GetAccountStore_KnownAddressKeepsWorking(t *testing.T) {
	ap := newAccountPool(fakeStable{})
	address := types.Address{0, 1}

	// The stable check answers the zero identifier (fresh stable DB) with
	// the stable store and never consults the manager map.
	stableStore := ap.GetAccountStore(address, types.HashHeight{})
	if stableStore == nil {
		t.Fatal("expected the stable store for the zero identifier")
	}
	if len(ap.managers) != 0 {
		t.Fatalf("the stable hit must not populate the manager map, got %d managers", len(ap.managers))
	}

	// A pooled block is served through its manager.
	manager := ap.getAccountManager(address)
	block := &nom.AccountBlock{
		Address:      address,
		BlockType:    nom.BlockTypeUserSend,
		Height:       1,
		PreviousHash: types.ZeroHash,
		TotalPlasma:  100,
		BasePlasma:   100,
	}
	block.Hash = block.ComputeHash()
	common.FailIfErr(t, manager.Add(&nom.AccountBlockTransaction{
		Block:   block,
		Changes: db.NewPatch(),
	}))
	pooled := ap.GetAccountStore(address, types.HashHeight{Hash: block.Hash, Height: 1})
	if pooled == nil {
		t.Fatal("expected the pooled store for the pooled block's identifier")
	}

	// A known manager with an unknown identifier answers nil and the pool
	// does not grow.
	missing := ap.GetAccountStore(address, types.HashHeight{Hash: types.NewHash([]byte("nope")), Height: 9})
	if missing != nil {
		t.Fatalf("expected nil store for an unknown identifier, got %v", missing)
	}
	if len(ap.managers) != 1 {
		t.Fatalf("the miss must not grow the manager map, got %d managers", len(ap.managers))
	}
}
