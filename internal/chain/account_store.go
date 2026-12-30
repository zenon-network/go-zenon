package chain

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// Shared Store Version Keys (used by both MomentumStore and AccountStore; spec/03 §4.2).
const (
	KeyFrontierIdentifier byte = 0x00 // [0x00] -> HashHeightProto
	PrefixHeightByHash    byte = 0x01 // [0x01] || hash[32] -> be_u64(height)
	PrefixEntryByHeight   byte = 0x02 // [0x02] || be_u64(height) -> MomentumProto / AccountBlockProto
)

// AccountStore logical key prefixes (relative to account keyspace; spec/03 §4.2).
const (
	PrefixAccountBalance         byte = 0x03 // [0x03] || zts[10] -> 32B BE BigIntToBytes (never deleted!)
	PrefixAccountContractStorage byte = 0x04 // [0x04] || contractKey -> ABI bytes (or Delete)
	KeyAccountChainPlasma        byte = 0x05 // [0x05] -> 32B BE BigIntToBytes
	PrefixAccountReceivedBlock   byte = 0x06 // [0x06] || sendHash[32] -> be_u64(1) (8B)
	KeyAccountSequencerCursor    byte = 0x07 // [0x07] -> be_u64(seqCursor) (8B)
)

// beOne is the canonical 8-byte big-endian encoding of uint64(1) used for
// received/unreceived/pending marker values (spec/03 §4.2).
var beOne = [8]byte{0, 0, 0, 0, 0, 0, 0, 1}

// Chain store sentinel errors.
var (
	ErrReadOnly               = errors.New("chain: store is read-only")
	ErrCorruptEncoding        = errors.New("chain: corrupt database value encoding")
	ErrInsufficientBalance    = errors.New("insufficient balance for transfer")
	ErrBalanceOverflow        = errors.New("chain: token balance uint256 overflow")
	ErrChainPlasmaOverflow    = errors.New("chain: chain plasma uint256 overflow")
	ErrInvalidBlockHeight     = errors.New("chain: block height must be > 0")
	ErrAccountAddressMismatch = errors.New("chain: block address does not match account store")
	ErrNilStore               = errors.New("chain: nil store")
	ErrNilMailbox             = errors.New("chain: nil account mailbox")
)

// AccountStorePrefix builds the 21-byte MomentumStore prefix [0x03] || addr[20].
func AccountStorePrefix(addr types.Address) [1 + types.AddressSize]byte {
	var out [1 + types.AddressSize]byte
	out[0] = PrefixMomentumAccountStore
	copy(out[1:], addr[:])
	return out
}

// IsStoreFrontierKey reports whether relKey is one of the 3 Store Version Keys
// ([0x00], [0x01]||hash, [0x02]||be_u64(h)) written by SetFrontier.
func IsStoreFrontierKey(relKey []byte) bool {
	if len(relKey) == 0 {
		return false
	}
	return relKey[0] == KeyFrontierIdentifier ||
		relKey[0] == PrefixHeightByHash ||
		relKey[0] == PrefixEntryByHeight
}

// AccountChanges exports all staged mutations from an account-scoped FlatOverlay
// sorted strictly ascending, EXCLUDING the account's own 3 SetFrontier keys
// ([0x00], [0x01]||hash, [0x02]||be_u64(h)) for AccountBlock.ChangesHash (spec/03 §4.1).
func AccountChanges(overlay *storage.FlatOverlay) *storage.Patch {
	if overlay == nil {
		return storage.NewPatch()
	}
	return overlay.ChangesExcludingPrefixes(
		[]byte{KeyFrontierIdentifier},
		[]byte{PrefixHeightByHash},
		[]byte{PrefixEntryByHeight},
	)
}

// AccountChangesHash computes AccountBlock.ChangesHash = PatchHash(AccountChanges(overlay)).
func AccountChangesHash(overlay *storage.FlatOverlay) types.Hash {
	return AccountChanges(overlay).PatchHash()
}

