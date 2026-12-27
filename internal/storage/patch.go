package storage

import (
	"bytes"
	"encoding/binary"
	"slices"
	"sync/atomic"

	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

const (
	patchTagDelete byte = 0x00
	patchTagPut    byte = 0x01
)

// PatchEntry represents a single deduplicated logical key mutation.
type PatchEntry struct {
	Key     []byte
	Value   []byte
	Deleted bool
}

// Patch holds a set of logical key-value mutations with last-write-wins
// deduplication and canonical lexicographical Dump/PatchHash serialization
// conforming to spec/03 §4.1.
type Patch struct {
	entries map[string]PatchEntry
	ordered atomic.Pointer[[]PatchEntry]
}

// NewPatch constructs an empty Patch.
func NewPatch() *Patch {
	return &Patch{
		entries: make(map[string]PatchEntry),
	}
}

// NewPatchWithCap constructs an empty Patch pre-sized for n entries.
func NewPatchWithCap(n int) *Patch {
	if n < 0 {
		n = 0
	}
	return &Patch{
		entries: make(map[string]PatchEntry, n),
	}
}

// newPreorderedPatch builds a Patch from a caller-provided deduplicated entry
// slice without re-sorting (used by FlatOverlay.Changes so its sort is the
// single canonical sort pass).
func newPreorderedPatch(ordered []PatchEntry) *Patch {
	m := make(map[string]PatchEntry, len(ordered))
	for _, e := range ordered {
		m[string(e.Key)] = e
	}
	p := &Patch{
		entries: m,
	}
	cp := ordered
	p.ordered.Store(&cp)
	return p
}

// Put records a Put(key, value) mutation, replacing any prior entry for key.
func (p *Patch) Put(key, value []byte) {
	if p.entries == nil {
		p.entries = make(map[string]PatchEntry)
	}
	kCopy := cloneBytes(key)
	vCopy := cloneBytes(value)
	p.entries[string(kCopy)] = PatchEntry{
		Key:     kCopy,
		Value:   vCopy,
		Deleted: false,
	}
	p.ordered.Store(nil)
}

// Delete records a Delete(key) mutation, replacing any prior entry for key.
func (p *Patch) Delete(key []byte) {
	if p.entries == nil {
		p.entries = make(map[string]PatchEntry)
	}
	kCopy := cloneBytes(key)
	p.entries[string(kCopy)] = PatchEntry{
		Key:     kCopy,
		Value:   nil,
		Deleted: true,
	}
	p.ordered.Store(nil)
}

// Get returns a copy of the mutation recorded for key, if present.
func (p *Patch) Get(key []byte) (PatchEntry, bool) {
	if p == nil || len(p.entries) == 0 {
		return PatchEntry{}, false
	}
	e, ok := p.entries[string(key)]
	if !ok {
		return PatchEntry{}, false
	}
	out := PatchEntry{
		Key:     cloneBytes(e.Key),
		Deleted: e.Deleted,
	}
	if !e.Deleted {
		out.Value = cloneBytes(e.Value)
	}
	return out, true
}

// Has reports whether key has a recorded Put or Delete in p.
func (p *Patch) Has(key []byte) bool {
	if p == nil || len(p.entries) == 0 {
		return false
	}
	_, ok := p.entries[string(key)]
	return ok
}

// Len returns the number of unique keys mutated in p.
func (p *Patch) Len() int {
	if p == nil {
		return 0
	}
	return len(p.entries)
}

// Clone returns a deep copy of p.
func (p *Patch) Clone() *Patch {
	if p == nil {
		return NewPatch()
	}
	cp := NewPatchWithCap(len(p.entries))
	if ptr := p.ordered.Load(); ptr != nil {
		src := *ptr
		ord := make([]PatchEntry, len(src))
		for i, e := range src {
			ec := PatchEntry{
				Key:     cloneBytes(e.Key),
				Deleted: e.Deleted,
			}
			if !e.Deleted {
				ec.Value = cloneBytes(e.Value)
			}
			ord[i] = ec
			cp.entries[string(ec.Key)] = ec
		}
		cp.ordered.Store(&ord)
		return cp
	}
	for k, e := range p.entries {
		ec := PatchEntry{
			Key:     cloneBytes(e.Key),
			Deleted: e.Deleted,
		}
		if !e.Deleted {
			ec.Value = cloneBytes(e.Value)
		}
		cp.entries[k] = ec
	}
	return cp
}

// Merge applies all entries from other onto p (last-write-wins).
func (p *Patch) Merge(other *Patch) {
	if other == nil || len(other.entries) == 0 {
		return
	}
	if p.entries == nil {
		p.entries = make(map[string]PatchEntry, len(other.entries))
	}
	for _, e := range other.rawEntries() {
		if e.Deleted {
			p.Delete(e.Key)
		} else {
			p.Put(e.Key, e.Value)
		}
	}
}

// RemoveKeys deletes the listed keys from p in place and returns p.
func (p *Patch) RemoveKeys(keys ...[]byte) *Patch {
	if p == nil || len(p.entries) == 0 || len(keys) == 0 {
		return p
	}
	removed := false
	for _, k := range keys {
		if _, ok := p.entries[string(k)]; ok {
			delete(p.entries, string(k))
			removed = true
		}
	}
	if removed {
		p.ordered.Store(nil)
	}
	return p
}

// ExcludeKeys returns a fresh Patch containing all entries of p except those
// matching any key in keys (leaving p unmodified).
func (p *Patch) ExcludeKeys(keys ...[]byte) *Patch {
	if p == nil || len(p.entries) == 0 {
		return NewPatch()
	}
	excl := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		excl[string(k)] = struct{}{}
	}
	out := NewPatchWithCap(len(p.entries))
	for _, e := range p.rawEntries() {
		if _, skip := excl[string(e.Key)]; skip {
			continue
		}
		if e.Deleted {
			out.Delete(e.Key)
		} else {
			out.Put(e.Key, e.Value)
		}
	}
	return out
}

