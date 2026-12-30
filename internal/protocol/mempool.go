package protocol

import (
	"context"
	"errors"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
)

// EthProtocolID is the canonical libp2p stream identifier for "eth"/61 (spec/08 §1.3).
const EthProtocolID = "/znn/eth/1"

// ErrBatchNotSupportedV1 is returned by GossipMempoolV1.FetchBatch because
// LegacyDposV1 disseminates individual AccountBlocks over TxMsg (0x12) rather
// than Narwhal worker batches (spec/02 §5.3 Seam 2).
var ErrBatchNotSupportedV1 = errors.New("protocol: Narwhal worker batches not supported in GossipMempoolV1")

// GossipMempoolV1 implements engine.MempoolDisseminator (spec/02 §5.3 Seam 2),
// bridging verified local/gossiped AccountBlocks into AccountPool and "eth"/61
// TxMsg (0x12) propagation.
type GossipMempoolV1 struct {
	accountPool *chain.AccountPool
	broadcaster func(blocks []*nom.AccountBlock)
	admit       func(ctx context.Context, block *nom.AccountBlock) error
}

// Compile-time check against engine.MempoolDisseminator.
var _ engine.MempoolDisseminator = (*GossipMempoolV1)(nil)

// NewGossipMempoolV1 constructs a GossipMempoolV1 backed by accountPool, an
// admission function (verifying & inserting into AccountPool), and a TxMsg
// broadcast callback.
func NewGossipMempoolV1(
	accountPool *chain.AccountPool,
	admit func(ctx context.Context, block *nom.AccountBlock) error,
	broadcaster func(blocks []*nom.AccountBlock),
) *GossipMempoolV1 {
	return &GossipMempoolV1{
		accountPool: accountPool,
		admit:       admit,
		broadcaster: broadcaster,
	}
}

// ProtocolIDs returns ["/znn/eth/1"].
func (*GossipMempoolV1) ProtocolIDs() []string {
	return []string{EthProtocolID}
}

// DisseminateBlock admits block locally (if an admission hook is configured)
// and gossips it to peers via TxMsg (0x12).
func (g *GossipMempoolV1) DisseminateBlock(ctx context.Context, block *nom.AccountBlock) error {
	if block == nil {
		return ErrNilBlock
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if g.admit != nil {
		if err := g.admit(ctx, block); err != nil {
			return err
		}
	}
	if g.broadcaster != nil {
		g.broadcaster([]*nom.AccountBlock{block})
	}
	return nil
}

// FetchBatch is a v2 Narwhal seam method returning ErrBatchNotSupportedV1 in v1.
func (*GossipMempoolV1) FetchBatch(_ context.Context, _ engine.BatchDigest) ([]*nom.AccountBlock, error) {
	return nil, ErrBatchNotSupportedV1
}
