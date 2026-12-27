package token_test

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
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

type tokenTestCtx struct {
	overlay  *storage.FlatOverlay
	as       *chain.AccountStore
	frontier *nom.Momentum
	params   *common.ProtocolParams
	sporks   map[types.Hash]bool
}

func newTokenTestCtx(params *common.ProtocolParams) *tokenTestCtx {
	ov := storage.NewFlatOverlay(nil, nil, nil)
	return &tokenTestCtx{
		overlay:  ov,
		as:       chain.NewAccountStoreOverlay(types.TokenContract, ov),
		frontier: &nom.Momentum{ChainIdentifier: 1, Height: 100, TimestampUnix: 1_700_000_000},
		params:   params,
		sporks:   make(map[types.Hash]bool),
	}
}

func (c *tokenTestCtx) GetAccountStore() *chain.AccountStore          { return c.as }
func (c *tokenTestCtx) GetMomentumStore() *chain.MomentumStore        { return nil }
func (c *tokenTestCtx) FrontierMomentum() *nom.Momentum               { return c.frontier }
func (c *tokenTestCtx) GetBlock() *nom.AccountBlock                   { return nil }
func (c *tokenTestCtx) Params() *common.ProtocolParams                { return c.params }
func (c *tokenTestCtx) EpochStatsProvider() engine.EpochStatsProvider { return nil }
func (c *tokenTestCtx) IsSporkActive(id types.Hash) bool              { return c.sporks[id] }
func (c *tokenTestCtx) SporkMask() uint8                              { return 0 }
func (c *tokenTestCtx) GetStorage(key []byte) ([]byte, error) {
	v, ok, err := c.as.GetStorage(key)
	if err != nil || !ok {
		return nil, err
	}
	return v, nil
}
func (c *tokenTestCtx) SetStorage(key, val []byte) error { return c.as.SetStorage(key, val) }
func (c *tokenTestCtx) DeleteStorage(key []byte) error   { return c.as.DeleteStorage(key) }
func (c *tokenTestCtx) NewStorageIter(prefix []byte) (storage.KVIterator, error) {
	return c.as.NewStorageIter(prefix)
}
func (c *tokenTestCtx) Balance(zts types.ZenonTokenStandard) (common.Uint256, error) {
	return c.as.GetBalance(zts)
}
func (c *tokenTestCtx) AddBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.AddBalance(zts, delta)
}
func (c *tokenTestCtx) SubBalance(zts types.ZenonTokenStandard, delta common.Uint256) error {
	return c.as.SubBalance(zts, delta)
}
func (c *tokenTestCtx) EmitContractSend(to types.Address, zts types.ZenonTokenStandard, amount common.Uint256, data []byte) *nom.AccountBlock {
	return abi_common.NewContractSendBlock(types.TokenContract, to, zts, amount, data)
}

