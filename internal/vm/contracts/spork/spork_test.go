package spork_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/engine"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/spork"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

type sporkTestCtx struct {
	overlay  *storage.FlatOverlay
	as       *chain.AccountStore
	frontier *nom.Momentum
	params   *common.ProtocolParams
}

func newSporkTestCtx(height uint64, params *common.ProtocolParams) *sporkTestCtx {
	ov := storage.NewFlatOverlay(nil, nil, nil)
	return &sporkTestCtx{
		overlay:  ov,
		as:       chain.NewAccountStoreOverlay(types.SporkContract, ov),
		frontier: &nom.Momentum{ChainIdentifier: 1, Height: height, TimestampUnix: 1_700_000_000},
		params:   params,
	}
}

func (c *sporkTestCtx) GetAccountStore() *chain.AccountStore          { return c.as }
func (c *sporkTestCtx) GetMomentumStore() *chain.MomentumStore        { return nil }
func (c *sporkTestCtx) FrontierMomentum() *nom.Momentum               { return c.frontier }
func (c *sporkTestCtx) GetBlock() *nom.AccountBlock                   { return nil }
func (c *sporkTestCtx) Params() *common.ProtocolParams                { return c.params }
func (c *sporkTestCtx) EpochStatsProvider() engine.EpochStatsProvider { return nil }
func (c *sporkTestCtx) IsSporkActive(types.Hash) bool                 { return false }
func (c *sporkTestCtx) SporkMask() uint8                              { return 0 }
func (c *sporkTestCtx) GetStorage(key []byte) ([]byte, error) {
	v, ok, err := c.as.GetStorage(key)
	if err != nil || !ok {
		return nil, err
	}
	return v, nil
}
func (c *sporkTestCtx) SetStorage(key, val []byte) error { return c.as.SetStorage(key, val) }
func (c *sporkTestCtx) DeleteStorage(key []byte) error   { return c.as.DeleteStorage(key) }
func (c *sporkTestCtx) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	return c.as.NewStorageIter(prefix)
}
func (c *sporkTestCtx) Balance(zts types.ZenonTokenStandard) (common.Uint256, error) {
	return c.as.GetBalance(zts)
}
func (c *sporkTestCtx) AddBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.AddBalance(zts, delta)
}
func (c *sporkTestCtx) SubBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.SubBalance(zts, delta)
}
func (c *sporkTestCtx) EmitContractSend(to types.Address, zts types.ZenonTokenStandard, amount common.Uint256, data []byte) *nom.AccountBlock {
	return abi_common.NewContractSendBlock(types.SporkContract, to, zts, amount, data)
}

func TestSporkSelectorsMatchSHA3(t *testing.T) {
	t.Parallel()

	a := spork.ABI()
	cases := []struct {
		name string
		sig  string
		want [4]byte
	}{
		{"CreateSpork", "CreateSpork(string,string)", spork.SelectorCreateSpork},
		{"ActivateSpork", "ActivateSpork(hash)", spork.SelectorActivateSpork},
	}
	for _, tc := range cases {
		m, ok := a.Methods[tc.name]
		if !ok || m.Sig() != tc.sig {
			t.Fatalf("method %s sig = %q, want %q", tc.name, m.Sig(), tc.sig)
		}
		sum := crypto.SHA3256([]byte(tc.sig))
		var h4 [4]byte
		copy(h4[:], sum[:4])
		if m.Id() != tc.want || h4 != tc.want {
			t.Fatalf("method %s selector = %x, want %x", tc.name, m.Id(), tc.want)
		}
	}
}

