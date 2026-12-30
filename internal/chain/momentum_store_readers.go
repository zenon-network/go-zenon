package chain

import (
	"bytes"
	"io"

	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// accountOverrideKVReader redirects reads under [0x03]||addr to an in-momentum
// per-account FlatOverlay while delegating all other keys to parent.
type accountOverrideKVReader struct {
	parent      storage.KVReader
	addrPrefix  [1 + types.AddressSize]byte
	acctOverlay *storage.FlatOverlay
}

func (r *accountOverrideKVReader) Get(key []byte) ([]byte, io.Closer, error) {
	if bytes.HasPrefix(key, r.addrPrefix[:]) {
		val, ok, err := r.acctOverlay.Get(key[len(r.addrPrefix):])
		if err != nil {
			return nil, nopCloser{}, err
		}
		if !ok {
			return nil, nopCloser{}, storage.ErrNotFound
		}
		return val, nopCloser{}, nil
	}
	return r.parent.Get(key)
}

func (r *accountOverrideKVReader) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	if upper != nil && (len(upper) == 0 || (lower != nil && bytes.Compare(lower, upper) >= 0)) {
		return emptyIterator{}, nil
	}
	addrEnd := storage.PrefixUpperBound(r.addrPrefix[:])
	// Disjoint from [addrPrefix, addrEnd): delegate directly to parent.
	if (upper != nil && bytes.Compare(upper, r.addrPrefix[:]) <= 0) ||
		(len(addrEnd) > 0 && len(lower) > 0 && bytes.Compare(lower, addrEnd) >= 0) {
		return r.parent.NewIter(lower, upper)
	}
	// Fast path: range contained entirely within [addrPrefix, addrEnd).
	if bytes.HasPrefix(lower, r.addrPrefix[:]) && upper != nil && len(addrEnd) > 0 && bytes.Compare(upper, addrEnd) <= 0 {
		return r.newAccountIter(lower, upper, addrEnd)
	}

	// Cross-prefix range overlapping [addrPrefix, addrEnd): partition into up to
	// 3 disjoint ordered segments so ranges starting before or ending after
	// addrPrefix still observe overlay writes and deletes.
	segs := make([]concatIterSegment, 0, 3)
	closeSegs := func() {
		for _, s := range segs {
			_ = s.it.Close()
		}
	}

	if len(lower) == 0 || bytes.Compare(lower, r.addrPrefix[:]) < 0 {
		beforeIt, err := r.parent.NewIter(lower, r.addrPrefix[:])
		if err != nil {
			closeSegs()
			return nil, err
		}
		segs = append(segs, concatIterSegment{
			it:    beforeIt,
			lower: append([]byte(nil), lower...),
			upper: append([]byte(nil), r.addrPrefix[:]...),
		})
	}

	midLower := r.addrPrefix[:]
	if len(lower) > 0 && bytes.Compare(lower, r.addrPrefix[:]) > 0 {
		midLower = lower
	}
	midUpper := addrEnd
	if upper != nil && (len(addrEnd) == 0 || bytes.Compare(upper, addrEnd) < 0) {
		midUpper = upper
	}
	midIt, err := r.newAccountIter(midLower, midUpper, addrEnd)
	if err != nil {
		closeSegs()
		return nil, err
	}
	segs = append(segs, concatIterSegment{
		it:    midIt,
		lower: append([]byte(nil), midLower...),
		upper: bytes.Clone(midUpper),
	})

	if len(addrEnd) > 0 && (upper == nil || bytes.Compare(upper, addrEnd) > 0) {
		afterIt, err := r.parent.NewIter(addrEnd, upper)
		if err != nil {
			closeSegs()
			return nil, err
		}
		segs = append(segs, concatIterSegment{
			it:    afterIt,
			lower: append([]byte(nil), addrEnd...),
			upper: bytes.Clone(upper),
		})
	}

	if len(segs) == 1 {
		return segs[0].it, nil
	}
	return &concatKVIterator{segs: segs, cur: -1}, nil
}

func (r *accountOverrideKVReader) newAccountIter(lower, upper, addrEnd []byte) (storage.KVIterator, error) {
	if upper != nil && (len(upper) == 0 || (lower != nil && bytes.Compare(lower, upper) >= 0)) {
		return emptyIterator{}, nil
	}
	relLower := lower[len(r.addrPrefix):]
	var relUpper []byte
	if upper != nil && len(upper) >= len(r.addrPrefix) && bytes.HasPrefix(upper, r.addrPrefix[:]) {
		relUpper = upper[len(r.addrPrefix):]
	} else if upper != nil && (len(addrEnd) == 0 || bytes.Compare(upper, addrEnd) < 0) {
		// Unreachable for valid bounds >= addrPrefix, defensive empty bound.
		return emptyIterator{}, nil
	}
	inner, err := r.acctOverlay.NewIter(relLower, relUpper)
	if err != nil {
		return nil, err
	}
	return &accountOverridePrefixIter{
		inner:  inner,
		prefix: r.addrPrefix[:],
		lower:  append([]byte(nil), lower...),
		upper:  bytes.Clone(upper),
	}, nil
}

