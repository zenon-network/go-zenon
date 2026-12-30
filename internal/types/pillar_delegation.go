package types

import (
	"slices"

	"github.com/zenon-network/go-zenon-v1/internal/common"
)

// PillarDelegation represents a Pillar's producing address and total delegated ZNN weight
// at an election proof block (spec/04 §2.2).
type PillarDelegation struct {
	Name      string
	Producing Address
	Weight    common.Uint256
}

// ComparePDByWeight imposes the strict deterministic Pillar ordering from spec/04 §2.2:
// Weight descending, with ties broken by Name ascending (lexicographical byte order).
func ComparePDByWeight(a, b PillarDelegation) int {
	if c := a.Weight.Cmp(b.Weight); c != 0 {
		return -c
	}
	if a.Name < b.Name {
		return -1
	}
	if a.Name > b.Name {
		return 1
	}
	return 0
}

// SortPDByWeight sorts delegations in place by Weight descending, then Name ascending byte order.
func SortPDByWeight(delegations []PillarDelegation) {
	slices.SortFunc(delegations, ComparePDByWeight)
}