// AccountStore provides typed access to a single Zenon account's state
// (frontier blocks, 32B-padded ZTS balances, contract KV storage, 32B-padded
// ChainPlasma, received-block markers, and embedded sequencer cursor).
//
// It operates cleanly in three modes:
//  1. Read-only over a storage.KVReader (e.g. *storage.FrontierView) + optional HotStateCache
//     with keyPrefix [0x03] || addr[20] (zero-alloc point reads).
//  2. Writable over an account-scoped *storage.FlatOverlay (prefix empty; base has [0x03]||addr).
//  3. Writable over a momentum-scoped *storage.FlatOverlay (prefix [0x03] || addr[20]).
type AccountStore struct {
	address   types.Address
	reader    storage.KVReader
	hot       *storage.HotStateCache
	overlay   *storage.FlatOverlay
	prefix    []byte
	prefixBuf [1 + types.AddressSize]byte
}

func (s *AccountStore) setPrefix(keyPrefix []byte) {
	if len(keyPrefix) == 0 {
		return
	}
	if len(keyPrefix) <= len(s.prefixBuf) {
		n := copy(s.prefixBuf[:], keyPrefix)
		s.prefix = s.prefixBuf[:n]
		return
	}
	s.prefix = append([]byte(nil), keyPrefix...)
}

// NewAccountStoreReader constructs a read-only AccountStore reading through hot
// and reader under keyPrefix (typically AccountStorePrefix(addr)).
func NewAccountStoreReader(addr types.Address, reader storage.KVReader, hot *storage.HotStateCache, keyPrefix []byte) *AccountStore {
	s := &AccountStore{
		address: addr,
		reader:  reader,
		hot:     hot,
	}
	s.setPrefix(keyPrefix)
	return s
}

// NewAccountStoreOverlay constructs a writable AccountStore backed by an
// account-scoped FlatOverlay (whose own keyPrefix already maps to [0x03]||addr).
func NewAccountStoreOverlay(addr types.Address, overlay *storage.FlatOverlay) *AccountStore {
	return &AccountStore{
		address: addr,
		overlay: overlay,
	}
}

// NewAccountStorePrefixedOverlay constructs a writable AccountStore backed by a
// parent (momentum-scoped) FlatOverlay under keyPrefix (typically [0x03]||addr).
func NewAccountStorePrefixedOverlay(addr types.Address, overlay *storage.FlatOverlay, keyPrefix []byte) *AccountStore {
	s := &AccountStore{
		address: addr,
		overlay: overlay,
	}
	s.setPrefix(keyPrefix)
	return s
}

// Address returns the Zenon address owned by this AccountStore.
func (s *AccountStore) Address() types.Address {
	return s.address
}

// ReadOnly reports whether s forbids mutations.
func (s *AccountStore) ReadOnly() bool {
	return s.overlay == nil
}

func (s *AccountStore) get(relKey []byte) ([]byte, bool, error) {
	var stackBuf [128]byte
	fullKey := storage.AppendPrefixedKey(stackBuf[:0], s.prefix, relKey)

	if s.overlay != nil {
		return s.overlay.Get(fullKey)
	}
	if s.hot != nil {
		if val, ok := s.hot.Get(fullKey); ok {
			return val, true, nil
		}
	}
	if s.reader == nil {
		return nil, false, nil
	}
	raw, closer, err := s.reader.Get(fullKey)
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

// KVReader returns a read-only storage.KVReader over this account's relative
// logical keyspace without decoding or re-encoding stored protobuf values.
func (s *AccountStore) KVReader() storage.KVReader {
	if s == nil {
		return emptyKVReader{}
	}
	if s.overlay == nil && s.hot == nil && len(s.prefix) == 0 && s.reader != nil {
		return s.reader
	}
	return &accountStoreRawKVReader{as: s}
}

type accountStoreRawKVReader struct {
	as *AccountStore
}

func (r *accountStoreRawKVReader) Get(relKey []byte) ([]byte, io.Closer, error) {
	if r == nil || r.as == nil {
		return nil, nopCloser{}, storage.ErrNotFound
	}
	if r.as.overlay == nil && r.as.hot == nil && r.as.reader != nil {
		var stackBuf [128]byte
		fullKey := storage.AppendPrefixedKey(stackBuf[:0], r.as.prefix, relKey)
		return r.as.reader.Get(fullKey)
	}
	val, ok, err := r.as.get(relKey)
	if err != nil {
		return nil, nopCloser{}, err
	}
	if !ok {
		return nil, nopCloser{}, storage.ErrNotFound
	}
	return val, nopCloser{}, nil
}

func (r *accountStoreRawKVReader) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	if r == nil || r.as == nil {
		return emptyIterator{}, nil
	}
	return r.as.newIter(lower, upper, nil)
}