// ExcludePrefixes returns a fresh Patch containing all entries of p whose key
// does not start with any prefix in prefixes (leaving p unmodified).
func (p *Patch) ExcludePrefixes(prefixes ...[]byte) *Patch {
	if p == nil || len(p.entries) == 0 {
		return NewPatch()
	}
	out := NewPatchWithCap(len(p.entries))
	for _, e := range p.rawEntries() {
		skip := false
		for _, pref := range prefixes {
			if bytes.HasPrefix(e.Key, pref) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		if e.Deleted {
			out.Delete(e.Key)
		} else {
			out.Put(e.Key, e.Value)
		}
	}
	return out
}

// rawEntries returns entries in canonical ascending key order without copying
// the individual key/value slices (internal read-only helper). Memoized safely
// via atomic.Pointer so repeated callers (Dump, PatchHash, ApplyTo, ForEach)
// sort at most once even under concurrent read-only access.
func (p *Patch) rawEntries() []PatchEntry {
	if p == nil || len(p.entries) == 0 {
		return nil
	}
	if ptr := p.ordered.Load(); ptr != nil {
		return *ptr
	}
	out := make([]PatchEntry, 0, len(p.entries))
	for _, e := range p.entries {
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b PatchEntry) int {
		return bytes.Compare(a.Key, b.Key)
	})
	p.ordered.Store(&out)
	return out
}

// ForEach invokes fn for every mutation in p in strict ascending bytes.Compare
// key order without cloning key or value slices. Callers MUST treat key and
// value as read-only and copy them before retaining past fn's return.
// Iteration stops immediately if fn returns a non-nil error.
func (p *Patch) ForEach(fn func(key, value []byte, deleted bool) error) error {
	if p == nil || len(p.entries) == 0 {
		return nil
	}
	for _, e := range p.rawEntries() {
		if err := fn(e.Key, e.Value, e.Deleted); err != nil {
			return err
		}
	}
	return nil
}

