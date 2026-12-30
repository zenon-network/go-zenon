package pebble

import (
	"errors"
	"io"

	cpebble "github.com/cockroachdb/pebble/v2"

	"github.com/zenon-network/go-zenon-v1/internal/storage"
)

var (
	_ storage.KVEngine         = (*kvEngineAdapter)(nil)
	_ storage.KVSnapshot       = (*kvSnapshotAdapter)(nil)
	_ storage.PrefixedKVReader = (*kvSnapshotAdapter)(nil)
	_ storage.KVBatch          = (*kvBatchAdapter)(nil)
	_ storage.KVIterator       = (*kvIteratorAdapter)(nil)
)

// AsKVEngine adapts a Pebble DB to the storage.KVEngine interface, translating
// pebble sentinel errors to storage sentinel errors with zero value copying.
// Returns nil if db is nil.
func AsKVEngine(db *DB) storage.KVEngine {
	if db == nil {
		return nil
	}
	return &kvEngineAdapter{db: db}
}

// AsKVEngine adapts d to the storage.KVEngine interface. Returns nil if d is nil.
func (d *DB) AsKVEngine() storage.KVEngine {
	return AsKVEngine(d)
}

func translateErr(err error) error {
	if err == nil {
		return nil
	}
	switch err {
	case ErrNotFound:
		return storage.ErrNotFound
	case ErrClosed:
		return storage.ErrClosed
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, cpebble.ErrNotFound) {
		return storage.ErrNotFound
	}
	if errors.Is(err, ErrClosed) || errors.Is(err, cpebble.ErrClosed) {
		return storage.ErrClosed
	}
	return err
}

type kvEngineAdapter struct {
	db *DB
}

func (a *kvEngineAdapter) Get(key []byte) ([]byte, io.Closer, error) {
	if a == nil || a.db == nil {
		return nil, nil, storage.ErrClosed
	}
	val, closer, err := a.db.Get(key)
	if err != nil {
		return nil, nil, translateErr(err)
	}
	return val, closer, nil
}

func (a *kvEngineAdapter) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	if a == nil || a.db == nil {
		return nil, storage.ErrClosed
	}
	it, err := a.db.NewIter(lower, upper)
	if err != nil {
		return nil, translateErr(err)
	}
	return &kvIteratorAdapter{it: it}, nil
}

func (a *kvEngineAdapter) NewSnapshot() storage.KVSnapshot {
	if a == nil || a.db == nil {
		return &kvSnapshotAdapter{}
	}
	return &kvSnapshotAdapter{snap: a.db.NewSnapshot()}
}

func (a *kvEngineAdapter) NewBatch() storage.KVBatch {
	if a == nil || a.db == nil {
		return &kvBatchAdapter{}
	}
	return &kvBatchAdapter{batch: a.db.NewBatch()}
}

func (a *kvEngineAdapter) Compact(start, end []byte) error {
	if a == nil || a.db == nil {
		return storage.ErrClosed
	}
	return translateErr(a.db.Compact(start, end))
}

func (a *kvEngineAdapter) Flush() error {
	if a == nil || a.db == nil {
		return storage.ErrClosed
	}
	return translateErr(a.db.Flush())
}

func (a *kvEngineAdapter) Close() error {
	if a == nil || a.db == nil {
		return nil
	}
	return translateErr(a.db.Close())
}

type kvSnapshotAdapter struct {
	snap *Snapshot
}

func (a *kvSnapshotAdapter) Get(key []byte) ([]byte, io.Closer, error) {
	if a == nil || a.snap == nil {
		return nil, nil, storage.ErrClosed
	}
	val, closer, err := a.snap.Get(key)
	if err != nil {
		return nil, nil, translateErr(err)
	}
	return val, closer, nil
}

func (a *kvSnapshotAdapter) GetPrefixed(prefix byte, key []byte) ([]byte, io.Closer, error) {
	if a == nil || a.snap == nil {
		return nil, nil, storage.ErrClosed
	}
	val, closer, err := a.snap.GetPrefixed(prefix, key)
	if err != nil {
		return nil, nil, translateErr(err)
	}
	return val, closer, nil
}

func (a *kvSnapshotAdapter) NewIter(lower, upper []byte) (storage.KVIterator, error) {
	if a == nil || a.snap == nil {
		return nil, storage.ErrClosed
	}
	it, err := a.snap.NewIter(lower, upper)
	if err != nil {
		return nil, translateErr(err)
	}
	return &kvIteratorAdapter{it: it}, nil
}

func (a *kvSnapshotAdapter) Close() error {
	if a == nil || a.snap == nil {
		return nil
	}
	return translateErr(a.snap.Close())
}

type kvBatchAdapter struct {
	batch *Batch
}

func (a *kvBatchAdapter) Set(key, value []byte) error {
	if a == nil || a.batch == nil {
		return storage.ErrClosed
	}
	return translateErr(a.batch.Set(key, value))
}

func (a *kvBatchAdapter) Delete(key []byte) error {
	if a == nil || a.batch == nil {
		return storage.ErrClosed
	}
	return translateErr(a.batch.Delete(key))
}

func (a *kvBatchAdapter) DeleteRange(start, end []byte) error {
	if a == nil || a.batch == nil {
		return storage.ErrClosed
	}
	return translateErr(a.batch.DeleteRange(start, end))
}

func (a *kvBatchAdapter) Commit(sync bool) error {
	if a == nil || a.batch == nil {
		return storage.ErrClosed
	}
	return translateErr(a.batch.Commit(sync))
}

func (a *kvBatchAdapter) Reset() {
	if a == nil || a.batch == nil {
		return
	}
	a.batch.Reset()
}

func (a *kvBatchAdapter) Count() int {
	if a == nil || a.batch == nil {
		return 0
	}
	return a.batch.Count()
}

func (a *kvBatchAdapter) Close() error {
	if a == nil || a.batch == nil {
		return nil
	}
	return translateErr(a.batch.Close())
}

type kvIteratorAdapter struct {
	it *Iterator
}

func (a *kvIteratorAdapter) First() bool {
	if a == nil || a.it == nil {
		return false
	}
	return a.it.First()
}

func (a *kvIteratorAdapter) Last() bool {
	if a == nil || a.it == nil {
		return false
	}
	return a.it.Last()
}

func (a *kvIteratorAdapter) Next() bool {
	if a == nil || a.it == nil {
		return false
	}
	return a.it.Next()
}

func (a *kvIteratorAdapter) Prev() bool {
	if a == nil || a.it == nil {
		return false
	}
	return a.it.Prev()
}

func (a *kvIteratorAdapter) SeekGE(key []byte) bool {
	if a == nil || a.it == nil {
		return false
	}
	return a.it.SeekGE(key)
}

func (a *kvIteratorAdapter) SeekLT(key []byte) bool {
	if a == nil || a.it == nil {
		return false
	}
	return a.it.SeekLT(key)
}

func (a *kvIteratorAdapter) Valid() bool {
	if a == nil || a.it == nil {
		return false
	}
	return a.it.Valid()
}

func (a *kvIteratorAdapter) Key() []byte {
	if a == nil || a.it == nil {
		return nil
	}
	return a.it.Key()
}

func (a *kvIteratorAdapter) Value() []byte {
	if a == nil || a.it == nil {
		return nil
	}
	return a.it.Value()
}

func (a *kvIteratorAdapter) Error() error {
	if a == nil || a.it == nil {
		return nil
	}
	return translateErr(a.it.Error())
}

func (a *kvIteratorAdapter) Close() error {
	if a == nil || a.it == nil {
		return nil
	}
	return translateErr(a.it.Close())
}