func (s *AccountStore) put(relKey, val []byte) error {
	if s.overlay == nil {
		return ErrReadOnly
	}
	if len(s.prefix) == 0 {
		s.overlay.Put(relKey, val)
		return nil
	}
	var stackBuf [128]byte
	fullKey := storage.AppendPrefixedKey(stackBuf[:0], s.prefix, relKey)
	s.overlay.Put(fullKey, val)
	return nil
}

func (s *AccountStore) del(relKey []byte) error {
	if s.overlay == nil {
		return ErrReadOnly
	}
	if len(s.prefix) == 0 {
		s.overlay.Delete(relKey)
		return nil
	}
	var stackBuf [128]byte
	fullKey := storage.AppendPrefixedKey(stackBuf[:0], s.prefix, relKey)
	s.overlay.Delete(fullKey)
	return nil
}

func (s *AccountStore) newIter(relLower, relUpper []byte, extraStrip []byte) (storage.KVIterator, error) {
	if relUpper != nil && (len(relUpper) == 0 || (relLower != nil && bytes.Compare(relLower, relUpper) >= 0)) {
		return emptyIterator{}, nil
	}
	strip := storage.AppendPrefixedKey(nil, s.prefix, extraStrip)
	physLower := storage.AppendPrefixedKey(nil, s.prefix, relLower)
	var physUpper []byte
	if relUpper != nil {
		physUpper = storage.AppendPrefixedKey(nil, s.prefix, relUpper)
	} else if len(s.prefix) > 0 {
		physUpper = storage.PrefixUpperBound(s.prefix)
	}

	var inner storage.KVIterator
	var err error
	if s.overlay != nil {
		inner, err = s.overlay.NewIter(physLower, physUpper)
	} else if s.reader != nil {
		inner, err = s.reader.NewIter(physLower, physUpper)
	} else {
		return emptyIterator{}, nil
	}
	if err != nil {
		return nil, err
	}
	if len(strip) == 0 {
		return inner, nil
	}
	return &prefixStripIterator{
		inner:  inner,
		prefix: strip,
	}, nil
}

