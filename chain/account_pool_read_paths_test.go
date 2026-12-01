package chain

import (
	"sync"
	"testing"

	"github.com/zenon-network/go-zenon/common"
	"github.com/zenon-network/go-zenon/common/types"
)

// GetFrontierAccountStore is a read: an address with no manager has the
// stable account DB as its frontier, and answering that must not allocate
// a manager. Before the fix the miss path went through getAccountManager,
// which opened a stable account DB and parked an empty manager in the pool
// until the next momentum rebuild; RPC ledger/plasma endpoints,
// chainBridge.poolHoldsSameBytes and the supervisor call it for arbitrary
// addresses.
func TestAccountPool_GetFrontierAccountStore_UnknownAddressDoesNotAllocate(t *testing.T) {
	stable := &countingStable{}
	ap := newAccountPool(stable)
	address := types.Address{0, 1}

	store := ap.GetFrontierAccountStore(address)
	if store == nil {
		t.Fatal("expected the stable account store for an unknown address, got nil")
	}
	if len(ap.managers) != 0 {
		t.Fatalf("a read must not populate the manager map, got %d managers", len(ap.managers))
	}
	if stable.opened != 1 {
		t.Fatalf("the miss answer comes from a single stable read, opened %d", stable.opened)
	}
}

// The miss answer is the stable account store: with committed state the
// frontier is the stable frontier. Once a writer has pooled a manager, its
// frontier wins as before.
func TestAccountPool_GetFrontierAccountStore_KnownAddressKeepsWorking(t *testing.T) {
	blocks := listingChain(2)
	address := blocks[0].Address
	states := committedStates(t, blocks)

	stable := &listingStable{current: states[1]}
	ap := newAccountPool(stable)
	common.Expect(t, ap.GetFrontierAccountStore(address).Identifier(), blocks[0].Identifier())
	if len(ap.managers) != 0 {
		t.Fatalf("a read must not populate the manager map, got %d managers", len(ap.managers))
	}

	locker := &sync.Mutex{}
	common.FailIfErr(t, ap.AddAccountBlockTransaction(locker, poolTransaction(blocks[1])))
	common.Expect(t, ap.GetFrontierAccountStore(address).Identifier(), blocks[1].Identifier())
	if len(ap.managers) != 1 {
		t.Fatalf("manager map changed unexpectedly: %d managers", len(ap.managers))
	}
}

// GetUncommittedAccountBlocksByAddress is a read: an address with no
// manager has no uncommitted blocks, and answering that must not allocate
// a manager or open a stable account DB. Before the fix the miss path went
// through getAccountManager, which did both and could still only return an
// empty listing; RPC ledger.getUnconfirmedBlocksByAddress calls it for
// arbitrary addresses.
func TestAccountPool_GetUncommittedAccountBlocksByAddress_UnknownAddressDoesNotAllocate(t *testing.T) {
	stable := &countingStable{}
	ap := newAccountPool(stable)
	address := types.Address{0, 1}

	blocks := ap.GetUncommittedAccountBlocksByAddress(address)
	if blocks == nil {
		t.Fatal("expected a non-nil empty listing for an unknown address")
	}
	if len(blocks) != 0 {
		t.Fatalf("expected an empty listing for an unknown address, got %d blocks", len(blocks))
	}
	if len(ap.managers) != 0 {
		t.Fatalf("a read must not populate the manager map, got %d managers", len(ap.managers))
	}
	if stable.opened != 0 {
		t.Fatalf("an empty listing needs no stable read, opened %d", stable.opened)
	}
}

// Control: a pooled manager's listing is unchanged.
func TestAccountPool_GetUncommittedAccountBlocksByAddress_KnownAddressKeepsWorking(t *testing.T) {
	blocks := listingChain(2)
	address := blocks[0].Address
	states := committedStates(t, blocks)

	stable := &listingStable{current: states[1]}
	ap := newAccountPool(stable)
	locker := &sync.Mutex{}
	common.FailIfErr(t, ap.AddAccountBlockTransaction(locker, poolTransaction(blocks[1])))

	expectListing(t, ap.GetUncommittedAccountBlocksByAddress(address), blocks[1])
	if len(ap.managers) != 1 {
		t.Fatalf("manager map changed unexpectedly: %d managers", len(ap.managers))
	}
}