func TestCreateVsActivateAsymmetricCheckOrder(t *testing.T) {
	t.Parallel()

	sporkAddr := types.Address{0x00, 0xaa, 0x11}
	otherAddr := types.Address{0x00, 0xbb, 0x22}
	params := common.AlphanetParams().WithGenesis(1000, sporkAddr)
	contract := spork.NewContract(params)
	createM, _ := contract.GetMethod(spork.SelectorCreateSpork)
	activateM, _ := contract.GetMethod(spork.SelectorActivateSpork)

	// CRITICAL spec/06 §7 asymmetry:
	// CreateSpork: 1) sender (ErrPermissionDenied), 2) Amount!=0 (ErrInvalidTokenOrAmount BEFORE unpack!),
	//              3) unpack (ErrForbiddenParam NOT ErrUnpackError!), 4) repack, 5) length bounds (ErrForbiddenParam).
	if err := createM.ValidateSendBlock(&nom.AccountBlock{Address: otherAddr, Amount: common.FromUint64(1), Data: []byte{0xff}}); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("CreateSpork unauthorized = %v, want ErrPermissionDenied", err)
	}
	if err := createM.ValidateSendBlock(&nom.AccountBlock{Address: sporkAddr, Amount: common.FromUint64(1), Data: []byte{0xff}}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("CreateSpork nonzero+badData = %v, want ErrInvalidTokenOrAmount (Amount BEFORE unpack!)", err)
	}
	if err := createM.ValidateSendBlock(&nom.AccountBlock{Address: sporkAddr, Amount: common.ZeroUint256(), Data: []byte{0xff}}); !errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("CreateSpork badData = %v, want ErrForbiddenParam (NOT ErrUnpackError!)", err)
	}

	// Length boundaries: name in [5, 40], description in [0, 400].
	packCreate := func(n, d string) []byte {
		b, err := spork.ABI().PackMethod("CreateSpork", n, d)
		if err != nil {
			t.Fatalf("pack CreateSpork: %v", err)
		}
		return b
	}
	if err := createM.ValidateSendBlock(&nom.AccountBlock{Address: sporkAddr, Data: packCreate("abcd", "")}); !errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("name len 4 = %v, want ErrForbiddenParam", err)
	}
	if err := createM.ValidateSendBlock(&nom.AccountBlock{Address: sporkAddr, Data: packCreate(strings.Repeat("a", 41), "")}); !errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("name len 41 = %v, want ErrForbiddenParam", err)
	}
	if err := createM.ValidateSendBlock(&nom.AccountBlock{Address: sporkAddr, Data: packCreate("valid", strings.Repeat("d", 401))}); !errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("desc len 401 = %v, want ErrForbiddenParam", err)
	}
	if err := createM.ValidateSendBlock(&nom.AccountBlock{Address: sporkAddr, Data: packCreate("12345", "")}); err != nil {
		t.Fatalf("name len 5, desc len 0 failed: %v", err)
	}
	if err := createM.ValidateSendBlock(&nom.AccountBlock{Address: sporkAddr, Data: packCreate(strings.Repeat("a", 40), strings.Repeat("d", 400))}); err != nil {
		t.Fatalf("name len 40, desc len 400 failed: %v", err)
	}

	// ActivateSpork: 1) sender (ErrPermissionDenied), 2) unpack (ErrUnpackError BEFORE Amount!),
	//                3) Amount!=0 (ErrInvalidTokenOrAmount), 4) repack.
	if err := activateM.ValidateSendBlock(&nom.AccountBlock{Address: otherAddr, Amount: common.FromUint64(1), Data: []byte{0xff}}); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("ActivateSpork unauthorized = %v, want ErrPermissionDenied", err)
	}
	if err := activateM.ValidateSendBlock(&nom.AccountBlock{Address: sporkAddr, Amount: common.FromUint64(1), Data: []byte{0xff}}); !errors.Is(err, vmerr.ErrUnpackError) {
		t.Fatalf("ActivateSpork nonzero+badData = %v, want ErrUnpackError (unpack BEFORE Amount!)", err)
	}
	actData, _ := spork.ABI().PackMethod("ActivateSpork", types.DynamicPlasmaSpork)
	if err := activateM.ValidateSendBlock(&nom.AccountBlock{Address: sporkAddr, Amount: common.FromUint64(1), Data: actData}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("ActivateSpork validData+nonzero = %v, want ErrInvalidTokenOrAmount", err)
	}
	// Canonical repack verification on valid ActivateSpork & CreateSpork.
	blkAct := &nom.AccountBlock{Address: sporkAddr, Data: append([]byte(nil), actData...)}
	if err := activateM.ValidateSendBlock(blkAct); err != nil || !bytes.Equal(blkAct.Data, actData) {
		t.Fatalf("ActivateSpork canonical repack failed: %v", err)
	}
}