func (s *AccountStore) viewValue(relKey []byte, fn func([]byte) error) (bool, error) {
	var stackBuf [128]byte
	fullKey := storage.AppendPrefixedKey(stackBuf[:0], s.prefix, relKey)

	if s.overlay != nil {
		return s.overlay.ViewValue(fullKey, fn)
	}
	if s.hot != nil {
		if ok, err := s.hot.ViewValue(fullKey, fn); ok {
			return true, err
		}
	}
	if s.reader == nil {
		return false, nil
	}
	if view, ok := s.reader.(*storage.FrontierView); ok && view != nil {
		return view.ViewValue(fullKey, fn)
	}
	raw, closer, err := s.reader.Get(fullKey)
	if err != nil {
		if closer != nil {
			_ = closer.Close()
		}
		if errors.Is(err, storage.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	fnErr := fn(raw)
	closeErr := closer.Close()
	if fnErr != nil {
		return true, fnErr
	}
	if closeErr != nil {
		return true, closeErr
	}
	return true, nil
}

// Identifier returns the account's frontier (Hash, Height) from [0x00].
// Returns (ZeroHashHeight, nil) for an account with no blocks.
func (s *AccountStore) Identifier() (types.HashHeight, error) {
	var hh types.HashHeight
	ok, err := s.viewValue(frontierIdentifierKey[:], func(raw []byte) error {
		var decErr error
		hh, decErr = nom.DecodeHashHeightProto(raw)
		if decErr != nil {
			return fmt.Errorf("%w: account frontier identifier: %v", ErrCorruptEncoding, decErr)
		}
		return nil
	})
	if err != nil || !ok {
		return types.ZeroHashHeight, err
	}
	return hh, nil
}

// Frontier returns the account's latest AccountBlock, or (nil, nil) if empty.
func (s *AccountStore) Frontier() (*nom.AccountBlock, error) {
	hh, err := s.Identifier()
	if err != nil || hh.Height == 0 {
		return nil, err
	}
	return s.ByHeight(hh.Height)
}

// ByHeight returns the account block stored at [0x02] || be_u64(height),
// or (nil, nil) if absent or height == 0.
func (s *AccountStore) ByHeight(height uint64) (*nom.AccountBlock, error) {
	if height == 0 {
		return nil, nil
	}
	var key [9]byte
	key[0] = PrefixEntryByHeight
	binary.BigEndian.PutUint64(key[1:9], height)

	raw, ok, err := s.get(key[:])
	if err != nil || !ok {
		return nil, err
	}
	blk, err := nom.DeserializeAccountBlockProto(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: account block height %d: %v", ErrCorruptEncoding, height, err)
	}
	return blk, nil
}

// ByHash looks up the block height at [0x01] || hash[32] and returns the
// corresponding AccountBlock, or (nil, nil) if absent.
func (s *AccountStore) ByHash(hash types.Hash) (*nom.AccountBlock, error) {
	var key [1 + types.HashSize]byte
	key[0] = PrefixHeightByHash
	copy(key[1:], hash[:])

	raw, ok, err := s.get(key[:])
	if err != nil || !ok {
		return nil, err
	}
	if len(raw) != 8 {
		return nil, fmt.Errorf("%w: account height-by-hash len=%d", ErrCorruptEncoding, len(raw))
	}
	h := binary.BigEndian.Uint64(raw)
	if h == 0 {
		return nil, fmt.Errorf("%w: account height-by-hash stored zero height", ErrCorruptEncoding)
	}
	return s.ByHeight(h)
}

// MoreByHeight returns up to count account blocks starting from height (ascending).
func (s *AccountStore) MoreByHeight(height, count uint64) ([]*nom.AccountBlock, error) {
	if count == 0 {
		return nil, nil
	}
	start := height
	if start == 0 {
		start = 1
	}
	var lower [9]byte
	lower[0] = PrefixEntryByHeight
	binary.BigEndian.PutUint64(lower[1:9], start)
	upper := []byte{PrefixEntryByHeight + 1}

	it, err := s.newIter(lower[:], upper, nil)
	if err != nil {
		return nil, err
	}

	var out []*nom.AccountBlock
	for ok := it.First(); ok && uint64(len(out)) < count; ok = it.Next() {
		if len(it.Key()) != 9 {
			continue
		}
		blk, decErr := nom.DeserializeAccountBlockProto(it.Value())
		if decErr != nil {
			_ = it.Close()
			return nil, fmt.Errorf("%w: account block in range: %v", ErrCorruptEncoding, decErr)
		}
		out = append(out, blk)
	}
	iterErr := it.Error()
	closeErr := it.Close()
	if iterErr != nil {
		return nil, iterErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return out, nil
}

// GetBalance reads the account's 32-byte BE balance for zts from [0x03] || zts[10].
// Returns zero Uint256 when absent.
func (s *AccountStore) GetBalance(zts types.ZenonTokenStandard) (common.Uint256, error) {
	var key [1 + types.ZTSSize]byte
	key[0] = PrefixAccountBalance
	copy(key[1:], zts[:])

	var out common.Uint256
	ok, err := s.viewValue(key[:], func(raw []byte) error {
		if len(raw) != 32 {
			return fmt.Errorf("%w: balance len=%d, want 32", ErrCorruptEncoding, len(raw))
		}
		var b32 [32]byte
		copy(b32[:], raw)
		out = common.FromBytes32(b32)
		return nil
	})
	if err != nil || !ok {
		return common.Uint256{}, err
	}
	return out, nil
}

// SetBalance stores amt for zts at [0x03] || zts[10] as exact 32-byte big-endian
// BigIntToBytes (writing 32 zero bytes when amt == 0, NEVER deleting; spec/03 §4.2).
func (s *AccountStore) SetBalance(zts types.ZenonTokenStandard, amt common.Uint256) error {
	var key [1 + types.ZTSSize]byte
	key[0] = PrefixAccountBalance
	copy(key[1:], zts[:])
	b32 := amt.ToBytes32()
	return s.put(key[:], b32[:])
}

// AddBalance adds delta to zts balance and stores the exact 32-byte padded result.
func (s *AccountStore) AddBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	cur, err := s.GetBalance(zts)
	if err != nil {
		return err
	}
	next, overflow := cur.Add(delta)
	if overflow {
		return ErrBalanceOverflow
	}
	return s.SetBalance(zts, next)
}

// SubBalance subtracts delta from zts balance and stores the exact 32-byte padded
// result (32 zero bytes when balance hits 0, NEVER deleting).
func (s *AccountStore) SubBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	cur, err := s.GetBalance(zts)
	if err != nil {
		return err
	}
	next, underflow := cur.Sub(delta)
	if underflow {
		return ErrInsufficientBalance
	}
	return s.SetBalance(zts, next)
}

// GetBalanceMap returns all stored token balances under [0x03] || zts[10].
func (s *AccountStore) GetBalanceMap() (map[types.ZenonTokenStandard]common.Uint256, error) {
	it, err := s.newIter([]byte{PrefixAccountBalance}, []byte{PrefixAccountBalance + 1}, nil)
	if err != nil {
		return nil, err
	}

	out := make(map[types.ZenonTokenStandard]common.Uint256)
	for ok := it.First(); ok; ok = it.Next() {
		k := it.Key()
		if len(k) != 1+types.ZTSSize {
			_ = it.Close()
			return nil, fmt.Errorf("%w: balance key len=%d", ErrCorruptEncoding, len(k))
		}
		v := it.Value()
		if len(v) != 32 {
			_ = it.Close()
			return nil, fmt.Errorf("%w: balance value len=%d", ErrCorruptEncoding, len(v))
		}
		var zts types.ZenonTokenStandard
		copy(zts[:], k[1:])
		var b32 [32]byte
		copy(b32[:], v)
		out[zts] = common.FromBytes32(b32)
	}
	iterErr := it.Error()
	closeErr := it.Close()
	if iterErr != nil {
		return nil, iterErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return out, nil
}

// ChainPlasma returns the account's cumulative fused plasma spent from [0x05] (32B BE).
func (s *AccountStore) ChainPlasma() (common.Uint256, error) {
	raw, ok, err := s.get([]byte{KeyAccountChainPlasma})
	if err != nil || !ok {
		return common.Uint256{}, err
	}
	if len(raw) != 32 {
		return common.Uint256{}, fmt.Errorf("%w: chainPlasma len=%d, want 32", ErrCorruptEncoding, len(raw))
	}
	var b32 [32]byte
	copy(b32[:], raw)
	return common.FromBytes32(b32), nil
}

// SetChainPlasma writes the account's cumulative ChainPlasma to [0x05] as 32B BE.
func (s *AccountStore) SetChainPlasma(total common.Uint256) error {
	b32 := total.ToBytes32()
	return s.put([]byte{KeyAccountChainPlasma}, b32[:])
}

// AddChainPlasma increments cumulative ChainPlasma at [0x05] by delta (32B BE padded).
func (s *AccountStore) AddChainPlasma(delta uint64) error {
	cur, err := s.ChainPlasma()
	if err != nil {
		return err
	}
	next, overflow := cur.Add(common.FromUint64(delta))
	if overflow {
		return ErrChainPlasmaOverflow
	}
	return s.SetChainPlasma(next)
}

// IsReceived reports whether sendHash has been marked received at [0x06] || sendHash[32].
func (s *AccountStore) IsReceived(sendHash types.Hash) (bool, error) {
	var key [1 + types.HashSize]byte
	key[0] = PrefixAccountReceivedBlock
	copy(key[1:], sendHash[:])
	_, ok, err := s.get(key[:])
	return ok, err
}

// MarkAsReceived writes [0x06] || sendHash[32] -> be_u64(1) (exact 8 bytes).
func (s *AccountStore) MarkAsReceived(sendHash types.Hash) error {
	var key [1 + types.HashSize]byte
	key[0] = PrefixAccountReceivedBlock
	copy(key[1:], sendHash[:])
	return s.put(key[:], beOne[:])
}

// SequencerCursor reads the embedded FIFO sequencer cursor from [0x07] (default 0).
func (s *AccountStore) SequencerCursor() (uint64, error) {
	raw, ok, err := s.get([]byte{KeyAccountSequencerCursor})
	if err != nil || !ok {
		return 0, err
	}
	if len(raw) != 8 {
		return 0, fmt.Errorf("%w: sequencer cursor len=%d, want 8", ErrCorruptEncoding, len(raw))
	}
	return binary.BigEndian.Uint64(raw), nil
}

// SetSequencerCursor writes cursor as be_u64 to [0x07].
func (s *AccountStore) SetSequencerCursor(cursor uint64) error {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], cursor)
	return s.put([]byte{KeyAccountSequencerCursor}, buf[:])
}

