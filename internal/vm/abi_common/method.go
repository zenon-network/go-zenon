package abi_common

import (
	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// EmbeddedMethod represents a single callable ABI method exposed by an embedded
// contract (spec/05 §4, spec/06).
type EmbeddedMethod interface {
	// Name returns the canonical ABI method name (e.g. "Fuse", "IssueToken").
	Name() string
	// Selector returns the 4-byte FIPS-202 SHA3-256 method selector.
	Selector() [4]byte
	// ABI returns the parsed *abi.Method descriptor used for trailing-byte checks.
	ABI() *abi.Method
	// ValidateSendBlock validates a send AccountBlock targeting this method and
	// overwrites block.Data with the canonically re-packed ABI payload (Quirk 6).
	ValidateSendBlock(block *nom.AccountBlock) error
	// ReceiveBlock executes the state transition for a confirmed sendBlock on the
	// target contract account and returns any emitted ContractSend descendants.
	ReceiveBlock(ctx VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error)
}

// EmbeddedContract represents an immutable spork-variant instance of a Zenon
// embedded contract bound to a specific embedded Address.
type EmbeddedContract interface {
	Address() types.Address
	GetMethod(selector [4]byte) (EmbeddedMethod, bool)
}