type concatIterSegment struct {
	it    storage.KVIterator
	lower []byte
	upper []byte
}

type concatKVIterator struct {
	segs []concatIterSegment
	cur  int
}

func (c *concatKVIterator) First() bool {
	for i := range c.segs {
		if c.segs[i].it.First() {
			c.cur = i
			return true
		}
	}
	c.cur = -1
	return false
}

func (c *concatKVIterator) Last() bool {
	for i := len(c.segs) - 1; i >= 0; i-- {
		if c.segs[i].it.Last() {
			c.cur = i
			return true
		}
	}
	c.cur = -1
	return false
}

func (c *concatKVIterator) Next() bool {
	if c.cur < 0 || c.cur >= len(c.segs) {
		return false
	}
	if c.segs[c.cur].it.Next() {
		return true
	}
	for i := c.cur + 1; i < len(c.segs); i++ {
		if c.segs[i].it.First() {
			c.cur = i
			return true
		}
	}
	c.cur = -1
	return false
}

func (c *concatKVIterator) Prev() bool {
	if c.cur < 0 || c.cur >= len(c.segs) {
		return false
	}
	if c.segs[c.cur].it.Prev() {
		return true
	}
	for i := c.cur - 1; i >= 0; i-- {
		if c.segs[i].it.Last() {
			c.cur = i
			return true
		}
	}
	c.cur = -1
	return false
}

func (c *concatKVIterator) SeekGE(key []byte) bool {
	start := len(c.segs)
	for i := range c.segs {
		if c.segs[i].upper == nil || bytes.Compare(key, c.segs[i].upper) < 0 {
			start = i
			break
		}
	}
	for i := start; i < len(c.segs); i++ {
		var ok bool
		if i == start && (len(c.segs[i].lower) == 0 || bytes.Compare(key, c.segs[i].lower) >= 0) {
			ok = c.segs[i].it.SeekGE(key)
		} else {
			ok = c.segs[i].it.First()
		}
		if ok {
			c.cur = i
			return true
		}
	}
	c.cur = -1
	return false
}

func (c *concatKVIterator) SeekLT(key []byte) bool {
	start := -1
	for i := len(c.segs) - 1; i >= 0; i-- {
		if len(c.segs[i].lower) == 0 || bytes.Compare(key, c.segs[i].lower) > 0 {
			start = i
			break
		}
	}
	for i := start; i >= 0; i-- {
		var ok bool
		if i == start && (c.segs[i].upper == nil || bytes.Compare(key, c.segs[i].upper) <= 0) {
			ok = c.segs[i].it.SeekLT(key)
		} else {
			ok = c.segs[i].it.Last()
		}
		if ok {
			c.cur = i
			return true
		}
	}
	c.cur = -1
	return false
}

func (c *concatKVIterator) Valid() bool {
	return c.cur >= 0 && c.cur < len(c.segs) && c.segs[c.cur].it.Valid()
}

func (c *concatKVIterator) Key() []byte {
	if !c.Valid() {
		return nil
	}
	return c.segs[c.cur].it.Key()
}

func (c *concatKVIterator) Value() []byte {
	if !c.Valid() {
		return nil
	}
	return c.segs[c.cur].it.Value()
}

func (c *concatKVIterator) Error() error {
	for i := range c.segs {
		if err := c.segs[i].it.Error(); err != nil {
			return err
		}
	}
	return nil
}