func TestTokenSelectorsMatchSHA3(t *testing.T) {
	t.Parallel()

	a := token.ABI()
	cases := []struct {
		name string
		sig  string
		want [4]byte
	}{
		{"IssueToken", "IssueToken(string,string,string,uint256,uint256,uint8,bool,bool,bool)", token.SelectorIssueToken},
		{"Mint", "Mint(tokenStandard,uint256,address)", token.SelectorMint},
		{"Burn", "Burn()", token.SelectorBurn},
		{"UpdateToken", "UpdateToken(tokenStandard,address,bool,bool)", token.SelectorUpdateToken},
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

func TestCheckTokenOrdered11Steps(t *testing.T) {
	t.Parallel()

	params := common.AlphanetParams()
	valid := func() *token.IssueTokenParam {
		return &token.IssueTokenParam{
			TokenName:   "My-Token_1.0",
			TokenSymbol: "MTK1",
			TokenDomain: "zenon.network",
			TotalSupply: common.FromUint64(1_000),
			MaxSupply:   common.FromUint64(10_000),
			Decimals:    8,
			IsMintable:  true,
			IsBurnable:  true,
			IsUtility:   true,
		}
	}
	if err := token.CheckToken(valid(), params); err != nil {
		t.Fatalf("valid CheckToken failed: %v", err)
	}

	// Empty domain is explicitly valid (step 6 only runs when len(TokenDomain) != 0).
	pEmptyDom := valid()
	pEmptyDom.TokenDomain = ""
	if err := token.CheckToken(pEmptyDom, params); err != nil {
		t.Fatalf("empty domain failed: %v", err)
	}

	// MaxSupply == 2^255 - 1 is valid; 2^255 fails step 9.
	max255 := common.Uint256{0xffffffffffffffff, 0xffffffffffffffff, 0xffffffffffffffff, 0x7fffffffffffffff}
	over255 := common.Uint256{0, 0, 0, 0x8000000000000000}
	pMaxOK := valid()
	pMaxOK.MaxSupply = max255
	if err := token.CheckToken(pMaxOK, params); err != nil {
		t.Fatalf("MaxSupply=2^255-1 failed: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*token.IssueTokenParam)
		want   error
	}{
		{"1_empty_name", func(p *token.IssueTokenParam) { p.TokenName = "" }, vmerr.ErrTokenInvalidText},
		{"1_long_name", func(p *token.IssueTokenParam) { p.TokenName = strings.Repeat("a", 41) }, vmerr.ErrTokenInvalidText},
		{"2_empty_symbol", func(p *token.IssueTokenParam) { p.TokenSymbol = "" }, vmerr.ErrTokenInvalidText},
		{"2_long_symbol", func(p *token.IssueTokenParam) { p.TokenSymbol = "ABCDEFGHIJK" }, vmerr.ErrTokenInvalidText},
		{"3_long_domain", func(p *token.IssueTokenParam) { p.TokenDomain = strings.Repeat("a", 125) + ".com" }, vmerr.ErrTokenInvalidText},
		{"4_bad_name_leading_dash", func(p *token.IssueTokenParam) { p.TokenName = "-Bad" }, vmerr.ErrTokenInvalidText},
		{"4_bad_name_double_dash", func(p *token.IssueTokenParam) { p.TokenName = "Bad--Name" }, vmerr.ErrTokenInvalidText},
		{"4_bad_name_space", func(p *token.IssueTokenParam) { p.TokenName = "Bad Name" }, vmerr.ErrTokenInvalidText},
		{"5_bad_symbol_lowercase", func(p *token.IssueTokenParam) { p.TokenSymbol = "mtk" }, vmerr.ErrTokenInvalidText},
		{"6_bad_domain", func(p *token.IssueTokenParam) { p.TokenDomain = "not_a_domain" }, vmerr.ErrTokenInvalidText},
		{"7_reserved_ZNN", func(p *token.IssueTokenParam) { p.TokenSymbol = "ZNN" }, vmerr.ErrTokenInvalidText},
		{"7_reserved_QSR", func(p *token.IssueTokenParam) { p.TokenSymbol = "QSR" }, vmerr.ErrTokenInvalidText},
		{"8_decimals_19", func(p *token.IssueTokenParam) { p.Decimals = 19 }, vmerr.ErrTokenInvalidText},
		{"9_zero_max_supply", func(p *token.IssueTokenParam) {
			p.TotalSupply = common.ZeroUint256()
			p.MaxSupply = common.ZeroUint256()
		}, vmerr.ErrTokenInvalidAmount},
		{"9_over_2_255", func(p *token.IssueTokenParam) { p.MaxSupply = over255 }, vmerr.ErrTokenInvalidAmount},
		{"10_max_lt_total", func(p *token.IssueTokenParam) {
			p.TotalSupply = common.FromUint64(500)
			p.MaxSupply = common.FromUint64(499)
		}, vmerr.ErrTokenInvalidAmount},
		{"11_nonmintable_max_ne_total", func(p *token.IssueTokenParam) {
			p.IsMintable = false
			p.TotalSupply = common.FromUint64(500)
			p.MaxSupply = common.FromUint64(600)
		}, vmerr.ErrTokenInvalidAmount},
		// Precedence: text check (step 1..8) beats amount check (step 9..11).
		{"precedence_text_before_amount", func(p *token.IssueTokenParam) { p.TokenSymbol = "ZNN"; p.MaxSupply = common.ZeroUint256() }, vmerr.ErrTokenInvalidText},
	}

	for _, tc := range cases {
		p := valid()
		tc.mutate(p)
		if err := token.CheckToken(p, params); !errors.Is(err, tc.want) {
			t.Fatalf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestTokenIssueMintBurnUpdateLifecycle(t *testing.T) {
	t.Parallel()

	params := common.AlphanetParams()
	contract := token.NewContract(params)
	issueM, _ := contract.GetMethod(token.SelectorIssueToken)
	mintM, _ := contract.GetMethod(token.SelectorMint)
	burnM, _ := contract.GetMethod(token.SelectorBurn)
	updateM, _ := contract.GetMethod(token.SelectorUpdateToken)

	ctx := newTokenTestCtx(params)
	owner := types.Address{0x00, 0x01, 0x02}
	other := types.Address{0x00, 0x03, 0x04}
	fee := common.FromUint64(100_000_000)

	// 1. IssueToken with TotalSupply == 0 MUST STILL emit 1 ContractSend!
	issueData0, err := token.ABI().PackMethod("IssueToken", "ZeroStart", "ZST", "", common.ZeroUint256(), common.FromUint64(1000), uint8(8), true, false, true)
	if err != nil {
		t.Fatalf("pack IssueToken: %v", err)
	}
	// Wrong fee rejected.
	if err := issueM.ValidateSendBlock(&nom.AccountBlock{Address: owner, TokenStandard: types.ZnnTokenStandard, Amount: common.FromUint64(99_999_999), Data: issueData0}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("wrong fee = %v, want ErrInvalidTokenOrAmount", err)
	}
	issueHash := types.Hash{0xde, 0xad, 0x01}
	issueSend := &nom.AccountBlock{
		Hash:          issueHash,
		Address:       owner,
		TokenStandard: types.ZnnTokenStandard,
		Amount:        fee,
		Data:          issueData0,
	}
	out, err := issueM.ReceiveBlock(ctx, issueSend)
	if err != nil {
		t.Fatalf("IssueToken(0 supply): %v", err)
	}
	wantZTS := types.NewZenonTokenStandard(issueHash[:])
	if len(out) != 1 || out[0].ToAddress != owner || out[0].TokenStandard != wantZTS || !out[0].Amount.IsZero() || len(out[0].Data) != 0 {
		t.Fatalf("IssueToken(0 supply) emitted = %+v", out)
	}
	// Duplicate issue with same hash -> ErrIDNotUnique.
	if _, err := issueM.ReceiveBlock(ctx, issueSend); !errors.Is(err, vmerr.ErrIDNotUnique) {
		t.Fatalf("duplicate IssueToken = %v, want ErrIDNotUnique", err)
	}

	// 2. Mint: owner can mint to user (Data=[]) AND to embedded contract (Data=Donate 0xcb7f8b2a!).
	mintToUserData, _ := token.ABI().PackMethod("Mint", wantZTS, common.FromUint64(400), other)
	// Non-owner rejected even if embedded!
	if _, err := mintM.ReceiveBlock(ctx, &nom.AccountBlock{Address: types.PillarContract, Data: mintToUserData}); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("embedded minting issued ZTS = %v, want ErrPermissionDenied", err)
	}
	// Owner mints 400 to user -> Data == [].
	out, err = mintM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, Data: mintToUserData})
	if err != nil || len(out) != 1 || out[0].ToAddress != other || out[0].Amount != common.FromUint64(400) || len(out[0].Data) != 0 {
		t.Fatalf("Mint to user = (%+v, %v)", out, err)
	}
	// Owner mints 300 to AcceleratorContract -> Data == Donate (0xcb7f8b2a)!
	mintToEmbData, _ := token.ABI().PackMethod("Mint", wantZTS, common.FromUint64(300), types.AcceleratorContract)
	out, err = mintM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, Data: mintToEmbData})
	if err != nil || len(out) != 1 || out[0].ToAddress != types.AcceleratorContract || !bytes.Equal(out[0].Data, abi_common.PackDonate()) {
		t.Fatalf("Mint to embedded = (%+v, %v), want Data=Donate", out, err)
	}
	// Exceeding MaxSupply (700 + 301 > 1000) -> ErrTokenInvalidAmount.
	mintTooMuchData, _ := token.ABI().PackMethod("Mint", wantZTS, common.FromUint64(301), other)
	if _, err := mintM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, Data: mintTooMuchData}); !errors.Is(err, vmerr.ErrTokenInvalidAmount) {
		t.Fatalf("Mint over MaxSupply = %v, want ErrTokenInvalidAmount", err)
	}

	// 3. ZNN/QSR Mint caller check: MUST be IsEmbeddedAddress (even if owner matches a user!).
	if err := token.SaveTokenInfo(ctx, &token.TokenInfo{
		TokenStandard: types.ZnnTokenStandard,
		Owner:         owner,
		TokenName:     "Zenon",
		TokenSymbol:   "ZNN",
		TotalSupply:   common.FromUint64(1000),
		MaxSupply:     common.FromUint64(10_000),
		Decimals:      8,
		IsMintable:    true,
		IsBurnable:    true,
		IsUtility:     true,
	}); err != nil {
		t.Fatalf("seed ZNN: %v", err)
	}
	mintZnnData, _ := token.ABI().PackMethod("Mint", types.ZnnTokenStandard, common.FromUint64(50), other)
	if _, err := mintM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, Data: mintZnnData}); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("user minting ZNN = %v, want ErrPermissionDenied", err)
	}
	if out, err := mintM.ReceiveBlock(ctx, &nom.AccountBlock{Address: types.PillarContract, Data: mintZnnData}); err != nil || len(out) != 1 {
		t.Fatalf("embedded minting ZNN = (%+v, %v)", out, err)
	}

	// 4. Burn: IsBurnable==false -> non-owner denied, owner allowed!
	burnData := abi_common.PackTokenBurn()
	if _, err := burnM.ReceiveBlock(ctx, &nom.AccountBlock{Address: other, TokenStandard: wantZTS, Amount: common.FromUint64(100), Data: burnData}); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("non-owner burning non-burnable = %v, want ErrPermissionDenied", err)
	}
	// Owner burns 100 while IsMintable == true -> TotalSupply 700->600, MaxSupply stays 1000!
	if _, err := burnM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, TokenStandard: wantZTS, Amount: common.FromUint64(100), Data: burnData}); err != nil {
		t.Fatalf("owner burn while mintable: %v", err)
	}
	info, _ := token.GetTokenInfo(ctx, wantZTS)
	if info.TotalSupply != common.FromUint64(600) || info.MaxSupply != common.FromUint64(1000) {
		t.Fatalf("after mintable burn: total=%s max=%s, want (600, 1000)", info.TotalSupply, info.MaxSupply)
	}

	// 5. UpdateToken: flip IsMintable true -> false clamps MaxSupply = TotalSupply (600), sets IsBurnable=true, transfers owner!
	updData, _ := token.ABI().PackMethod("UpdateToken", wantZTS, other, false, true)
	if _, err := updateM.ReceiveBlock(ctx, &nom.AccountBlock{Address: other, Data: updData}); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("non-owner UpdateToken = %v, want ErrPermissionDenied", err)
	}
	if _, err := updateM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, Data: updData}); err != nil {
		t.Fatalf("UpdateToken true->false: %v", err)
	}
	info, _ = token.GetTokenInfo(ctx, wantZTS)
	if info.Owner != other || info.IsMintable || !info.IsBurnable || info.MaxSupply != common.FromUint64(600) {
		t.Fatalf("after UpdateToken: %+v", info)
	}

	// Attempting to flip IsMintable false -> true returns ErrForbiddenParam!
	reEnableData, _ := token.ABI().PackMethod("UpdateToken", wantZTS, other, true, true)
	if _, err := updateM.ReceiveBlock(ctx, &nom.AccountBlock{Address: other, Data: reEnableData}); !errors.Is(err, vmerr.ErrForbiddenParam) {
		t.Fatalf("UpdateToken false->true = %v, want ErrForbiddenParam", err)
	}

	// Mint when !IsMintable -> ErrPermissionDenied.
	mint10, _ := token.ABI().PackMethod("Mint", wantZTS, common.FromUint64(10), other)
	if _, err := mintM.ReceiveBlock(ctx, &nom.AccountBlock{Address: other, Data: mint10}); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("Mint on non-mintable = %v, want ErrPermissionDenied", err)
	}

	// Burn when !IsMintable && IsBurnable -> anyone can burn AND BOTH TotalSupply and MaxSupply decrement (600->550)!
	if _, err := burnM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, TokenStandard: wantZTS, Amount: common.FromUint64(50), Data: burnData}); err != nil {
		t.Fatalf("Burn on non-mintable burnable: %v", err)
	}
	info, _ = token.GetTokenInfo(ctx, wantZTS)
	if info.TotalSupply != common.FromUint64(550) || info.MaxSupply != common.FromUint64(550) {
		t.Fatalf("after non-mintable burn: total=%s max=%s, want (550, 550)", info.TotalSupply, info.MaxSupply)
	}

	// Verify Send validation edge cases: zero Mint/Burn amounts, nonzero UpdateToken amount, dirty padding repack.
	mintZeroAmt, _ := token.ABI().PackMethod("Mint", wantZTS, common.ZeroUint256(), other)
	if err := mintM.ValidateSendBlock(&nom.AccountBlock{Address: owner, Data: mintZeroAmt}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("Mint(0) = %v, want ErrInvalidTokenOrAmount", err)
	}
	if err := mintM.ValidateSendBlock(&nom.AccountBlock{Address: owner, Amount: common.FromUint64(1), Data: mint10}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("Mint with nonzero block.Amount = %v, want ErrInvalidTokenOrAmount", err)
	}
	if err := burnM.ValidateSendBlock(&nom.AccountBlock{Address: owner, Amount: common.ZeroUint256(), Data: burnData}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("Burn with zero amount = %v, want ErrInvalidTokenOrAmount", err)
	}
	if err := updateM.ValidateSendBlock(&nom.AccountBlock{Address: other, Amount: common.FromUint64(1), Data: updData}); !errors.Is(err, vmerr.ErrInvalidTokenOrAmount) {
		t.Fatalf("UpdateToken with nonzero amount = %v, want ErrInvalidTokenOrAmount", err)
	}
	dirtyMint := append([]byte(nil), mint10...)
	dirtyMint[4] = 0xff // dirty high padding byte on tokenStandard word
	blkDirtyMint := &nom.AccountBlock{Address: owner, Data: dirtyMint}
	if err := mintM.ValidateSendBlock(blkDirtyMint); err != nil {
		t.Fatalf("dirty Mint ValidateSendBlock: %v", err)
	}
	if !bytes.Equal(blkDirtyMint.Data, mint10) {
		t.Fatalf("Mint ValidateSendBlock did not canonically repack dirty padding")
	}

	// QSR Mint also requires embedded caller.
	if err := token.SaveTokenInfo(ctx, &token.TokenInfo{
		TokenStandard: types.QsrTokenStandard,
		Owner:         owner,
		TokenName:     "Quasar",
		TokenSymbol:   "QSR",
		TotalSupply:   common.FromUint64(1000),
		MaxSupply:     common.FromUint64(10_000),
		Decimals:      8,
		IsMintable:    true,
		IsBurnable:    true,
		IsUtility:     true,
	}); err != nil {
		t.Fatalf("seed QSR: %v", err)
	}
	mintQsrData, _ := token.ABI().PackMethod("Mint", types.QsrTokenStandard, common.FromUint64(25), other)
	if _, err := mintM.ReceiveBlock(ctx, &nom.AccountBlock{Address: owner, Data: mintQsrData}); !errors.Is(err, vmerr.ErrPermissionDenied) {
		t.Fatalf("user minting QSR = %v, want ErrPermissionDenied", err)
	}
	if out, err := mintM.ReceiveBlock(ctx, &nom.AccountBlock{Address: types.StakeContract, Data: mintQsrData}); err != nil || len(out) != 1 {
		t.Fatalf("embedded minting QSR = (%+v, %v)", out, err)
	}
}