// SequencerPopFront reads the next FIFO send header at SequencerCursor() from
// mailbox ([0x08] || be_u64(cursor)) and advances [0x07] to cursor + 1.
// Returns (nil, nil) without advancing the cursor when no entry exists at cursor.
func (s *AccountStore) SequencerPopFront(mailbox *AccountMailbox) (*types.AccountHeader, error) {
	if mailbox == nil {
		return nil, ErrNilMailbox
	}
	if mailbox.address != s.address {
		return nil, fmt.Errorf("%w: mailbox=%s store=%s", ErrMailboxAddressMismatch, mailbox.address, s.address)
	}
	if s.overlay == nil {
		return nil, ErrReadOnly
	}
	cursor, err := s.SequencerCursor()
	if err != nil {
		return nil, err
	}
	hdr, err := mailbox.SequencerFront(cursor)
	if err != nil || hdr == nil {
		return nil, err
	}
	if err := s.SetSequencerCursor(cursor + 1); err != nil {
		return nil, err
	}
	return hdr, nil
}

// GetStorage reads embedded contract storage key [0x04] || key.
func (s *AccountStore) GetStorage(key []byte) ([]byte, bool, error) {
	var stackBuf [128]byte
	rel := storage.AppendPrefixedKey(stackBuf[:0], []byte{PrefixAccountContractStorage}, key)
	return s.get(rel)
}