func (c *concatKVIterator) Close() error {
	c.cur = -1
	var firstErr error
	for i := range c.segs {
		if err := c.segs[i].it.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

type accountOverridePrefixIter struct {
	inner  storage.KVIterator
	prefix []byte
	lower  []byte
	upper  []byte
	keyBuf []byte
	valid  bool
}

func (it *accountOverridePrefixIter) currentFullKey() []byte {
	if !it.inner.Valid() {
		return nil
	}
	ik := it.inner.Key()
	it.keyBuf = append(it.keyBuf[:0], it.prefix...)
	it.keyBuf = append(it.keyBuf, ik...)
	return it.keyBuf
}

func (it *accountOverridePrefixIter) inBounds() bool {
	if !it.inner.Valid() {
		return false
	}
	k := it.currentFullKey()
	if len(it.lower) > 0 && bytes.Compare(k, it.lower) < 0 {
		return false
	}
	if it.upper != nil && bytes.Compare(k, it.upper) >= 0 {
		return false
	}
	return true
}

func (it *accountOverridePrefixIter) First() bool {
	if !it.inner.First() {
		it.valid = false
		return false
	}
	for it.inner.Valid() {
		k := it.currentFullKey()
		if len(it.lower) > 0 && bytes.Compare(k, it.lower) < 0 {
			it.inner.Next()
			continue
		}
		if it.upper != nil && bytes.Compare(k, it.upper) >= 0 {
			it.valid = false
			return false
		}
		it.valid = true
		return true
	}
	it.valid = false
	return false
}

func (it *accountOverridePrefixIter) Last() bool {
	if !it.inner.Last() {
		it.valid = false
		return false
	}
	for it.inner.Valid() {
		k := it.currentFullKey()
		if it.upper != nil && bytes.Compare(k, it.upper) >= 0 {
			it.inner.Prev()
			continue
		}
		if len(it.lower) > 0 && bytes.Compare(k, it.lower) < 0 {
			it.valid = false
			return false
		}
		it.valid = true
		return true
	}
	it.valid = false
	return false
}

func (it *accountOverridePrefixIter) Next() bool {
	if !it.valid {
		return false
	}
	if !it.inner.Next() {
		it.valid = false
		return false
	}
	it.valid = it.inBounds()
	return it.valid
}

func (it *accountOverridePrefixIter) Prev() bool {
	if !it.valid {
		return false
	}
	if !it.inner.Prev() {
		it.valid = false
		return false
	}
	it.valid = it.inBounds()
	return it.valid
}

func (it *accountOverridePrefixIter) SeekGE(key []byte) bool {
	if it.upper != nil && bytes.Compare(key, it.upper) >= 0 {
		it.valid = false
		return false
	}
	if len(it.lower) > 0 && bytes.Compare(key, it.lower) < 0 {
		key = it.lower
	}
	if !bytes.HasPrefix(key, it.prefix) {
		if bytes.Compare(key, it.prefix) < 0 {
			return it.First()
		}
		it.valid = false
		return false
	}
	if !it.inner.SeekGE(key[len(it.prefix):]) {
		it.valid = false
		return false
	}
	it.valid = it.inBounds()
	return it.valid
}

func (it *accountOverridePrefixIter) SeekLT(key []byte) bool {
	if len(it.lower) > 0 && bytes.Compare(key, it.lower) <= 0 {
		it.valid = false
		return false
	}
	if it.upper != nil && bytes.Compare(key, it.upper) > 0 {
		key = it.upper
	}
	if !bytes.HasPrefix(key, it.prefix) {
		if bytes.Compare(key, it.prefix) > 0 {
			return it.Last()
		}
		it.valid = false
		return false
	}
	if !it.inner.SeekLT(key[len(it.prefix):]) {
		it.valid = false
		return false
	}
	it.valid = it.inBounds()
	return it.valid
}

func (it *accountOverridePrefixIter) Valid() bool { return it.valid }
func (it *accountOverridePrefixIter) Key() []byte {
	if !it.valid {
		return nil
	}
	return it.keyBuf
}
func (it *accountOverridePrefixIter) Value() []byte {
	if !it.valid {
		return nil
	}
	return it.inner.Value()
}
func (it *accountOverridePrefixIter) Error() error { return it.inner.Error() }
func (it *accountOverridePrefixIter) Close() error {
	it.valid = false
	return it.inner.Close()
}

type emptyKVReader struct{}

func (emptyKVReader) Get([]byte) ([]byte, io.Closer, error) {
	return nil, nopCloser{}, storage.ErrNotFound
}

func (emptyKVReader) NewIter(_, _ []byte) (storage.KVIterator, error) {
	return emptyIterator{}, nil
}

type momentumStoreRawKVReader struct {
	ms *MomentumStore
}

func (r *momentumStoreRawKVReader) Get(key []byte) ([]byte, io.Closer, error) {
	if r == nil || r.ms == nil {
		return nil, nopCloser{}, storage.ErrNotFound
	}
	val, ok, err := r.ms.get(key)
	if err != nil {
		return nil, nopCloser{}, err
	}
	if !ok {
		return nil, nopCloser{}, storage.ErrNotFound
	}
	return val, nopCloser{}, nil
}

func (r *momentumStoreRawKVReader) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	if r == nil || r.ms == nil {
		return emptyIterator{}, nil
	}
	return r.ms.newIter(lower, upper)
}
