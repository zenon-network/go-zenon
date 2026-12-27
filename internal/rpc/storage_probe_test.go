package rpc_test

import (
	"bytes"
	"errors"
	"sync"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/rpc"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
)

// errProbeIterForbidden is returned to the handler when it opens an iterator
// on a probe that forbids them.
var errProbeIterForbidden = errors.New("storage probe: NewStorageIter is forbidden for this endpoint")

// storageProbe wraps the contract VmContexts built by one test's Backend
// (rpc.SetVmContextWrapper). It is owned by that test alone, so nothing is
// shared between tests and t.Parallel is safe. It records:
//
//   - views: VmContexts built, one per request that acquired a view;
//   - reads: every GetStorage key, in call order;
//   - iters and steps: iterators opened and their positioning calls.
//
// The test fails at the call if the handler opens an iterator while
// allowIters is false, or reaches storage around the probe through
// GetAccountStore or GetMomentumStore.
type storageProbe struct {
	t          *testing.T
	allowIters bool

	mu     sync.Mutex
	views  int
	reads  [][]byte
	iters  int
	steps  int
	onRead func(n int) // after the n-th read is recorded, before it runs
	onStep func(n int) // after the n-th iterator step is recorded, before it runs
}

// probeStats is what a probe recorded since the last take.
type probeStats struct {
	views int
	reads [][]byte
	iters int
	steps int
}

// newStorageProbe installs a probe on b. Call it before rpc.NewServer, which
// copies the Backend.
func newStorageProbe(t *testing.T, b *rpc.Backend, allowIters bool) *storageProbe {
	t.Helper()
	p := &storageProbe{t: t, allowIters: allowIters}
	rpc.SetVmContextWrapper(b, p.wrap)
	return p
}

func (p *storageProbe) wrap(v abi_common.VmContext) abi_common.VmContext {
	p.mu.Lock()
	p.views++
	p.mu.Unlock()
	return &probedVmContext{VmContext: v, p: p}
}

// take returns what the probe recorded and resets it.
func (p *storageProbe) take() probeStats {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := probeStats{views: p.views, reads: p.reads, iters: p.iters, steps: p.steps}
	p.views, p.reads, p.iters, p.steps = 0, nil, 0, 0
	return s
}

// setOnRead and setOnStep install a callback for the rest of the test.
func (p *storageProbe) setOnRead(fn func(n int)) {
	p.mu.Lock()
	p.onRead = fn
	p.mu.Unlock()
}

func (p *storageProbe) setOnStep(fn func(n int)) {
	p.mu.Lock()
	p.onStep = fn
	p.mu.Unlock()
}

func (p *storageProbe) step() {
	p.mu.Lock()
	p.steps++
	n, cb := p.steps, p.onStep
	p.mu.Unlock()
	if cb != nil {
		cb(n)
	}
}

type probedVmContext struct {
	abi_common.VmContext
	p *storageProbe
}

func (c *probedVmContext) GetStorage(key []byte) ([]byte, error) {
	c.p.mu.Lock()
	c.p.reads = append(c.p.reads, bytes.Clone(key))
	n, cb := len(c.p.reads), c.p.onRead
	c.p.mu.Unlock()
	if cb != nil {
		cb(n)
	}
	return c.VmContext.GetStorage(key)
}

func (c *probedVmContext) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	if !c.p.allowIters {
		c.p.t.Errorf("unexpected NewStorageIter(%x): this endpoint must use exact-key reads only", prefix)
		return nil, errProbeIterForbidden
	}
	it, err := c.VmContext.NewStorageIter(prefix)
	if err != nil {
		return nil, err
	}
	c.p.mu.Lock()
	c.p.iters++
	c.p.mu.Unlock()
	return &probedIter{KVIterator: it, p: c.p}, nil
}

func (c *probedVmContext) GetAccountStore() *chain.AccountStore {
	c.p.t.Errorf("unexpected GetAccountStore: storage reads must go through the probed VmContext")
	return c.VmContext.GetAccountStore()
}

func (c *probedVmContext) GetMomentumStore() *chain.MomentumStore {
	c.p.t.Errorf("unexpected GetMomentumStore: storage reads must go through the probed VmContext")
	return c.VmContext.GetMomentumStore()
}

// probedIter counts every positioning call of a wrapped iterator.
type probedIter struct {
	storage.KVIterator
	p *storageProbe
}

func (it *probedIter) First() bool            { it.p.step(); return it.KVIterator.First() }
func (it *probedIter) Last() bool             { it.p.step(); return it.KVIterator.Last() }
func (it *probedIter) Next() bool             { it.p.step(); return it.KVIterator.Next() }
func (it *probedIter) Prev() bool             { it.p.step(); return it.KVIterator.Prev() }
func (it *probedIter) SeekGE(key []byte) bool { it.p.step(); return it.KVIterator.SeekGE(key) }
func (it *probedIter) SeekLT(key []byte) bool { it.p.step(); return it.KVIterator.SeekLT(key) }