// SetStorage writes embedded contract storage key [0x04] || key -> val.
func (s *AccountStore) SetStorage(key, val []byte) error {
	var stackBuf [128]byte
	rel := storage.AppendPrefixedKey(stackBuf[:0], []byte{PrefixAccountContractStorage}, key)
	return s.put(rel, val)
}

// DeleteStorage deletes embedded contract storage key [0x04] || key.
func (s *AccountStore) DeleteStorage(key []byte) error {
	var stackBuf [128]byte
	rel := storage.AppendPrefixedKey(stackBuf[:0], []byte{PrefixAccountContractStorage}, key)
	return s.del(rel)
}

// NewStorageIter iterates over all embedded contract storage entries beginning
// with prefix, returning contract keys with the leading [0x04] prefix stripped.
func (s *AccountStore) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	relLower := storage.AppendPrefixedKey(nil, []byte{PrefixAccountContractStorage}, prefix)
	relUpper := storage.PrefixUpperBound(relLower)
	return s.newIter(relLower, relUpper, []byte{PrefixAccountContractStorage})
}

// SetFrontier writes the 3 Store Version Keys for block:
//   - [0x00] -> HashHeightProto
//   - [0x01] || block.Hash[32] -> be_u64(block.Height)
//   - [0x02] || be_u64(block.Height) -> AccountBlockProto
func (s *AccountStore) SetFrontier(block *nom.AccountBlock) error {
	if s.overlay == nil {
		return ErrReadOnly
	}
	if block == nil {
		return nom.ErrNilAccountBlock
	}
	if block.Height == 0 {
		return ErrInvalidBlockHeight
	}
	if block.Address != s.address {
		return fmt.Errorf("%w: block=%s store=%s", ErrAccountAddressMismatch, block.Address, s.address)
	}

	blkBytes, err := block.SerializeProto()
	if err != nil {
		return err
	}
	hhBytes := nom.SerializeHashHeightProto(block.Identifier())

	var hashKey [1 + types.HashSize]byte
	hashKey[0] = PrefixHeightByHash
	copy(hashKey[1:], block.Hash[:])

	var heightVal [8]byte
	binary.BigEndian.PutUint64(heightVal[:], block.Height)

	var heightKey [9]byte
	heightKey[0] = PrefixEntryByHeight
	copy(heightKey[1:9], heightVal[:])

	if err := s.put([]byte{KeyFrontierIdentifier}, hhBytes); err != nil {
		return err
	}
	if err := s.put(hashKey[:], heightVal[:]); err != nil {
		return err
	}
	return s.put(heightKey[:], blkBytes)
}

