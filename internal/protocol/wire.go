// Package protocol implements Zenon's "eth"/61 wire subprotocol, per-peer
// request budgets, gossip broadcast queues, peer quarantine, 30-block strict
// longest-chain reorg management, multi-peer downloader, tip fetcher, and
// ProtocolManager (spec/08 §2.1–§2.2, spec/02 §4.2 & §5.3).
package protocol

import (
	"errors"
	"fmt"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/codec/rlp"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// "eth"/61 subprotocol identity, message codes, and wire bounds (spec/08 §2.1).
const (
	ProtocolName    = "eth"
	ProtocolVersion = uint(61)
	ProtocolLength  = uint64(16)

	// Subprotocol wire message codes (0x10..0x18, spec/08 §2.1).
	StatusMsg                   uint64 = 0x10
	NewBlockHashesMsg           uint64 = 0x11
	TxMsg                       uint64 = 0x12
	GetBlockHashesMsg           uint64 = 0x13
	BlockHashesMsg              uint64 = 0x14
	GetBlocksMsg                uint64 = 0x15
	BlocksMsg                   uint64 = 0x16
	NewBlockMsg                 uint64 = 0x17
	GetBlockHashesFromNumberMsg uint64 = 0x18

	// Wire size and request count caps (spec/08 §2.1).
	MaxMessageSize    = int(p2p.MaxMsgSize) // 10 MiB (10,485,760 bytes)
	SoftResponseLimit = 2 * 1024 * 1024     // 2,097,152 bytes (checked after append)
	MaxHashFetch      = 512
	MaxBlockFetch     = 256
	MaxBlocksResponse = 128

	// RLP size of one 32-byte hash element (1B string prefix 0xa0 + 32B hash).
	HashRLPByteCost = 33
)

// Wire codec sentinel errors.
var (
	ErrMsgTooLarge        = errors.New("protocol: message exceeds 10 MiB limit")
	ErrInvalidWirePayload = errors.New("protocol: invalid wire message RLP payload")
	ErrNilBlock           = errors.New("protocol: nil block in wire message")
)

// StatusData is the payload of StatusMsg (0x10):
// RLP([ProtocolVersion(61), NetworkID(ChainId: u32), TD(Height: u64), CurrentBlock, GenesisBlock]).
type StatusData struct {
	ProtocolVersion uint32
	NetworkID       uint32
	TD              uint64
	CurrentBlock    types.Hash
	GenesisBlock    types.Hash
}

// GetBlockHashesData is the payload of GetBlockHashesMsg (0x13):
// RLP([OriginHash, Amount]), walking the canonical chain backwards (descending height).
type GetBlockHashesData struct {
	Origin types.Hash
	Amount uint64
}

// GetBlockHashesFromNumberData is the payload of GetBlockHashesFromNumberMsg (0x18):
// RLP([Number, Amount]), walking the canonical chain forwards (ascending height).
type GetBlockHashesFromNumberData struct {
	Number uint64
	Amount uint64
}

// NewBlockData is the payload of NewBlockMsg (0x17):
// RLP([Momentum, [AccountBlock, ...]]).
type NewBlockData struct {
	Momentum      *nom.Momentum
	AccountBlocks []*nom.AccountBlock
}

// EncodeStatusMsg encodes s as canonical RLP for StatusMsg (0x10).
func EncodeStatusMsg(s StatusData) []byte {
	var body []byte
	body = rlp.AppendUint64(body, uint64(s.ProtocolVersion))
	body = rlp.AppendUint64(body, uint64(s.NetworkID))
	body = rlp.AppendUint64(body, s.TD)
	body = rlp.AppendBytes(body, s.CurrentBlock[:])
	body = rlp.AppendBytes(body, s.GenesisBlock[:])
	return rlp.AppendList(nil, body)
}

// DecodeStatusMsg decodes a StatusMsg (0x10) RLP payload.
func DecodeStatusMsg(raw []byte) (StatusData, error) {
	var s StatusData
	if len(raw) > MaxMessageSize {
		return s, ErrMsgTooLarge
	}
	list, rest, err := rlp.SplitList(raw)
	if err != nil {
		return s, fmt.Errorf("%w: status outer: %v", ErrInvalidWirePayload, err)
	}
	if len(rest) != 0 {
		return s, fmt.Errorf("%w: status: %v", ErrInvalidWirePayload, rlp.ErrTrailingBytes)
	}

	ver, list, err := rlp.DecodeUint64(list)
	if err != nil || ver > 0xffffffff {
		return s, fmt.Errorf("%w: status protocol version", ErrInvalidWirePayload)
	}
	s.ProtocolVersion = uint32(ver)

	netID, list, err := rlp.DecodeUint64(list)
	if err != nil || netID > 0xffffffff {
		return s, fmt.Errorf("%w: status network id", ErrInvalidWirePayload)
	}
	s.NetworkID = uint32(netID)

	if s.TD, list, err = rlp.DecodeUint64(list); err != nil {
		return s, fmt.Errorf("%w: status td: %v", ErrInvalidWirePayload, err)
	}

	curRaw, list, err := rlp.SplitString(list)
	if err != nil {
		return s, fmt.Errorf("%w: status current block: %v", ErrInvalidWirePayload, err)
	}
	if s.CurrentBlock, err = types.BytesToHash(curRaw); err != nil {
		return s, fmt.Errorf("%w: status current block hash: %v", ErrInvalidWirePayload, err)
	}

	genRaw, list, err := rlp.SplitString(list)
	if err != nil {
		return s, fmt.Errorf("%w: status genesis block: %v", ErrInvalidWirePayload, err)
	}
	if s.GenesisBlock, err = types.BytesToHash(genRaw); err != nil {
		return s, fmt.Errorf("%w: status genesis block hash: %v", ErrInvalidWirePayload, err)
	}

	if len(list) != 0 {
		return s, fmt.Errorf("%w: status extra fields", ErrInvalidWirePayload)
	}
	return s, nil
}

// EncodeHashListMsg encodes a list of 32-byte hashes for NewBlockHashesMsg (0x11),
// BlockHashesMsg (0x14), or GetBlocksMsg (0x15).
func EncodeHashListMsg(hashes []types.Hash) ([]byte, error) {
	body := make([]byte, 0, len(hashes)*HashRLPByteCost)
	for i := range hashes {
		body = rlp.AppendBytes(body, hashes[i][:])
	}
	out := rlp.AppendList(nil, body)
	if len(out) > MaxMessageSize {
		return nil, ErrMsgTooLarge
	}
	return out, nil
}

// DecodeHashListMsg decodes a canonical RLP list of 32-byte hashes with an
// optional maximum count limit (maxItems <= 0 means no item-count cap beyond MaxMessageSize).
func DecodeHashListMsg(raw []byte, maxItems int) ([]types.Hash, error) {
	if len(raw) > MaxMessageSize {
		return nil, ErrMsgTooLarge
	}
	list, rest, err := rlp.SplitList(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: hash list outer: %v", ErrInvalidWirePayload, err)
	}
	if len(rest) != 0 {
		return nil, fmt.Errorf("%w: hash list: %v", ErrInvalidWirePayload, rlp.ErrTrailingBytes)
	}
	var hashes []types.Hash
	for len(list) > 0 {
		if maxItems > 0 && len(hashes) >= maxItems {
			break
		}
		var item []byte
		item, list, err = rlp.SplitString(list)
		if err != nil {
			return nil, fmt.Errorf("%w: hash list item: %v", ErrInvalidWirePayload, err)
		}
		h, err := types.BytesToHash(item)
		if err != nil {
			return nil, fmt.Errorf("%w: hash length: %v", ErrInvalidWirePayload, err)
		}
		hashes = append(hashes, h)
	}
	return hashes, nil
}

// DecodeHashListMsgStrict decodes a canonical RLP list of 32-byte hashes and
// rejects payloads containing more than maxItems entries (when maxItems > 0).
func DecodeHashListMsgStrict(raw []byte, maxItems int) ([]types.Hash, error) {
	if len(raw) > MaxMessageSize {
		return nil, ErrMsgTooLarge
	}
	list, rest, err := rlp.SplitList(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: hash list outer: %v", ErrInvalidWirePayload, err)
	}
	if len(rest) != 0 {
		return nil, fmt.Errorf("%w: hash list: %v", ErrInvalidWirePayload, rlp.ErrTrailingBytes)
	}
	var hashes []types.Hash
	for len(list) > 0 {
		if maxItems > 0 && len(hashes) >= maxItems {
			return nil, fmt.Errorf("%w: hash list exceeds max %d", ErrInvalidWirePayload, maxItems)
		}
		var item []byte
		item, list, err = rlp.SplitString(list)
		if err != nil {
			return nil, fmt.Errorf("%w: hash list item: %v", ErrInvalidWirePayload, err)
		}
		h, err := types.BytesToHash(item)
		if err != nil {
			return nil, fmt.Errorf("%w: hash length: %v", ErrInvalidWirePayload, err)
		}
		hashes = append(hashes, h)
	}
	return hashes, nil
}

// EncodeTxMsg encodes account blocks as canonical RLP for TxMsg (0x12).
func EncodeTxMsg(blocks []*nom.AccountBlock) ([]byte, error) {
	var body []byte
	for _, blk := range blocks {
		if blk == nil {
			return nil, ErrNilBlock
		}
		enc, err := blk.EncodeRLP()
		if err != nil {
			return nil, err
		}
		body = append(body, enc...)
		if len(body) > MaxMessageSize {
			return nil, ErrMsgTooLarge
		}
	}
	out := rlp.AppendList(nil, body)
	if len(out) > MaxMessageSize {
		return nil, ErrMsgTooLarge
	}
	return out, nil
}

// DecodeTxMsg decodes a TxMsg (0x12) RLP list of AccountBlocks iteratively.
func DecodeTxMsg(raw []byte) ([]*nom.AccountBlock, error) {
	if len(raw) > MaxMessageSize {
		return nil, ErrMsgTooLarge
	}
	list, rest, err := rlp.SplitList(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: txmsg outer: %v", ErrInvalidWirePayload, err)
	}
	if len(rest) != 0 {
		return nil, fmt.Errorf("%w: txmsg: %v", ErrInvalidWirePayload, rlp.ErrTrailingBytes)
	}
	var blocks []*nom.AccountBlock
	for len(list) > 0 {
		elem, next, err := splitRawRLPItem(list)
		if err != nil {
			return nil, fmt.Errorf("%w: txmsg element: %v", ErrInvalidWirePayload, err)
		}
		blk, err := nom.DecodeAccountBlockRLP(elem)
		if err != nil {
			return nil, fmt.Errorf("%w: txmsg block: %v", ErrInvalidWirePayload, err)
		}
		blocks = append(blocks, blk)
		list = next
	}
	return blocks, nil
}

// EncodeGetBlockHashesMsg encodes q as canonical RLP for GetBlockHashesMsg (0x13).
func EncodeGetBlockHashesMsg(q GetBlockHashesData) []byte {
	var body []byte
	body = rlp.AppendBytes(body, q.Origin[:])
	body = rlp.AppendUint64(body, q.Amount)
	return rlp.AppendList(nil, body)
}

// DecodeGetBlockHashesMsg decodes a GetBlockHashesMsg (0x13) RLP payload.
func DecodeGetBlockHashesMsg(raw []byte) (GetBlockHashesData, error) {
	var q GetBlockHashesData
	if len(raw) > MaxMessageSize {
		return q, ErrMsgTooLarge
	}
	list, rest, err := rlp.SplitList(raw)
	if err != nil {
		return q, fmt.Errorf("%w: getblockhashes outer: %v", ErrInvalidWirePayload, err)
	}
	if len(rest) != 0 {
		return q, fmt.Errorf("%w: getblockhashes: %v", ErrInvalidWirePayload, rlp.ErrTrailingBytes)
	}
	originRaw, list, err := rlp.SplitString(list)
	if err != nil {
		return q, fmt.Errorf("%w: getblockhashes origin: %v", ErrInvalidWirePayload, err)
	}
	if q.Origin, err = types.BytesToHash(originRaw); err != nil {
		return q, fmt.Errorf("%w: getblockhashes origin hash: %v", ErrInvalidWirePayload, err)
	}
	if q.Amount, list, err = rlp.DecodeUint64(list); err != nil {
		return q, fmt.Errorf("%w: getblockhashes amount: %v", ErrInvalidWirePayload, err)
	}
	if len(list) != 0 {
		return q, fmt.Errorf("%w: getblockhashes extra fields", ErrInvalidWirePayload)
	}
	return q, nil
}

// EncodeGetBlockHashesFromNumberMsg encodes q as canonical RLP for
// GetBlockHashesFromNumberMsg (0x18).
func EncodeGetBlockHashesFromNumberMsg(q GetBlockHashesFromNumberData) []byte {
	var body []byte
	body = rlp.AppendUint64(body, q.Number)
	body = rlp.AppendUint64(body, q.Amount)
	return rlp.AppendList(nil, body)
}

// DecodeGetBlockHashesFromNumberMsg decodes a GetBlockHashesFromNumberMsg (0x18) RLP payload.
func DecodeGetBlockHashesFromNumberMsg(raw []byte) (GetBlockHashesFromNumberData, error) {
	var q GetBlockHashesFromNumberData
	if len(raw) > MaxMessageSize {
		return q, ErrMsgTooLarge
	}
	list, rest, err := rlp.SplitList(raw)
	if err != nil {
		return q, fmt.Errorf("%w: getblockhashesfromnum outer: %v", ErrInvalidWirePayload, err)
	}
	if len(rest) != 0 {
		return q, fmt.Errorf("%w: getblockhashesfromnum: %v", ErrInvalidWirePayload, rlp.ErrTrailingBytes)
	}
	if q.Number, list, err = rlp.DecodeUint64(list); err != nil {
		return q, fmt.Errorf("%w: getblockhashesfromnum number: %v", ErrInvalidWirePayload, err)
	}
	if q.Amount, list, err = rlp.DecodeUint64(list); err != nil {
		return q, fmt.Errorf("%w: getblockhashesfromnum amount: %v", ErrInvalidWirePayload, err)
	}
	if len(list) != 0 {
		return q, fmt.Errorf("%w: getblockhashesfromnum extra fields", ErrInvalidWirePayload)
	}
	return q, nil
}

// EncodeBlocksMsg encodes DetailedMomentums for BlocksMsg (0x16) using
// DetailedMomentum.EncodeBlocksMsgWireRLP so any Genesis (Height == 1)
// momentum strips Content and AccountBlocks on the wire (spec/08 §2.1, spec/03 §3.2).
func EncodeBlocksMsg(items []*nom.DetailedMomentum) ([]byte, error) {
	var body []byte
	for _, dm := range items {
		if dm == nil || dm.Momentum == nil {
			return nil, ErrNilBlock
		}
		enc, err := dm.EncodeBlocksMsgWireRLP()
		if err != nil {
			return nil, err
		}
		body = append(body, enc...)
		if len(body) > MaxMessageSize {
			return nil, ErrMsgTooLarge
		}
	}
	out := rlp.AppendList(nil, body)
	if len(out) > MaxMessageSize {
		return nil, ErrMsgTooLarge
	}
	return out, nil
}

// DecodeBlocksMsg decodes a BlocksMsg (0x16) RLP list of DetailedMomentums.
func DecodeBlocksMsg(raw []byte) ([]*nom.DetailedMomentum, error) {
	if len(raw) > MaxMessageSize {
		return nil, ErrMsgTooLarge
	}
	list, rest, err := rlp.SplitList(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: blocksmsg outer: %v", ErrInvalidWirePayload, err)
	}
	if len(rest) != 0 {
		return nil, fmt.Errorf("%w: blocksmsg: %v", ErrInvalidWirePayload, rlp.ErrTrailingBytes)
	}
	var items []*nom.DetailedMomentum
	for len(list) > 0 {
		elem, next, err := splitRawRLPItem(list)
		if err != nil {
			return nil, fmt.Errorf("%w: blocksmsg element: %v", ErrInvalidWirePayload, err)
		}
		dm, err := nom.DecodeDetailedMomentumRLP(elem)
		if err != nil {
			return nil, fmt.Errorf("%w: blocksmsg item: %v", ErrInvalidWirePayload, err)
		}
		items = append(items, dm)
		list = next
	}
	return items, nil
}

// EncodeNewBlockMsg encodes nb as canonical RLP [Momentum, [AccountBlock, ...]]
// for NewBlockMsg (0x17).
func EncodeNewBlockMsg(nb NewBlockData) ([]byte, error) {
	if nb.Momentum == nil {
		return nil, ErrNilBlock
	}
	dm := &nom.DetailedMomentum{
		Momentum:      nb.Momentum,
		AccountBlocks: nb.AccountBlocks,
	}
	out, err := dm.EncodeRLP()
	if err != nil {
		return nil, err
	}
	if len(out) > MaxMessageSize {
		return nil, ErrMsgTooLarge
	}
	return out, nil
}

// DecodeNewBlockMsg decodes a NewBlockMsg (0x17) RLP payload.
func DecodeNewBlockMsg(raw []byte) (NewBlockData, error) {
	var nb NewBlockData
	if len(raw) > MaxMessageSize {
		return nb, ErrMsgTooLarge
	}
	dm, err := nom.DecodeDetailedMomentumRLP(raw)
	if err != nil {
		return nb, fmt.Errorf("%w: newblockmsg: %v", ErrInvalidWirePayload, err)
	}
	nb.Momentum = dm.Momentum
	nb.AccountBlocks = dm.AccountBlocks
	return nb, nil
}

// splitRawRLPItem slices the exact raw encoded bytes of the next RLP element
// from b without recursing, returning (itemRaw, rest, nil).
func splitRawRLPItem(b []byte) (item, rest []byte, err error) {
	_, _, rest, err = rlp.Split(b)
	if err != nil {
		return nil, nil, err
	}
	consumed := len(b) - len(rest)
	return b[:consumed], rest, nil
}

// -----------------------------------------------------------------------------
// Canonical Chain Query Helpers for Serving GetBlockHashes* & GetBlocksMsg
// -----------------------------------------------------------------------------

// LoadCanonicalDetailedMomentum loads the canonical Momentum at hash together
// with all confirmed AccountBlocks referenced in Momentum.Content.
// Returns (nil, nil) if hash is not present in ms.
func LoadCanonicalDetailedMomentum(ms *chain.MomentumStore, hash types.Hash) (*nom.DetailedMomentum, error) {
	return loadCanonicalDetailedMomentum(ms, hash, false)
}

// loadBlocksMsgDetailedMomentum loads the canonical Momentum at hash with only
// the AccountBlocks a BlocksMsg (0x16) reply puts on the wire. Genesis
// (Height == 1) goes out with empty Content and AccountBlocks
// (EncodeBlocksMsgWireRLP, spec/08 §2.1), so its confirmed blocks are not read:
// on mainnet that skips 14,094 account-block reads per genesis request whose
// results the encoder would discard (LUP-192). The encoded reply is unchanged.
// Every other height loads exactly as LoadCanonicalDetailedMomentum does.
func loadBlocksMsgDetailedMomentum(ms *chain.MomentumStore, hash types.Hash) (*nom.DetailedMomentum, error) {
	return loadCanonicalDetailedMomentum(ms, hash, true)
}

func loadCanonicalDetailedMomentum(ms *chain.MomentumStore, hash types.Hash, skipGenesisBlocks bool) (*nom.DetailedMomentum, error) {
	if ms == nil {
		return nil, nil
	}
	m, err := ms.ByHash(hash)
	if err != nil || m == nil {
		return nil, err
	}
	// Must match the strip condition in nom.DetailedMomentum.EncodeBlocksMsgWireRLP.
	if skipGenesisBlocks && m.Height == 1 {
		return &nom.DetailedMomentum{Momentum: m}, nil
	}
	blocks, err := LoadMomentumAccountBlocks(ms, m)
	if err != nil {
		return nil, err
	}
	return &nom.DetailedMomentum{
		Momentum:      m,
		AccountBlocks: blocks,
	}, nil
}

// LoadMomentumAccountBlocks loads every confirmed AccountBlock referenced by
// m.Content in exact m.Content order (spec/08 §2.1).
func LoadMomentumAccountBlocks(ms *chain.MomentumStore, m *nom.Momentum) ([]*nom.AccountBlock, error) {
	if ms == nil || m == nil || len(m.Content) == 0 {
		return nil, nil
	}
	blocks := make([]*nom.AccountBlock, 0, len(m.Content))
	for _, hdr := range m.Content {
		blk, err := ms.GetAccountStore(hdr.Address).ByHeight(hdr.Height)
		if err != nil {
			return nil, err
		}
		if blk == nil || blk.Hash != hdr.Hash {
			return nil, fmt.Errorf("protocol: missing confirmed account block %s@%d (%s)", hdr.Address, hdr.Height, hdr.Hash)
		}
		blocks = append(blocks, blk)
	}
	return blocks, nil
}

// CollectBlockHashesBackward resolves GetBlockHashesMsg (0x13) per P6-10 / spec/08 §2.1:
// collects up to min(amount, MaxHashFetch) canonical hashes ending at and INCLUDING
// origin, returned in oldest-first ascending height order [..., prev, origin].
// Returns nil if origin is unknown or amount == 0.
func CollectBlockHashesBackward(ms *chain.MomentumStore, origin types.Hash, amount uint64) ([]types.Hash, error) {
	if ms == nil || amount == 0 {
		return nil, nil
	}
	if amount > MaxHashFetch {
		amount = MaxHashFetch
	}
	start, err := ms.HeaderByHash(origin)
	if err != nil || start == nil || start.Height == 0 {
		return nil, err
	}
	low := uint64(1)
	if amount < start.Height {
		low = start.Height - amount + 1
	}
	count := start.Height - low + 1
	out := make([]types.Hash, 0, count)
	for h := low; h < start.Height; h++ {
		m, err := ms.HeaderByHeight(h)
		if err != nil {
			return nil, err
		}
		if m == nil {
			return nil, nil
		}
		out = append(out, m.Hash)
	}
	out = append(out, start.Hash)
	return out, nil
}

// CollectBlockHashesAscending returns existing canonical hashes within the
// closed window [number, number+min(amount, MaxHashFetch)-1] in strictly
// ascending height order without coercing number==0 to 1, except for the
// special (number==0, amount==1) latest-window query which returns the newest
// min(frontierHeight, MaxHashFetch) hashes (identical to (max(1, F-511), 512)).
func CollectBlockHashesAscending(ms *chain.MomentumStore, number, amount uint64) ([]types.Hash, error) {
	if ms == nil || amount == 0 {
		return nil, nil
	}
	if amount > MaxHashFetch {
		amount = MaxHashFetch
	}
	frontier, err := ms.Identifier()
	if err != nil || frontier.Height == 0 {
		return nil, err
	}
	var startH, stopH uint64
	if number == 0 && amount == 1 {
		startH = 1
		if frontier.Height > MaxHashFetch {
			startH = frontier.Height - MaxHashFetch + 1
		}
		stopH = frontier.Height
	} else {
		var endH uint64
		if ^uint64(0)-number < amount-1 {
			endH = ^uint64(0)
		} else {
			endH = number + amount - 1
		}
		startH = number
		if startH == 0 {
			startH = 1
		}
		stopH = endH
		if stopH > frontier.Height {
			stopH = frontier.Height
		}
	}
	if startH > stopH {
		return nil, nil
	}
	avail := stopH - startH + 1
	out := make([]types.Hash, 0, avail)
	for h := startH; h <= stopH; h++ {
		m, err := ms.HeaderByHeight(h)
		if err != nil {
			return nil, err
		}
		if m == nil {
			break
		}
		out = append(out, m.Hash)
	}
	return out, nil
}

// CollectBlockHashesFromNumber resolves GetBlockHashesFromNumberMsg (0x18) in
// canonical Zenon wire order: descending (newest-first) over existing canonical
// heights in [number, number+min(amount, MaxHashFetch)-1] without coercing
// number==0 to 1 (P6-06, spec/08 §2.1).
func CollectBlockHashesFromNumber(ms *chain.MomentumStore, number, amount uint64) ([]types.Hash, error) {
	hashes, err := CollectBlockHashesAscending(ms, number, amount)
	if err != nil || len(hashes) <= 1 {
		return hashes, err
	}
	for i, j := 0, len(hashes)-1; i < j; i, j = i+1, j-1 {
		hashes[i], hashes[j] = hashes[j], hashes[i]
	}
	return hashes, nil
}

// BuildBlocksResponse serves GetBlocksMsg (0x15) per spec/08 §2.1 & P6-13:
//   - processes up to MaxBlockFetch (256) unique hashes,
//   - emits up to MaxBlocksResponse (128) blocks,
//   - checks SoftResponseLimit (2,097,152 B) AFTER appending each encoded block,
//   - strips Genesis height-1 Content & AccountBlocks via EncodeBlocksMsgWireRLP
//     and stops emitting further blocks after genesis (P6-13); genesis account
//     blocks are never read, since the reply would discard them (LUP-192),
//   - returns the raw BlocksMsg RLP payload plus exact lookup stats (uniqueCount, missCount).
func BuildBlocksResponse(ms *chain.MomentumStore, hashes []types.Hash) (payload []byte, blockCount int, uniqueCount uint64, missCount uint64, err error) {
	if len(hashes) > MaxBlockFetch {
		hashes = hashes[:MaxBlockFetch]
	}
	seen := make(map[types.Hash]struct{}, len(hashes))
	var body []byte

	for _, h := range hashes {
		if _, dup := seen[h]; dup {
			continue
		}
		seen[h] = struct{}{}
		uniqueCount++

		dm, loadErr := loadBlocksMsgDetailedMomentum(ms, h)
		if loadErr != nil {
			return nil, 0, uniqueCount, missCount, loadErr
		}
		if dm == nil {
			missCount++
			continue
		}
		enc, encErr := dm.EncodeBlocksMsgWireRLP()
		if encErr != nil {
			return nil, 0, uniqueCount, missCount, encErr
		}
		if len(body)+len(enc) > MaxMessageSize-16 {
			break
		}
		body = append(body, enc...)
		blockCount++
		// P6-13: stop response after emitting genesis height-1 momentum.
		if dm.Momentum != nil && dm.Momentum.Height == 1 {
			break
		}
		// Spec/08 §2.1: SoftResponseLimit (2,097,152 B) is checked AFTER append!
		// The comparison is strict: a body of exactly SoftResponseLimit bytes
		// goes on to the next hash; only a larger body ends the reply.
		if blockCount >= MaxBlocksResponse || len(body) > SoftResponseLimit {
			break
		}
	}

	out := rlp.AppendList(nil, body)
	if len(out) > MaxMessageSize {
		return nil, 0, uniqueCount, missCount, ErrMsgTooLarge
	}
	return out, blockCount, uniqueCount, missCount, nil
}
