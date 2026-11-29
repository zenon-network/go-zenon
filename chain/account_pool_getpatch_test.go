package chain

import (
	"testing"

	"github.com/zenon-network/go-zenon/chain/nom"
	"github.com/zenon-network/go-zenon/common"
	"github.com/zenon-network/go-zenon/common/db"
	"github.com/zenon-network/go-zenon/common/types"
)

// countingStable wraps fakeStable and counts how often the pool opens a
// stable account DB.
type countingStable struct {
	fakeStable
	opened int
}

func (s *countingStable) GetStableAccountDB(address types.Address) db.DB {
	s.opened++
	return s.fakeStable.GetStableAccountDB(address)
}

// GetPatch is a read: an address with no manager has no pooled patches, so
// the miss answer is nil and computing it must not allocate a manager or
// open a stable account DB. Before the fix the miss path went through
// getAccountManager, which did both and could still only return nil; the
// empty manager then sat in the pool until the next momentum rebuild, and
// protocol/chain_bridge.go calls GetPatch for every peer-supplied block
// before validating it, so rejected blocks targeting unseen addresses each
// left one behind.
func TestAccountPool_GetPatch_UnknownAddressDoesNotAllocate(t *testing.T) {
	stable := &countingStable{}
	ap := newAccountPool(stable)
	address := types.Address{0, 1}

	patch := ap.GetPatch(address, types.HashHeight{Hash: types.NewHash([]byte("h")), Height: 1})
	if patch != nil {
		t.Fatalf("expected nil patch for an unknown address, got %v", patch)
	}
	if len(ap.managers) != 0 {
		t.Fatalf("a read must not populate the manager map, got %d managers", len(ap.managers))
	}
	if stable.opened != 0 {
		t.Fatalf("a miss must not open a stable account DB, opened %d", stable.opened)
	}
}

// Controls: the hit path is unchanged — a pooled block's patch is returned,
// and a known manager with an unknown identifier still answers nil without
// growing the pool.
func TestAccountPool_GetPatch_KnownAddressKeepsWorking(t *testing.T) {
	stable := &countingStable{}
	ap := newAccountPool(stable)
	address := types.Address{0, 1}
	manager := ap.getAccountManager(address)
	opened := stable.opened

	block := &nom.AccountBlock{
		Address:      address,
		BlockType:    nom.BlockTypeUserSend,
		Height:       1,
		PreviousHash: types.ZeroHash,
	}
	block.Hash = block.ComputeHash()
	changes := db.NewPatch()
	common.FailIfErr(t, manager.Add(&nom.AccountBlockTransaction{Block: block, Changes: changes}))

	if patch := ap.GetPatch(address, block.Identifier()); patch == nil {
		t.Fatal("expected the pooled block's patch, got nil")
	}
	if patch := ap.GetPatch(address, types.HashHeight{Hash: types.NewHash([]byte("unknown")), Height: 9}); patch != nil {
		t.Fatalf("expected nil for an unknown identifier on a known manager, got %v", patch)
	}
	if len(ap.managers) != 1 {
		t.Fatalf("manager map changed unexpectedly: %d managers", len(ap.managers))
	}
	if stable.opened != opened {
		t.Fatalf("reads on a known manager must not open stable DBs, opened %d more", stable.opened-opened)
	}
}