// ChangesExcludingFrontier returns the canonical sorted AccountStore Patch for
// AccountBlock.ChangesHash (excluding [0x00], [0x01], [0x02]).
// Only valid on an account-scoped overlay (empty prefix).
func (s *AccountStore) ChangesExcludingFrontier() *storage.Patch {
	if s.overlay == nil || len(s.prefix) > 0 {
		return storage.NewPatch()
	}
	return AccountChanges(s.overlay)
}

// prefixStripIterator wraps a storage.KVIterator and transparently strips a
// fixed key prefix on Key() while prepending it on SeekGE/SeekLT.
type prefixStripIterator struct {
	inner  storage.KVIterator
	prefix []byte
}

func (it *prefixStripIterator) First() bool { return it.inner.First() }
func (it *prefixStripIterator) Last() bool  { return it.inner.Last() }
func (it *prefixStripIterator) Next() bool  { return it.inner.Next() }
func (it *prefixStripIterator) Prev() bool  { return it.inner.Prev() }
func (it *prefixStripIterator) Valid() bool {
	if !it.inner.Valid() {
		return false
	}
	return bytes.HasPrefix(it.inner.Key(), it.prefix)
}

func (it *prefixStripIterator) SeekGE(key []byte) bool {
	var stackBuf [128]byte
	return it.inner.SeekGE(storage.AppendPrefixedKey(stackBuf[:0], it.prefix, key))
}

func (it *prefixStripIterator) SeekLT(key []byte) bool {
	var stackBuf [128]byte
	return it.inner.SeekLT(storage.AppendPrefixedKey(stackBuf[:0], it.prefix, key))
}

func (it *prefixStripIterator) Key() []byte {
	if !it.Valid() {
		return nil
	}
	return it.inner.Key()[len(it.prefix):]
}

func (it *prefixStripIterator) Value() []byte {
	if !it.Valid() {
		return nil
	}
	return it.inner.Value()
}

func (it *prefixStripIterator) Error() error { return it.inner.Error() }
func (it *prefixStripIterator) Close() error { return it.inner.Close() }

type emptyIterator struct{}

func (emptyIterator) First() bool        { return false }
func (emptyIterator) Last() bool         { return false }
func (emptyIterator) Next() bool         { return false }
func (emptyIterator) Prev() bool         { return false }
func (emptyIterator) SeekGE([]byte) bool { return false }
func (emptyIterator) SeekLT([]byte) bool { return false }
func (emptyIterator) Valid() bool        { return false }
func (emptyIterator) Key() []byte        { return nil }
func (emptyIterator) Value() []byte      { return nil }
func (emptyIterator) Error() error       { return nil }
func (emptyIterator) Close() error       { return nil }
