package chain

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// AccountMailbox logical key prefixes (relative to mailbox keyspace; spec/03 §4.2).
const (
	PrefixMailboxUnreceived        byte = 0x04 // [0x04] || sendHash[32] -> be_u64(1) (8B, permanent)
	PrefixMailboxPending           byte = 0x05 // [0x05] || sendHash[32] -> be_u64(1) (8B) on send; Delete on receive
	PrefixMailboxReceivingBlock    byte = 0x06 // [0x06] || sendHash[32] -> AccountHeaderProto (in sender's mailbox!)
	KeyMailboxSequencerNumInserted byte = 0x07 // [0x07] -> be_u64(numInserted) (8B)
	PrefixMailboxSequencerHeader   byte = 0x08 // [0x08] || be_u64(seqIdx) -> AccountHeaderProto (embedded FIFO)
)

// Mailbox sentinel errors.
var (
	ErrMailboxAddressMismatch = errors.New("chain: block address does not match mailbox owner")
	ErrNotSendBlock           = errors.New("chain: ConfirmSend requires a send block")
)

// AccountMailboxPrefix builds the 21-byte MomentumStore prefix [0x04] || addr[20].
func AccountMailboxPrefix(addr types.Address) [1 + types.AddressSize]byte {
	var out [1 + types.AddressSize]byte
	out[0] = PrefixMomentumAccountMailbox
	copy(out[1:], addr[:])
	return out
}

// AccountMailbox manages an account's incoming unreceived/pending sends,
// outgoing receive confirmations, and (for embedded contracts) the strict FIFO
// receive sequencer queue (spec/03 §4.2, spec/04 §3.1).
type AccountMailbox struct {
	address   types.Address
	reader    storage.KVReader
	hot       *storage.HotStateCache
	overlay   *storage.FlatOverlay
	prefix    []byte
	prefixBuf [1 + types.AddressSize]byte
}

func (m *AccountMailbox) setPrefix(keyPrefix []byte) {
	if len(keyPrefix) == 0 {
		return
	}
	if len(keyPrefix) <= len(m.prefixBuf) {
		n := copy(m.prefixBuf[:], keyPrefix)
		m.prefix = m.prefixBuf[:n]
		return
	}
	m.prefix = append([]byte(nil), keyPrefix...)
}

// NewAccountMailboxReader constructs a read-only AccountMailbox backed by hot
// and reader under keyPrefix (typically AccountMailboxPrefix(addr)).
func NewAccountMailboxReader(addr types.Address, reader storage.KVReader, hot *storage.HotStateCache, keyPrefix []byte) *AccountMailbox {
	m := &AccountMailbox{
		address: addr,
		reader:  reader,
		hot:     hot,
	}
	m.setPrefix(keyPrefix)
	return m
}

// NewAccountMailboxOverlay constructs a writable AccountMailbox backed by
// overlay under keyPrefix (typically AccountMailboxPrefix(addr), or empty for
// a standalone mailbox overlay).
func NewAccountMailboxOverlay(addr types.Address, overlay *storage.FlatOverlay, keyPrefix []byte) *AccountMailbox {
	m := &AccountMailbox{
		address: addr,
		overlay: overlay,
	}
	m.setPrefix(keyPrefix)
	return m
}

// Address returns the account address owning this mailbox.
func (m *AccountMailbox) Address() types.Address {
	return m.address
}

// ReadOnly reports whether m forbids mutations.
func (m *AccountMailbox) ReadOnly() bool {
	return m.overlay == nil
}