// Entries returns all mutations in strict ascending bytes.Compare key order
// with independent copies of keys and values.
func (p *Patch) Entries() []PatchEntry {
	raw := p.rawEntries()
	if len(raw) == 0 {
		return nil
	}
	out := make([]PatchEntry, len(raw))
	for i, e := range raw {
		ec := PatchEntry{
			Key:     cloneBytes(e.Key),
			Deleted: e.Deleted,
		}
		if !e.Deleted {
			ec.Value = cloneBytes(e.Value)
		}
		out[i] = ec
	}
	return out
}

func uvarintLen(x uint64) int {
	n := 1
	for x >= 0x80 {
		x >>= 7
		n++
	}
	return n
}

// Dump serializes p in exact canonical Zenon Patch.Dump() format (spec/03 §4.1):
//   - Put(k, v): [0x01] || uvarint(|k|) || k || uvarint(|v|) || v
//   - Delete(k): [0x00] || uvarint(|k|) || k
//
// Entries are emitted in strictly ascending lexicographical key order with zero
// duplicate keys. An empty patch dumps to nil (empty byte slice).
func (p *Patch) Dump() []byte {
	entries := p.rawEntries()
	if len(entries) == 0 {
		return nil
	}

	total := 0
	for _, e := range entries {
		total += 1 + uvarintLen(uint64(len(e.Key))) + len(e.Key)
		if !e.Deleted {
			total += uvarintLen(uint64(len(e.Value))) + len(e.Value)
		}
	}

	buf := make([]byte, 0, total)
	for _, e := range entries {
		if e.Deleted {
			buf = append(buf, patchTagDelete)
			buf = binary.AppendUvarint(buf, uint64(len(e.Key)))
			buf = append(buf, e.Key...)
		} else {
			buf = append(buf, patchTagPut)
			buf = binary.AppendUvarint(buf, uint64(len(e.Key)))
			buf = append(buf, e.Key...)
			buf = binary.AppendUvarint(buf, uint64(len(e.Value)))
			buf = append(buf, e.Value...)
		}
	}
	return buf
}

