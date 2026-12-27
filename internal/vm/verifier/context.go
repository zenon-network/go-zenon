package verifier

import (
	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// MomentumStoreLoader resolves a read-only MomentumStore at an arbitrary
// canonical (Hash, Height) together with its release function.
type MomentumStoreLoader func(hh types.HashHeight) (*chain.MomentumStore, func(), error)

// Context provides read-only chain state, protocol parameters, and optional
// Stage-2 pre-verification caches to the AccountBlock and Momentum verifiers.
type Context struct {
	momentumPool *chain.MomentumPool
	accountPool  *chain.AccountPool
	pinnedStore  *chain.MomentumStore
	storeLoader  MomentumStoreLoader
	params       *common.ProtocolParams

	preverifiedBlocks map[*nom.AccountBlock]*PreverifiedBlock
	preverifiedMom    *PreverifiedMomentum
}

// NewPoolContext constructs a verifier Context backed by a live MomentumPool
// and AccountPool. params defaults to common.AlphanetParams() when nil.
func NewPoolContext(mp *chain.MomentumPool, ap *chain.AccountPool, params *common.ProtocolParams) *Context {
	if params == nil {
		params = defaultAlphanetParams
	}
	return &Context{
		momentumPool: mp,
		accountPool:  ap,
		params:       params,
	}
}

// NewStoreContext constructs a verifier Context anchored to a pinned
// MomentumStore snapshot or momentum staging overlay. mp and ap may be nil;
// when ap is nil, AccountStoreAt resolves directly from ms.
func NewStoreContext(
	ms *chain.MomentumStore,
	mp *chain.MomentumPool,
	ap *chain.AccountPool,
	params *common.ProtocolParams,
) *Context {
	if params == nil {
		params = defaultAlphanetParams
	}
	return &Context{
		momentumPool: mp,
		accountPool:  ap,
		pinnedStore:  ms,
		params:       params,
	}
}

// Params returns the immutable ProtocolParams configured on ctx.
func (c *Context) Params() *common.ProtocolParams {
	if c == nil || c.params == nil {
		return defaultAlphanetParams
	}
	return c.params
}

// AccountPool returns the AccountPool configured on ctx (may be nil).
func (c *Context) AccountPool() *chain.AccountPool {
	if c == nil {
		return nil
	}
	return c.accountPool
}

// HasStoreLoader reports whether ctx can resolve historical MomentumStores
// beyond pinnedStore (via an explicit storeLoader or momentumPool).
func (c *Context) HasStoreLoader() bool {
	return c != nil && (c.storeLoader != nil || c.momentumPool != nil)
}

// WithMomentumStoreLoader returns a shallow copy of ctx with a custom
// historical MomentumStoreLoader.
func (c *Context) WithMomentumStoreLoader(loader MomentumStoreLoader) *Context {
	if c == nil {
		return &Context{storeLoader: loader, params: common.AlphanetParams()}
	}
	cp := *c
	cp.storeLoader = loader
	return &cp
}

// WithPreverified returns a shallow copy of ctx with pre-verified block
// verdicts attached for Stage-2 -> Stage-4 handoff.
func (c *Context) WithPreverified(blocks ...*PreverifiedBlock) *Context {
	var cp Context
	if c != nil {
		cp = *c
	} else {
		cp.params = common.AlphanetParams()
	}
	m := make(map[*nom.AccountBlock]*PreverifiedBlock, len(cp.preverifiedBlocks)+len(blocks))
	for k, v := range cp.preverifiedBlocks {
		m[k] = v
	}
	for _, pv := range blocks {
		if pv != nil && pv.Block != nil {
			m[pv.Block] = pv
		}
	}
	cp.preverifiedBlocks = m
	return &cp
}

// WithMomentumStore returns a shallow copy of ctx bound to pinnedStore while
// preserving all other context fields (including any attached storeLoader and
// preverified verdicts) without re-cloning the preverified block map.
func (c *Context) WithMomentumStore(ms *chain.MomentumStore) *Context {
	var cp Context
	if c != nil {
		cp = *c
	} else {
		cp.params = defaultAlphanetParams
	}
	cp.pinnedStore = ms
	return &cp
}

// WithPreverifiedMomentum returns a shallow copy of ctx with a Stage-2
// PreverifiedMomentum (and its nested block verdicts) attached.
func (c *Context) WithPreverifiedMomentum(pm *PreverifiedMomentum) *Context {
	var cp Context
	if c != nil {
		cp = *c
	} else {
		cp.params = common.AlphanetParams()
	}
	cp.preverifiedMom = pm
	if pm != nil && len(pm.Blocks) > 0 {
		m := make(map[*nom.AccountBlock]*PreverifiedBlock, len(cp.preverifiedBlocks)+len(pm.Blocks))
		for k, v := range cp.preverifiedBlocks {
			m[k] = v
		}
		for k, v := range pm.Blocks {
			if k != nil && v != nil && v.Block == k {
				m[k] = v
			}
		}
		cp.preverifiedBlocks = m
	}
	return &cp
}

func (c *Context) preverifiedBlock(block *nom.AccountBlock) *PreverifiedBlock {
	if c == nil || block == nil || len(c.preverifiedBlocks) == 0 {
		return nil
	}
	pv := c.preverifiedBlocks[block]
	if pv != nil && pv.Block == block && pv.BlockHash == block.Hash {
		return pv
	}
	return nil
}

// FrontierStore acquires the frontier MomentumStore snapshot and its release fn.
func (c *Context) FrontierStore() (*chain.MomentumStore, func(), error) {
	if c == nil {
		return nil, func() {}, chain.ErrNilStore
	}
	if c.pinnedStore != nil {
		return c.pinnedStore, func() {}, nil
	}
	if c.momentumPool != nil {
		ms, release := c.momentumPool.GetFrontierMomentumStore()
		if ms == nil {
			return nil, func() {}, chain.ErrMomentumPoolClosed
		}
		return ms, release, nil
	}
	return nil, func() {}, chain.ErrNilStore
}

// MomentumStoreAt resolves the read-only MomentumStore at canonical hh.
func (c *Context) MomentumStoreAt(hh types.HashHeight) (*chain.MomentumStore, func(), error) {
	if c == nil {
		return nil, func() {}, chain.ErrNilStore
	}
	if hh.Height == 0 || hh.Hash == types.ZeroHash {
		return nil, func() {}, chain.ErrMomentumNotFound
	}
	if c.pinnedStore != nil {
		id, err := c.pinnedStore.Identifier()
		if err != nil {
			return nil, func() {}, err
		}
		if id == hh {
			return c.pinnedStore, func() {}, nil
		}
	}
	if c.storeLoader != nil {
		return c.storeLoader(hh)
	}
	if c.momentumPool != nil {
		return c.momentumPool.GetMomentumStoreAt(hh)
	}
	return nil, func() {}, chain.ErrMomentumNotFound
}

// AccountStoreAt resolves the read-only AccountStore positioned at (addr, hh).
// Returns (nil, noop, nil) if hh does not match addr's frontier or uncommitted chain.
func (c *Context) AccountStoreAt(
	frontierStore *chain.MomentumStore,
	addr types.Address,
	hh types.HashHeight,
) (*chain.AccountStore, func(), error) {
	if c != nil && c.accountPool != nil {
		as, release, err := c.accountPool.GetAccountStore(addr, hh)
		if err != nil {
			return nil, func() {}, err
		}
		if as != nil {
			return as, release, nil
		}
		release()
	}
	if frontierStore != nil {
		as := frontierStore.GetAccountStore(addr)
		curHH, err := as.Identifier()
		if err != nil {
			return nil, func() {}, err
		}
		if curHH == hh {
			return as, func() {}, nil
		}
	}
	return nil, func() {}, nil
}

// accountBlockContext holds resolved read-only stores for a single account
// block verification pass (spec/05 §3.1 #2).
type accountBlockContext struct {
	frontierStore    *chain.MomentumStore
	releaseFrontier  func()
	frontierMomentum *nom.Momentum
	frontierHH       types.HashHeight
	accountStore     *chain.AccountStore
	releaseAccount   func()
}

func (ac *accountBlockContext) release() {
	if ac == nil {
		return
	}
	if ac.releaseAccount != nil {
		ac.releaseAccount()
		ac.releaseAccount = nil
	}
	if ac.releaseFrontier != nil {
		ac.releaseFrontier()
		ac.releaseFrontier = nil
	}
}

func (ac *accountBlockContext) expectedChainID(params *common.ProtocolParams) uint64 {
	if ac != nil && ac.frontierMomentum != nil && ac.frontierMomentum.ChainIdentifier != 0 {
		return ac.frontierMomentum.ChainIdentifier
	}
	return params.ChainIdentifier()
}

// getAccountBlockContext implements exact spec/05 §3.1 #2 (getContext).
func getAccountBlockContext(ctx *Context, block *nom.AccountBlock) (*accountBlockContext, error) {
	if block == nil {
		return nil, vmerr.InternalError(nom.ErrNilAccountBlock)
	}
	if ctx == nil {
		return nil, vmerr.InternalError(chain.ErrNilStore)
	}

	if block.Height == 0 {
		return nil, vmerr.ErrABMHeightMissing
	}
	if block.Height == 1 && block.PreviousHash != types.ZeroHash {
		return nil, vmerr.ErrABPrevHashMustBeZero
	}
	if block.Height != 1 && block.PreviousHash == types.ZeroHash {
		return nil, vmerr.ErrABPrevHashMissing
	}
	if block.MomentumAcknowledged == types.ZeroHashHeight {
		return nil, vmerr.ErrABMAMustNotBeZero
	}

	frontierStore, releaseFrontier, err := ctx.FrontierStore()
	if err != nil {
		return nil, vmerr.InternalError(err)
	}

	ac := &accountBlockContext{
		frontierStore:   frontierStore,
		releaseFrontier: releaseFrontier,
	}

	frontierHH, err := frontierStore.Identifier()
	if err != nil {
		ac.release()
		return nil, vmerr.InternalError(err)
	}
	ac.frontierHH = frontierHH

	if frontierHH.Height > 0 {
		fm, err := frontierStore.FrontierHeader()
		if err != nil {
			ac.release()
			return nil, vmerr.InternalError(err)
		}
		ac.frontierMomentum = fm
	}

	if types.IsEmbeddedAddress(block.Address) {
		canonical, err := frontierStore.IsCanonical(block.MomentumAcknowledged)
		if err != nil {
			ac.release()
			return nil, vmerr.InternalError(err)
		}
		if !canonical {
			ac.release()
			return nil, vmerr.ErrABMAMissing
		}
	}

	// For any block carrying DescendantBlocks (d_0 .. d_{k-1} at heights
	// prevHeight+1 .. prevHeight+k and parent at prevHeight+k+1; spec/05 §4 #6,
	// P7-41), always anchor AccountStoreAt strictly at d_0.Previous() so both
	// ContractReceive linkage and chained non-ContractReceive descendant blocks
	// resolve against the first descendant's predecessor without panicking on nil.
	linkPrevHH := block.Previous()
	if len(block.DescendantBlocks) > 0 {
		first := block.DescendantBlocks[0]
		if block.BlockType == nom.BlockTypeContractReceive {
			if first == nil || first.Height == 0 {
				ac.release()
				return nil, vmerr.DescendantVerifyError(vmerr.ErrABMHeightMissing)
			}
			if first.Height == 1 && first.PreviousHash != types.ZeroHash {
				ac.release()
				return nil, vmerr.DescendantVerifyError(vmerr.ErrABPrevHashMustBeZero)
			}
			if first.Height != 1 && first.PreviousHash == types.ZeroHash {
				ac.release()
				return nil, vmerr.DescendantVerifyError(vmerr.ErrABPrevHashMissing)
			}
		} else if first == nil || first.Height == 0 {
			ac.release()
			return nil, vmerr.ErrABPreviousMissing
		}
		linkPrevHH = first.Previous()
	}

	as, releaseAccount, err := ctx.AccountStoreAt(frontierStore, block.Address, linkPrevHH)
	if err != nil {
		ac.release()
		return nil, vmerr.InternalError(err)
	}

	if as == nil {
		globalStore := frontierStore.GetAccountStore(block.Address)
		globalFrontier, err := globalStore.Frontier()
		if err != nil {
			ac.release()
			return nil, vmerr.InternalError(err)
		}
		if globalFrontier != nil && globalFrontier.Height > linkPrevHH.Height {
			if linkPrevHH.Hash != types.ZeroHash {
				byHash, err := globalStore.ByHash(linkPrevHH.Hash)
				if err != nil {
					ac.release()
					return nil, vmerr.InternalError(err)
				}
				if byHash != nil {
					ac.release()
					return nil, vmerr.ErrABPrevHasCementedOnTop
				}
			}
			ac.release()
			return nil, vmerr.ErrABPrevHeightExists
		}
		ac.release()
		return nil, vmerr.ErrABPreviousMissing
	}

	ac.accountStore = as
	ac.releaseAccount = releaseAccount
	return ac, nil
}