func (m *AccountMailbox) get(relKey []byte) ([]byte, bool, error) {
	var stackBuf [128]byte
	fullKey := storage.AppendPrefixedKey(stackBuf[:0], m.prefix, relKey)

	if m.overlay != nil {
		return m.overlay.Get(fullKey)
	}
	if m.hot != nil {
		if val, ok := m.hot.Get(fullKey); ok {
			return val, true, nil
		}
	}
	if m.reader == nil {
		return nil, false, nil
	}
	raw, closer, err := m.reader.Get(fullKey)
	if err != nil {
		if closer != nil {
			_ = closer.Close()
		}
		if errors.Is(err, storage.ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	out := make([]byte, len(raw))
	copy(out, raw)
	if closeErr := closer.Close(); closeErr != nil {
		return nil, false, closeErr
	}
	return out, true, nil
}

func (m *AccountMailbox) put(relKey, val []byte) error {
	if m.overlay == nil {
		return ErrReadOnly
	}
	if len(m.prefix) == 0 {
		m.overlay.Put(relKey, val)
		return nil
	}
	var stackBuf [128]byte
	fullKey := storage.AppendPrefixedKey(stackBuf[:0], m.prefix, relKey)
	m.overlay.Put(fullKey, val)
	return nil
}

func (m *AccountMailbox) del(relKey []byte) error {
	if m.overlay == nil {
		return ErrReadOnly
	}
	if len(m.prefix) == 0 {
		m.overlay.Delete(relKey)
		return nil
	}
	var stackBuf [128]byte
	fullKey := storage.AppendPrefixedKey(stackBuf[:0], m.prefix, relKey)
	m.overlay.Delete(fullKey)
	return nil
}

func (m *AccountMailbox) newIter(relLower, relUpper []byte) (storage.KVIterator, error) {
	if relUpper != nil && (len(relUpper) == 0 || (relLower != nil && bytes.Compare(relLower, relUpper) >= 0)) {
		return emptyIterator{}, nil
	}
	physLower := storage.AppendPrefixedKey(nil, m.prefix, relLower)
	var physUpper []byte
	if relUpper != nil {
		physUpper = storage.AppendPrefixedKey(nil, m.prefix, relUpper)
	} else if len(m.prefix) > 0 {
		physUpper = storage.PrefixUpperBound(m.prefix)
	}

	var inner storage.KVIterator
	var err error
	if m.overlay != nil {
		inner, err = m.overlay.NewIter(physLower, physUpper)
	} else if m.reader != nil {
		inner, err = m.reader.NewIter(physLower, physUpper)
	} else {
		return emptyIterator{}, nil
	}
	if err != nil {
		return nil, err
	}
	if len(m.prefix) == 0 {
		return inner, nil
	}
	return &prefixStripIterator{
		inner:  inner,
		prefix: append([]byte(nil), m.prefix...),
	}, nil
}

// ConfirmSend records a confirmed send block (UserSend or ContractSend) in the
// recipient's mailbox (spec/04 §3.1):
//  1. Writes [0x04] || sendBlock.Hash -> be_u64(1) (8B permanent index).
//  2. Writes [0x05] || sendBlock.Hash -> be_u64(1) (8B pending index).
//  3. If m.address is an embedded contract: appends sendBlock.Header() to
//     [0x08] || be_u64(numInserted+1) and increments [0x07] -> be_u64(numInserted+1).
func (m *AccountMailbox) ConfirmSend(sendBlock *nom.AccountBlock) error {
	if m.overlay == nil {
		return ErrReadOnly
	}
	if sendBlock == nil {
		return nom.ErrNilAccountBlock
	}
	if !sendBlock.IsSendBlock() {
		return ErrNotSendBlock
	}
	if sendBlock.ToAddress != m.address {
		return fmt.Errorf("%w: send.ToAddress=%s mailbox=%s", ErrMailboxAddressMismatch, sendBlock.ToAddress, m.address)
	}

	var unrecKey [1 + types.HashSize]byte
	unrecKey[0] = PrefixMailboxUnreceived
	copy(unrecKey[1:], sendBlock.Hash[:])
	if err := m.put(unrecKey[:], beOne[:]); err != nil {
		return err
	}

	var pendKey [1 + types.HashSize]byte
	pendKey[0] = PrefixMailboxPending
	copy(pendKey[1:], sendBlock.Hash[:])
	if err := m.put(pendKey[:], beOne[:]); err != nil {
		return err
	}

	if types.IsEmbeddedAddress(m.address) {
		k, err := m.SequencerNumInserted()
		if err != nil {
			return err
		}
		// Canonical Zenon embedded sequencer slots are 1-indexed: increment total
		// first, then store [0x08] || be_u64(next) and [0x07] -> be_u64(next).
		next := k + 1
		var seqKey [9]byte
		seqKey[0] = PrefixMailboxSequencerHeader
		binary.BigEndian.PutUint64(seqKey[1:9], next)
		if err := m.put(seqKey[:], nom.SerializeAccountHeaderProto(sendBlock.Header())); err != nil {
			return err
		}
		var nextBuf [8]byte
		binary.BigEndian.PutUint64(nextBuf[:], next)
		if err := m.put([]byte{KeyMailboxSequencerNumInserted}, nextBuf[:]); err != nil {
			return err
		}
	}

	return nil
}

// ConfirmReceive records a confirmed non-genesis receive block (spec/04 §3.1):
//  1. In senderMailbox, writes [0x06] || sendHash -> receiveHeader.Proto().
//  2. In recipient mailbox m, deletes [0x05] || sendHash (keeping permanent
//     [0x04] || sendHash and all other pending entries intact).
func (m *AccountMailbox) ConfirmReceive(senderMailbox *AccountMailbox, sendHash types.Hash, receiveHeader types.AccountHeader) error {
	if senderMailbox == nil {
		return ErrNilMailbox
	}
	if m.overlay == nil || senderMailbox.overlay == nil {
		return ErrReadOnly
	}
	if receiveHeader.Address != m.address {
		return fmt.Errorf("%w: receive.Address=%s mailbox=%s", ErrMailboxAddressMismatch, receiveHeader.Address, m.address)
	}

	var recvKey [1 + types.HashSize]byte
	recvKey[0] = PrefixMailboxReceivingBlock
	copy(recvKey[1:], sendHash[:])
	if err := senderMailbox.put(recvKey[:], nom.SerializeAccountHeaderProto(receiveHeader)); err != nil {
		return err
	}

	var pendKey [1 + types.HashSize]byte
	pendKey[0] = PrefixMailboxPending
	copy(pendKey[1:], sendHash[:])
	return m.del(pendKey[:])
}

// IsPending reports whether sendHash is currently unreceived in [0x05] || sendHash[32].
func (m *AccountMailbox) IsPending(sendHash types.Hash) (bool, error) {
	var key [1 + types.HashSize]byte
	key[0] = PrefixMailboxPending
	copy(key[1:], sendHash[:])
	_, ok, err := m.get(key[:])
	return ok, err
}

// WasSentTo reports whether sendHash was ever confirmed as sent to m.address
// in permanent index [0x04] || sendHash[32].
func (m *AccountMailbox) WasSentTo(sendHash types.Hash) (bool, error) {
	var key [1 + types.HashSize]byte
	key[0] = PrefixMailboxUnreceived
	copy(key[1:], sendHash[:])
	_, ok, err := m.get(key[:])
	return ok, err
}

// GetReceivingBlock reads the AccountHeader of the block that received sendHash
// from sender's mailbox key [0x06] || sendHash[32], or returns (nil, nil) if unreceived.
func (m *AccountMailbox) GetReceivingBlock(sendHash types.Hash) (*types.AccountHeader, error) {
	var key [1 + types.HashSize]byte
	key[0] = PrefixMailboxReceivingBlock
	copy(key[1:], sendHash[:])
	raw, ok, err := m.get(key[:])
	if err != nil || !ok {
		return nil, err
	}
	hdr, err := nom.DecodeAccountHeaderProto(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: receiving block header: %v", ErrCorruptEncoding, err)
	}
	return &hdr, nil
}

// GetPendingHashes returns a paginated slice of pending send hashes from [0x05]
// along with the total number of pending sends.
func (m *AccountMailbox) GetPendingHashes(pageIdx, pageSize uint32) ([]types.Hash, uint64, error) {
	it, err := m.newIter([]byte{PrefixMailboxPending}, []byte{PrefixMailboxPending + 1})
	if err != nil {
		return nil, 0, err
	}

	start := uint64(pageIdx) * uint64(pageSize)
	end := start + uint64(pageSize)

	var total uint64
	var page []types.Hash
	for ok := it.First(); ok; ok = it.Next() {
		k := it.Key()
		if len(k) != 1+types.HashSize {
			_ = it.Close()
			return nil, 0, fmt.Errorf("%w: pending mailbox key len=%d", ErrCorruptEncoding, len(k))
		}
		if pageSize > 0 && total >= start && total < end {
			var h types.Hash
			copy(h[:], k[1:])
			page = append(page, h)
		}
		total++
	}
	iterErr := it.Error()
	closeErr := it.Close()
	if iterErr != nil {
		return nil, 0, iterErr
	}
	if closeErr != nil {
		return nil, 0, closeErr
	}
	return page, total, nil
}

// SequencerNumInserted returns the embedded FIFO queue length from [0x07] (default 0).
func (m *AccountMailbox) SequencerNumInserted() (uint64, error) {
	raw, ok, err := m.get([]byte{KeyMailboxSequencerNumInserted})
	if err != nil || !ok {
		return 0, err
	}
	if len(raw) != 8 {
		return 0, fmt.Errorf("%w: sequencer numInserted len=%d, want 8", ErrCorruptEncoding, len(raw))
	}
	return binary.BigEndian.Uint64(raw), nil
}

// SequencerHeaderAt returns the send block header at embedded FIFO slot idx
// ([0x08] || be_u64(idx)), or (nil, nil) if absent.
func (m *AccountMailbox) SequencerHeaderAt(idx uint64) (*types.AccountHeader, error) {
	var key [9]byte
	key[0] = PrefixMailboxSequencerHeader
	binary.BigEndian.PutUint64(key[1:9], idx)
	raw, ok, err := m.get(key[:])
	if err != nil || !ok {
		return nil, err
	}
	hdr, err := nom.DecodeAccountHeaderProto(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: sequencer header idx=%d: %v", ErrCorruptEncoding, idx, err)
	}
	return &hdr, nil
}

// SequencerFront returns the next FIFO send header at 1-indexed slot cursor+1
// ([0x08] || be_u64(cursor+1)), or (nil, nil) if the queue has no entry there.
func (m *AccountMailbox) SequencerFront(cursor uint64) (*types.AccountHeader, error) {
	return m.SequencerHeaderAt(cursor + 1)
}