func TestSporkLifecycleCommunityWindowAndChainIndexParity(t *testing.T) {
	t.Parallel()

	sporkAddr := types.Address{0x00, 0xaa, 0x11}
	params := common.AlphanetParams().WithGenesis(1000, sporkAddr)
	contract := spork.NewContract(params)
	createM, _ := contract.GetMethod(spork.SelectorCreateSpork)
	activateM, _ := contract.GetMethod(spork.SelectorActivateSpork)

	ctx := newSporkTestCtx(14_567_886, params)
	createData, _ := spork.ABI().PackMethod("CreateSpork", "DynamicPlasma", "Enables dynamic plasma")
	sporkID := types.Hash{0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x02}

	// CommunitySporkAddress denied at 14_567_886, allowed at 14_567_887 (Window 2 start).
	commCreate := &nom.AccountBlock{Hash: sporkID, Address: vmerr.CommunitySporkAddress, Data: createData}
	if _, err := createM.ReceiveBlock(ctx, commCreate); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("community CreateSpork at 14_567_886 = %v, want ErrPermissionDenied", err)
	}
	ctx.frontier.Height = 14_567_887
	if out, err := createM.ReceiveBlock(ctx, commCreate); err != nil || len(out) != 0 {
		t.Fatalf("community CreateSpork at 14_567_887 = (%+v, %v)", out, err)
	}

	info, err := spork.GetSporkInfo(ctx, sporkID)
	if err != nil || info.Id != sporkID || info.Name != "DynamicPlasma" || info.Description != "Enables dynamic plasma" || info.Activated || info.EnforcementHeight != 0 {
		t.Fatalf("GetSporkInfo after create = (%+v, %v)", info, err)
	}

	// Activate nonexistent -> ErrDataNonExistent.
	missingData, _ := spork.ABI().PackMethod("ActivateSpork", types.Hash{0x99})
	if _, err := activateM.ReceiveBlock(ctx, &nom.AccountBlock{Address: sporkAddr, Data: missingData}); !errors.Is(err, vmerr.ErrDataNonExistent) {
		t.Fatalf("ActivateSpork missing = %v, want ErrDataNonExistent", err)
	}

	// Activate via CommunitySporkAddress at height 14_567_900 -> EnforcementHeight = 14_567_906 (+6!).
	ctx.frontier.Height = 14_567_900
	actData, _ := spork.ABI().PackMethod("ActivateSpork", sporkID)
	if out, err := activateM.ReceiveBlock(ctx, &nom.AccountBlock{Address: vmerr.CommunitySporkAddress, Data: actData}); err != nil || len(out) != 0 {
		t.Fatalf("ActivateSpork = (%+v, %v)", out, err)
	}
	info, err = spork.GetSporkInfo(ctx, sporkID)
	if err != nil || !info.Activated || info.EnforcementHeight != 14_567_906 {
		t.Fatalf("GetSporkInfo after activate = (%+v, %v), want Activated=true EnforcementHeight=14567906", info, err)
	}

	// Double activate -> ErrAlreadyActivated.
	if _, err := activateM.ReceiveBlock(ctx, &nom.AccountBlock{Address: sporkAddr, Data: actData}); !errors.Is(err, vmerr.ErrAlreadyActivated) {
		t.Fatalf("double ActivateSpork = %v, want ErrAlreadyActivated", err)
	}

	// Activate with primary SporkAddress and nil frontier must fail cleanly (no nil-pointer panic).
	nilFrontierCtx := newSporkTestCtx(0, params)
	nilFrontierCtx.frontier = nil
	if _, err := createM.ReceiveBlock(nilFrontierCtx, &nom.AccountBlock{Hash: sporkID, Address: sporkAddr, Data: createData}); err != nil {
		t.Fatalf("CreateSpork with primary SporkAddress and nil frontier: %v", err)
	}
	if _, err := activateM.ReceiveBlock(nilFrontierCtx, &nom.AccountBlock{Address: sporkAddr, Data: actData}); !errors.Is(err, vmerr.ErrInvalidArguments) {
		t.Fatalf("ActivateSpork with primary SporkAddress and nil frontier = %v, want ErrInvalidArguments", err)
	}

	// Verify stored [0x01] || id bytes decode cleanly via chain.DecodeSporkRecord and match chain.SporkRecord.EncodeABI()!
	k := spork.SporkInfoKey(sporkID)
	raw, ok, err := ctx.as.GetStorage(k[:])
	if err != nil || !ok {
		t.Fatalf("missing [0x01]||id in AccountStore")
	}
	rec, err := chain.DecodeSporkRecord(raw)
	if err != nil {
		t.Fatalf("chain.DecodeSporkRecord failed: %v", err)
	}
	if rec.ID != sporkID || rec.Name != "DynamicPlasma" || rec.Description != "Enables dynamic plasma" || !rec.Activated || rec.EnforcementHeight != 14_567_906 {
		t.Fatalf("chain.DecodeSporkRecord = %+v", rec)
	}
	chainEnc, err := rec.EncodeABI()
	if err != nil || !bytes.Equal(raw, chainEnc) {
		t.Fatalf("sporkInfo ABI bytes differ from chain.SporkRecord.EncodeABI()")
	}
}
