package storage

type frontierIterator struct {
	inner               KVIterator
	seekBuf             [128]byte
	preserveEmptyValues bool
	fullDelete          bool
}

func (it *frontierIterator) entryHidden() bool {
	if !it.inner.Valid() {
		return false
	}
	val := it.inner.Value()
	if it.preserveEmptyValues {
		return len(val) == 0 || val[0] != frontierLiveTag
	}
	if !it.fullDelete && len(val) == 0 {
		return true
	}
	return false
}

func (it *frontierIterator) skipForward() bool {
	for it.inner.Valid() && it.entryHidden() {
		it.inner.Next()
	}
	return it.inner.Valid()
}

func (it *frontierIterator) skipBackward() bool {
	for it.inner.Valid() && it.entryHidden() {
		it.inner.Prev()
	}
	return it.inner.Valid()
}

func (it *frontierIterator) First() bool {
	if !it.inner.First() {
		return false
	}
	return it.skipForward()
}

func (it *frontierIterator) Last() bool {
	if !it.inner.Last() {
		return false
	}
	return it.skipBackward()
}

func (it *frontierIterator) Next() bool {
	if !it.inner.Next() {
		return false
	}
	return it.skipForward()
}

func (it *frontierIterator) Prev() bool {
	if !it.inner.Prev() {
		return false
	}
	return it.skipBackward()
}

func (it *frontierIterator) SeekGE(key []byte) bool {
	k := append(it.seekBuf[:0], PrefixFrontier)
	k = append(k, key...)
	if !it.inner.SeekGE(k) {
		return false
	}
	return it.skipForward()
}

func (it *frontierIterator) SeekLT(key []byte) bool {
	k := append(it.seekBuf[:0], PrefixFrontier)
	k = append(k, key...)
	if !it.inner.SeekLT(k) {
		return false
	}
	return it.skipBackward()
}

func (it *frontierIterator) Valid() bool {
	return it.inner.Valid() && !it.entryHidden()
}

func (it *frontierIterator) Key() []byte {
	if !it.Valid() {
		return nil
	}
	k := it.inner.Key()
	if len(k) < 1 {
		return nil
	}
	return k[1:]
}

func (it *frontierIterator) Value() []byte {
	if !it.Valid() {
		return nil
	}
	v := it.inner.Value()
	if it.preserveEmptyValues {
		return v[1:]
	}
	return v
}

func (it *frontierIterator) Error() error {
	return it.inner.Error()
}

func (it *frontierIterator) Close() error {
	return it.inner.Close()
}