// ForEachPatchBytes streams every entry in a canonical binary Patch.Dump()
// payload in strictly ascending key order while enforcing the exact same wire
// invariants as DecodePatch: valid tags, canonical minimal LEB128 uvarints,
// remaining byte bounds, strictly ascending unique keys, and exact EOF.
//
// Keys and values alias data directly (zero allocations) and must not be
// retained past fn's return. Passing fn == nil performs pure wire validation.
// Returning a non-nil error from fn stops iteration immediately and returns
// that error to the caller.
func ForEachPatchBytes(data []byte, fn func(key, value []byte, deleted bool) error) error {
	if len(data) == 0 {
		return nil
	}
	var prevKey []byte
	hasPrev := false

	off := 0
	for off < len(data) {
		tag := data[off]
		off++
		if tag != patchTagDelete && tag != patchTagPut {
			return ErrCorruptPatch
		}

		kLen, n := binary.Uvarint(data[off:])
		if n <= 0 || n != uvarintLen(kLen) {
			return ErrCorruptPatch
		}
		off += n
		if kLen > uint64(len(data)-off) {
			return ErrCorruptPatch
		}
		key := data[off : off+int(kLen)]
		off += int(kLen)

		if hasPrev && bytes.Compare(prevKey, key) >= 0 {
			return ErrCorruptPatch
		}
		hasPrev = true
		prevKey = key

		if tag == patchTagDelete {
			if fn != nil {
				if err := fn(key, nil, true); err != nil {
					return err
				}
			}
			continue
		}

		vLen, n := binary.Uvarint(data[off:])
		if n <= 0 || n != uvarintLen(vLen) {
			return ErrCorruptPatch
		}
		off += n
		if vLen > uint64(len(data)-off) {
			return ErrCorruptPatch
		}
		val := data[off : off+int(vLen)]
		off += int(vLen)

		if fn != nil {
			if err := fn(key, val, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// ValidatePatchBytes strictly validates a canonical binary Patch.Dump() payload
// without allocating a Patch map or copying keys/values. It enforces the exact
// same wire invariants as DecodePatch: valid tags, canonical minimal LEB128
// uvarints, remaining byte bounds, strictly ascending unique keys, and exact EOF.
func ValidatePatchBytes(data []byte) error {
	return ForEachPatchBytes(data, nil)
}

// DecodePatch decodes a canonical binary Patch.Dump() payload, strictly
// validating tags, canonical minimal LEB128 uvarint encodings, remaining byte
// bounds (preventing OOM on forged lengths), strictly ascending unique key
// ordering, and exact EOF.
func DecodePatch(data []byte) (*Patch, error) {
	if len(data) == 0 {
		return NewPatch(), nil
	}
	var ordered []PatchEntry
	var prevKey []byte
	hasPrev := false

	off := 0
	for off < len(data) {
		tag := data[off]
		off++
		if tag != patchTagDelete && tag != patchTagPut {
			return nil, ErrCorruptPatch
		}

		kLen, n := binary.Uvarint(data[off:])
		if n <= 0 || n != uvarintLen(kLen) {
			return nil, ErrCorruptPatch
		}
		off += n
		if kLen > uint64(len(data)-off) {
			return nil, ErrCorruptPatch
		}
		key := data[off : off+int(kLen)]
		off += int(kLen)

		if hasPrev && bytes.Compare(prevKey, key) >= 0 {
			return nil, ErrCorruptPatch
		}
		hasPrev = true
		prevKey = key

		if tag == patchTagDelete {
			ordered = append(ordered, PatchEntry{
				Key:     cloneBytes(key),
				Value:   nil,
				Deleted: true,
			})
			continue
		}

		vLen, n := binary.Uvarint(data[off:])
		if n <= 0 || n != uvarintLen(vLen) {
			return nil, ErrCorruptPatch
		}
		off += n
		if vLen > uint64(len(data)-off) {
			return nil, ErrCorruptPatch
		}
		val := data[off : off+int(vLen)]
		off += int(vLen)
		ordered = append(ordered, PatchEntry{
			Key:     cloneBytes(key),
			Value:   cloneBytes(val),
			Deleted: false,
		})
	}
	return newPreorderedPatch(ordered), nil
}

// PatchHash computes the canonical FIPS-202 SHA3-256 digest of p.Dump() by
// streaming directly into a stack-allocated SHA3-256 sponge with zero heap
// allocations on already-ordered patches. An empty patch hashes to SHA3-256("").
func (p *Patch) PatchHash() types.Hash {
	h := crypto.NewSHA3256()
	entries := p.rawEntries()
	var uvar [binary.MaxVarintLen64]byte
	for _, e := range entries {
		if e.Deleted {
			_ = h.WriteByte(patchTagDelete)
			n := binary.PutUvarint(uvar[:], uint64(len(e.Key)))
			_, _ = h.Write(uvar[:n])
			_, _ = h.Write(e.Key)
		} else {
			_ = h.WriteByte(patchTagPut)
			n := binary.PutUvarint(uvar[:], uint64(len(e.Key)))
			_, _ = h.Write(uvar[:n])
			_, _ = h.Write(e.Key)
			n = binary.PutUvarint(uvar[:], uint64(len(e.Value)))
			_, _ = h.Write(uvar[:n])
			_, _ = h.Write(e.Value)
		}
	}
	return types.Hash(h.Sum())
}

// ApplyTo writes all mutations in p to dst in canonical sorted key order,
// prepending prefix to every logical key without allocating per-entry buffers
// on the heap for keys <= 128 bytes.
func (p *Patch) ApplyTo(dst KVBatch, prefix []byte) error {
	entries := p.rawEntries()
	if len(entries) == 0 {
		return nil
	}
	keyBuf := borrowKeyBuf()
	defer releaseKeyBuf(keyBuf)
	for _, e := range entries {
		var fullKey []byte
		if len(prefix) == 0 {
			fullKey = e.Key
		} else {
			fullKey = AppendPrefixedKey(keyBuf[:0], prefix, e.Key)
		}
		if e.Deleted {
			if err := dst.Delete(fullKey); err != nil {
				return err
			}
		} else {
			if err := dst.Set(fullKey, e.Value); err != nil {
				return err
			}
		}
	}
	return nil
}
