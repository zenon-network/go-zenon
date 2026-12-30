// Package token implements the TokenContract embedded contract
// (z1qxemdeddedxt0kenxxxxxxxxxxxxxxxxh9amk0) per spec/06 §4.
package token

import (
	"errors"
	"fmt"
	"regexp"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// TokenContract storage key prefix inside [0x04] (spec/06 §4).
const (
	PrefixTokenInfo byte = 0x01 // [0x01] || zts[10] (11B)
)

// Canonical 4-byte FIPS-202 SHA3-256 method selectors for TokenContract (spec/06 §4).
var (
	SelectorIssueToken  = [4]byte{0xbc, 0x41, 0x0b, 0x91} // IssueToken(string,string,string,uint256,uint256,uint8,bool,bool,bool)
	SelectorMint        = abi_common.SelectorTokenMint    // Mint(tokenStandard,uint256,address) = 0xcd70f9bc
	SelectorBurn        = abi_common.SelectorTokenBurn    // Burn() = 0x3395ab94
	SelectorUpdateToken = [4]byte{0x2a, 0x3c, 0xf3, 0x2c} // UpdateToken(tokenStandard,address,bool,bool)
)

// maxSigned255 is 2^255 - 1, the maximum legal token MaxSupply (spec/06 §4 step 9).
var maxSigned255 = common.Uint256{
	0xffffffffffffffff,
	0xffffffffffffffff,
	0xffffffffffffffff,
	0x7fffffffffffffff,
}

// Exact token validation regexes from spec/06 §4.
var (
	tokenNameRegex   = regexp.MustCompile(`^([a-zA-Z0-9]+[-._]?)*[a-zA-Z0-9]$`)
	tokenSymbolRegex = regexp.MustCompile(`^[A-Z0-9]+$`)
	tokenDomainRegex = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9-]{0,61}[A-Za-z0-9]\.)+[A-Za-z]{2,}$`)
)

const tokenABISchemaJSON = `[
	{"type":"function","name":"IssueToken","inputs":[
		{"name":"tokenName","type":"string"},
		{"name":"tokenSymbol","type":"string"},
		{"name":"tokenDomain","type":"string"},
		{"name":"totalSupply","type":"uint256"},
		{"name":"maxSupply","type":"uint256"},
		{"name":"decimals","type":"uint8"},
		{"name":"isMintable","type":"bool"},
		{"name":"isBurnable","type":"bool"},
		{"name":"isUtility","type":"bool"}
	]},
	{"type":"function","name":"Mint","inputs":[
		{"name":"tokenStandard","type":"tokenStandard"},
		{"name":"amount","type":"uint256"},
		{"name":"receiveAddress","type":"address"}
	]},
	{"type":"function","name":"Burn","inputs":[]},
	{"type":"function","name":"UpdateToken","inputs":[
		{"name":"tokenStandard","type":"tokenStandard"},
		{"name":"owner","type":"address"},
		{"name":"isMintable","type":"bool"},
		{"name":"isBurnable","type":"bool"}
	]},
	{"type":"variable","name":"tokenInfo","inputs":[
		{"name":"owner","type":"address"},
		{"name":"tokenName","type":"string"},
		{"name":"tokenSymbol","type":"string"},
		{"name":"tokenDomain","type":"string"},
		{"name":"totalSupply","type":"uint256"},
		{"name":"maxSupply","type":"uint256"},
		{"name":"decimals","type":"uint8"},
		{"name":"isMintable","type":"bool"},
		{"name":"isBurnable","type":"bool"},
		{"name":"isUtility","type":"bool"}
	]}
]`

var tokenABIOnce = sync.OnceValue(func() abi.ABI {
	parsed, err := abi.ParseJSON([]byte(tokenABISchemaJSON))
	if err != nil {
		panic(fmt.Sprintf("token: invalid static ABI schema: %v", err))
	}
	return parsed
})

// ABI returns the immutable parsed ABI for TokenContract.
func ABI() abi.ABI {
	return tokenABIOnce()
}

// -----------------------------------------------------------------------------
// Storage Key Builders & CRUD Helpers (spec/06 §4)
// -----------------------------------------------------------------------------

// TokenInfoKey builds [0x01] || zts[10] (11 bytes).
func TokenInfoKey(zts types.ZenonTokenStandard) [1 + types.ZTSSize]byte {
	var k [1 + types.ZTSSize]byte
	k[0] = PrefixTokenInfo
	copy(k[1:], zts[:])
	return k
}

// TokenInfo represents [0x01] || zts ->
// tokenInfo(address owner, string tokenName, string tokenSymbol, string tokenDomain,
// uint256 totalSupply, uint256 maxSupply, uint8 decimals, bool isMintable, bool isBurnable, bool isUtility).
type TokenInfo struct {
	TokenStandard types.ZenonTokenStandard
	Owner         types.Address
	TokenName     string
	TokenSymbol   string
	TokenDomain   string
	TotalSupply   common.Uint256
	MaxSupply     common.Uint256
	Decimals      uint8
	IsMintable    bool
	IsBurnable    bool
	IsUtility     bool
}

func getRaw(ctx abi_common.VmContext, key []byte) ([]byte, bool, error) {
	raw, err := ctx.GetStorage(key)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if len(raw) == 0 {
		return nil, false, nil
	}
	return raw, true, nil
}

// GetTokenInfo loads [0x01] || zts, returning vmerr.ErrDataNonExistent when absent.
func GetTokenInfo(ctx abi_common.VmContext, zts types.ZenonTokenStandard) (*TokenInfo, error) {
	k := TokenInfoKey(zts)
	raw, ok, err := getRaw(ctx, k[:])
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, vmerr.ErrDataNonExistent
	}
	info := &TokenInfo{TokenStandard: zts}
	if err := ABI().UnpackVariable(info, "tokenInfo", raw); err != nil {
		return nil, err
	}
	return info, nil
}

// SaveTokenInfo encodes and writes [0x01] || info.TokenStandard.
func SaveTokenInfo(ctx abi_common.VmContext, info *TokenInfo) error {
	packed, err := ABI().PackVariable(
		"tokenInfo",
		info.Owner,
		info.TokenName,
		info.TokenSymbol,
		info.TokenDomain,
		info.TotalSupply,
		info.MaxSupply,
		info.Decimals,
		info.IsMintable,
		info.IsBurnable,
		info.IsUtility,
	)
	if err != nil {
		return err
	}
	k := TokenInfoKey(info.TokenStandard)
	return ctx.SetStorage(k[:], packed)
}

// -----------------------------------------------------------------------------
// Parameter Structs & Ordered 11-Step checkToken (spec/06 §4)
// -----------------------------------------------------------------------------

// IssueTokenParam holds the decoded arguments of Token.IssueToken.
type IssueTokenParam struct {
	TokenName   string
	TokenSymbol string
	TokenDomain string
	TotalSupply common.Uint256
	MaxSupply   common.Uint256
	Decimals    uint8
	IsMintable  bool
	IsBurnable  bool
	IsUtility   bool
}

// MintParam holds the decoded arguments of Token.Mint.
type MintParam struct {
	TokenStandard  types.ZenonTokenStandard
	Amount         common.Uint256
	ReceiveAddress types.Address
}

// UpdateTokenParam holds the decoded arguments of Token.UpdateToken.
type UpdateTokenParam struct {
	TokenStandard types.ZenonTokenStandard
	Owner         types.Address
	IsMintable    bool
	IsBurnable    bool
}

// CheckToken executes the exact ordered 11-step token parameter validation from spec/06 §4.
func CheckToken(p *IssueTokenParam, params *common.ProtocolParams) error {
	cfg := abi_common.ResolveParams(params).Config()
	// 1. TokenName length
	if len(p.TokenName) == 0 || len(p.TokenName) > cfg.TokenNameMaxLength {
		return vmerr.ErrTokenInvalidText
	}
	// 2. TokenSymbol length
	if len(p.TokenSymbol) == 0 || len(p.TokenSymbol) > cfg.TokenSymbolMaxLength {
		return vmerr.ErrTokenInvalidText
	}
	// 3. TokenDomain length
	if len(p.TokenDomain) > cfg.TokenDomainMaxLength {
		return vmerr.ErrTokenInvalidText
	}
	// 4. TokenName regex
	if !tokenNameRegex.MatchString(p.TokenName) {
		return vmerr.ErrTokenInvalidText
	}
	// 5. TokenSymbol regex
	if !tokenSymbolRegex.MatchString(p.TokenSymbol) {
		return vmerr.ErrTokenInvalidText
	}
	// 6. TokenDomain regex (when non-empty)
	if len(p.TokenDomain) != 0 && !tokenDomainRegex.MatchString(p.TokenDomain) {
		return vmerr.ErrTokenInvalidText
	}
	// 7. Reserved native symbols
	if p.TokenSymbol == "ZNN" || p.TokenSymbol == "QSR" {
		return vmerr.ErrTokenInvalidText
	}
	// 8. Decimals <= 18
	if p.Decimals > cfg.TokenMaxDecimals {
		return vmerr.ErrTokenInvalidText
	}
	// 9. MaxSupply in [1, 2^255 - 1]
	if p.MaxSupply.IsZero() || p.MaxSupply.Cmp(maxSigned255) > 0 {
		return vmerr.ErrTokenInvalidAmount
	}
	// 10. MaxSupply >= TotalSupply
	if p.MaxSupply.Cmp(p.TotalSupply) < 0 {
		return vmerr.ErrTokenInvalidAmount
	}
	// 11. !IsMintable => MaxSupply == TotalSupply
	if !p.IsMintable && p.MaxSupply != p.TotalSupply {
		return vmerr.ErrTokenInvalidAmount
	}
	return nil
}