// TestTokenBurnUnderflowRejectedPostSpork pins the post-DynamicPlasmaSpork
// Token.Burn underflow guard (matching ledger Law 17 and go-zenon#359): burning
// more than TotalSupply (or MaxSupply for non-mintable tokens) returns
// ErrTokenInvalidAmount and leaves TotalSupply and MaxSupply unchanged.
func TestTokenBurnUnderflowRejectedPostSpork(t *testing.T) {
	t.Parallel()

	c := token.NewContract(nil)
	burnM, ok := c.GetMethod(token.SelectorBurn)
	if !ok {
		t.Fatalf("missing Token.Burn method")
	}
	burnData := abi_common.PackTokenBurn()
	owner := types.Address{0x00, 0x31}

	for _, mintable := range []bool{true, false} {
		name := "non_mintable"
		if mintable {
			name = "mintable"
		}
		t.Run(name, func(t *testing.T) {
			ctx := newTokenTestCtx(nil)
			ctx.sporks[types.DynamicPlasmaSpork] = true
			zts := types.ZenonTokenStandard{0xaa, 0xbb, byte(map[bool]int{false: 1, true: 2}[mintable])}
			initTotal := common.FromUint64(10)
			initMax := common.FromUint64(10)
			if mintable {
				initMax = common.FromUint64(100)
			}
			if err := token.SaveTokenInfo(ctx, &token.TokenInfo{
				TokenStandard: zts,
				Owner:         owner,
				TokenName:     "GuardTok",
				TokenSymbol:   "GTK",
				TotalSupply:   initTotal,
				MaxSupply:     initMax,
				Decimals:      8,
				IsMintable:    mintable,
				IsBurnable:    true,
			}); err != nil {
				t.Fatalf("SaveTokenInfo: %v", err)
			}
			if err := ctx.AddBalance(zts, common.FromUint64(11)); err != nil {
				t.Fatalf("AddBalance: %v", err)
			}

			_, err := burnM.ReceiveBlock(ctx, &nom.AccountBlock{
				Address:       owner,
				TokenStandard: zts,
				Amount:        common.FromUint64(11),
				Data:          burnData,
			})
			if !errors.Is(err, vmerr.ErrTokenInvalidAmount) {
				t.Fatalf("Burn(11 > total 10, mintable=%v) = %v, want ErrTokenInvalidAmount", mintable, err)
			}
			info, err := token.GetTokenInfo(ctx, zts)
			if err != nil {
				t.Fatalf("GetTokenInfo: %v", err)
			}
			if info.TotalSupply != initTotal || info.MaxSupply != initMax {
				t.Fatalf("underflow mutated token info: got (%s, %s), want (%s, %s)",
					info.TotalSupply, info.MaxSupply, initTotal, initMax)
			}
		})
	}
}
