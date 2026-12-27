package rpc

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/codec/jsonx"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// Zenon JSON-RPC 2.0 Value Encoders (spec/08 §3.1)
//   - Every Uint256 -> base-10 decimal JSON string (unmarshal rejects >77 digits)
//   - Every int*/uint* -> JSON number
//   - nonce -> 16-hex lowercase string
//   - data/publicKey/signature/hashLock/pointLock -> Base64
//   - publicKey/signature -> JSON null when empty on blocks/momentums
// -----------------------------------------------------------------------------

// AmountJSON encodes common.Uint256 as a base-10 JSON string and unmarshals
// with pre-parse jsonx.CheckAmountDigits (<= 77 digits).
type AmountJSON common.Uint256

func (a AmountJSON) MarshalJSON() ([]byte, error) {
	u := common.Uint256(a)
	return json.Marshal(u.String())
}

func (a *AmountJSON) UnmarshalJSON(data []byte) error {
	if isJSONNull(data) {
		*a = AmountJSON(common.ZeroUint256())
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("amount must be a base-10 string: %s", sanitizeJSONErr(err))
	}
	if err := jsonx.CheckAmountDigits(s); err != nil {
		return err
	}
	u, err := jsonx.ParseAmountUint256(s)
	if err != nil {
		return err
	}
	*a = AmountJSON(u)
	return nil
}

// NullableB64Bytes marshals empty/nil byte slices as JSON null and non-empty
// byte slices as standard Base64 (used for publicKey & signature on blocks).
type NullableB64Bytes []byte

func (b NullableB64Bytes) MarshalJSON() ([]byte, error) {
	if len(b) == 0 {
		return []byte("null"), nil
	}
	return json.Marshal(base64.StdEncoding.EncodeToString(b))
}

func (b *NullableB64Bytes) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || string(trimmed) == "null" || string(trimmed) == `""` {
		*b = nil
		return nil
	}
	if trimmed[0] == '[' {
		var raw []byte
		if err := json.Unmarshal(trimmed, &raw); err != nil {
			return fmt.Errorf("invalid base64 value: %s", sanitizeJSONErr(err))
		}
		*b = raw
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return fmt.Errorf("invalid base64 value: %s", sanitizeJSONErr(err))
	}
	dec, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return err
	}
	*b = dec
	return nil
}

// B64Bytes marshals byte slices as standard Base64 string ("" when empty,
// matching data / hashLock / pointLock on Zenon RPC responses).
type B64Bytes []byte

func (b B64Bytes) MarshalJSON() ([]byte, error) {
	return json.Marshal(base64.StdEncoding.EncodeToString(b))
}

func (b *B64Bytes) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || string(trimmed) == "null" || string(trimmed) == `""` {
		*b = nil
		return nil
	}
	if trimmed[0] == '[' {
		var raw []byte
		if err := json.Unmarshal(trimmed, &raw); err != nil {
			return fmt.Errorf("invalid base64 value: %s", sanitizeJSONErr(err))
		}
		*b = raw
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return fmt.Errorf("invalid base64 value: %s", sanitizeJSONErr(err))
	}
	dec, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return err
	}
	*b = dec
	return nil
}

// OptionalB64Bytes marshals a nil slice as JSON null and any non-nil slice
// (including empty []byte{}) as a standard Base64 string ("" when empty).
// Used for RPCAccountBlock.Data so normal blocks emit "" while genesis-receive
// placeholder pairedAccountBlocks emit null (P7-31).
type OptionalB64Bytes []byte

func (b OptionalB64Bytes) MarshalJSON() ([]byte, error) {
	if b == nil {
		return []byte("null"), nil
	}
	return json.Marshal(base64.StdEncoding.EncodeToString(b))
}

func (b *OptionalB64Bytes) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		*b = nil
		return nil
	}
	if string(trimmed) == `""` {
		*b = []byte{}
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return fmt.Errorf("invalid base64 value: %s", sanitizeJSONErr(err))
	}
	dec, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return err
	}
	*b = dec
	return nil
}

// -----------------------------------------------------------------------------
// Ledger JSON Schemas (spec/08 §3.1–§3.2)
// -----------------------------------------------------------------------------

// RPCHashHeight is the JSON wire representation of types.HashHeight.
type RPCHashHeight struct {
	Hash   string `json:"hash"`
	Height uint64 `json:"height"`
}

func toRPCHashHeight(hh types.HashHeight) RPCHashHeight {
	return RPCHashHeight{
		Hash:   hh.Hash.String(),
		Height: hh.Height,
	}
}

// RPCAccountHeader is the JSON wire representation of types.AccountHeader.
type RPCAccountHeader struct {
	Address string `json:"address"`
	Hash    string `json:"hash"`
	Height  uint64 `json:"height"`
}

// RPCMomentum is the JSON wire representation of nom.Momentum with exact
// spec/08 §3.1 casing overrides ("timestamp" from TimestampUnix, null empty
// publicKey/signature).
type RPCMomentum struct {
	Version         uint64             `json:"version"`
	ChainIdentifier uint64             `json:"chainIdentifier"`
	Hash            string             `json:"hash"`
	PreviousHash    string             `json:"previousHash"`
	Height          uint64             `json:"height"`
	Timestamp       int64              `json:"timestamp"`
	Data            B64Bytes           `json:"data"`
	Content         []RPCAccountHeader `json:"content"`
	ChangesHash     string             `json:"changesHash"`
	PublicKey       NullableB64Bytes   `json:"publicKey"`
	Signature       NullableB64Bytes   `json:"signature"`
	NextFusionPrice uint64             `json:"nextFusionPrice"`
	NextWorkPrice   uint64             `json:"nextWorkPrice"`
	Producer        string             `json:"producer"`
}

// ToRPCMomentum converts a domain *nom.Momentum into its exact JSON-RPC schema.
func ToRPCMomentum(m *nom.Momentum) *RPCMomentum {
	if m == nil {
		return nil
	}
	content := make([]RPCAccountHeader, len(m.Content))
	for i, hdr := range m.Content {
		content[i] = RPCAccountHeader{
			Address: hdr.Address.String(),
			Hash:    hdr.Hash.String(),
			Height:  hdr.Height,
		}
	}
	return &RPCMomentum{
		Version:         m.Version,
		ChainIdentifier: m.ChainIdentifier,
		Hash:            m.Hash.String(),
		PreviousHash:    m.PreviousHash.String(),
		Height:          m.Height,
		Timestamp:       int64(m.TimestampUnix),
		Data:            B64Bytes(m.Data),
		Content:         content,
		ChangesHash:     m.ChangesHash.String(),
		PublicKey:       NullableB64Bytes(m.PublicKey),
		Signature:       NullableB64Bytes(m.Signature),
		NextFusionPrice: m.NextFusionPrice,
		NextWorkPrice:   m.NextWorkPrice,
		Producer:        types.PubKeyToAddress(m.PublicKey).String(),
	}
}

// RPCToken is the JSON wire representation of TokenContract TokenInfo.
type RPCToken struct {
	Name          string     `json:"name"`
	Symbol        string     `json:"symbol"`
	Domain        string     `json:"domain"`
	TotalSupply   AmountJSON `json:"totalSupply"`
	Decimals      uint8      `json:"decimals"`
	Owner         string     `json:"owner"`
	TokenStandard string     `json:"tokenStandard"`
	MaxSupply     AmountJSON `json:"maxSupply"`
	IsBurnable    bool       `json:"isBurnable"`
	IsMintable    bool       `json:"isMintable"`
	IsUtility     bool       `json:"isUtility"`
}

func toRPCToken(ti *token.TokenInfo) *RPCToken {
	if ti == nil {
		return nil
	}
	return &RPCToken{
		Name:          ti.TokenName,
		Symbol:        ti.TokenSymbol,
		Domain:        ti.TokenDomain,
		TotalSupply:   AmountJSON(ti.TotalSupply),
		Decimals:      ti.Decimals,
		Owner:         ti.Owner.String(),
		TokenStandard: ti.TokenStandard.String(),
		MaxSupply:     AmountJSON(ti.MaxSupply),
		IsBurnable:    ti.IsBurnable,
		IsMintable:    ti.IsMintable,
		IsUtility:     ti.IsUtility,
	}
}

// RPCConfirmationDetail attaches confirmation height/hash/timestamp to a committed AccountBlock.
type RPCConfirmationDetail struct {
	NumConfirmations  uint64 `json:"numConfirmations"`
	MomentumHeight    uint64 `json:"momentumHeight"`
	MomentumHash      string `json:"momentumHash"`
	MomentumTimestamp int64  `json:"momentumTimestamp"`
}

// RPCDescendantBlock is the JSON wire representation of a nested descendant
// AccountBlock inside RPCAccountBlock.DescendantBlocks. Per canonical Zenon
// schema (P7-19), descendants omit top-level RPC wrapper fields (token,
// confirmationDetail, pairedAccountBlock).
type RPCDescendantBlock struct {
	Version              uint64                `json:"version"`
	ChainIdentifier      uint64                `json:"chainIdentifier"`
	BlockType            uint64                `json:"blockType"`
	Hash                 string                `json:"hash"`
	PreviousHash         string                `json:"previousHash"`
	Height               uint64                `json:"height"`
	MomentumAcknowledged RPCHashHeight         `json:"momentumAcknowledged"`
	Address              string                `json:"address"`
	ToAddress            string                `json:"toAddress"`
	Amount               AmountJSON            `json:"amount"`
	TokenStandard        string                `json:"tokenStandard"`
	FromBlockHash        string                `json:"fromBlockHash"`
	DescendantBlocks     []*RPCDescendantBlock `json:"descendantBlocks"`
	Data                 B64Bytes              `json:"data"`
	FusedPlasma          uint64                `json:"fusedPlasma"`
	Difficulty           uint64                `json:"difficulty"`
	Nonce                string                `json:"nonce"`
	BasePlasma           uint64                `json:"basePlasma"`
	UsedPlasma           uint64                `json:"usedPlasma"`
	ChangesHash          string                `json:"changesHash"`
	PublicKey            NullableB64Bytes      `json:"publicKey"`
	Signature            NullableB64Bytes      `json:"signature"`
}

// RPCAccountBlock is the JSON wire representation of nom.AccountBlock with
// exact spec/08 §3.1 overrides ("usedPlasma" from TotalPlasma, 16-hex nonce,
// null empty publicKey/signature, and wrapper fields token, confirmationDetail,
// pairedAccountBlock).
type RPCAccountBlock struct {
	Version              uint64                 `json:"version"`
	ChainIdentifier      uint64                 `json:"chainIdentifier"`
	BlockType            uint64                 `json:"blockType"`
	Hash                 string                 `json:"hash"`
	PreviousHash         string                 `json:"previousHash"`
	Height               uint64                 `json:"height"`
	MomentumAcknowledged RPCHashHeight          `json:"momentumAcknowledged"`
	Address              string                 `json:"address"`
	ToAddress            string                 `json:"toAddress"`
	Amount               AmountJSON             `json:"amount"`
	TokenStandard        string                 `json:"tokenStandard"`
	FromBlockHash        string                 `json:"fromBlockHash"`
	DescendantBlocks     []*RPCDescendantBlock  `json:"descendantBlocks"`
	Data                 OptionalB64Bytes       `json:"data"`
	FusedPlasma          uint64                 `json:"fusedPlasma"`
	Difficulty           uint64                 `json:"difficulty"`
	Nonce                string                 `json:"nonce"`
	BasePlasma           uint64                 `json:"basePlasma"`
	UsedPlasma           uint64                 `json:"usedPlasma"`
	ChangesHash          string                 `json:"changesHash"`
	PublicKey            NullableB64Bytes       `json:"publicKey"`
	Signature            NullableB64Bytes       `json:"signature"`
	Token                *RPCToken              `json:"token"`
	ConfirmationDetail   *RPCConfirmationDetail `json:"confirmationDetail"`
	PairedAccountBlock   *RPCAccountBlock       `json:"pairedAccountBlock"`
}

func buildRPCDescendantBlock(src *nom.AccountBlock) *RPCDescendantBlock {
	return &RPCDescendantBlock{
		Version:              src.Version,
		ChainIdentifier:      src.ChainIdentifier,
		BlockType:            src.BlockType,
		Hash:                 src.Hash.String(),
		PreviousHash:         src.PreviousHash.String(),
		Height:               src.Height,
		MomentumAcknowledged: toRPCHashHeight(src.MomentumAcknowledged),
		Address:              src.Address.String(),
		ToAddress:            src.ToAddress.String(),
		Amount:               AmountJSON(src.Amount),
		TokenStandard:        src.TokenStandard.String(),
		FromBlockHash:        src.FromBlockHash.String(),
		DescendantBlocks:     []*RPCDescendantBlock{},
		Data:                 B64Bytes(src.Data),
		FusedPlasma:          src.FusedPlasma,
		Difficulty:           src.Difficulty,
		Nonce:                src.Nonce.String(),
		BasePlasma:           src.BasePlasma,
		UsedPlasma:           src.TotalPlasma,
		ChangesHash:          src.ChangesHash.String(),
		PublicKey:            NullableB64Bytes(src.PublicKey),
		Signature:            NullableB64Bytes(src.Signature),
	}
}

func populateRPCDescendants(srcRoot *nom.AccountBlock) []*RPCDescendantBlock {
	if len(srcRoot.DescendantBlocks) == 0 {
		return []*RPCDescendantBlock{}
	}
	type workItem struct {
		src *nom.AccountBlock
		dst *RPCDescendantBlock
	}
	topList := make([]*RPCDescendantBlock, len(srcRoot.DescendantBlocks))
	var stack []workItem
	for i, d := range srcRoot.DescendantBlocks {
		if d == nil {
			continue
		}
		child := buildRPCDescendantBlock(d)
		topList[i] = child
		if len(d.DescendantBlocks) > 0 {
			stack = append(stack, workItem{src: d, dst: child})
		}
	}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		cur.dst.DescendantBlocks = make([]*RPCDescendantBlock, len(cur.src.DescendantBlocks))
		for i, d := range cur.src.DescendantBlocks {
			if d == nil {
				continue
			}
			child := buildRPCDescendantBlock(d)
			cur.dst.DescendantBlocks[i] = child
			if len(d.DescendantBlocks) > 0 {
				stack = append(stack, workItem{src: d, dst: child})
			}
		}
	}
	return topList
}

// accountBlockFormatCache memoizes per-call frontier height, token metadata,
// and momentum confirmation details across multi-block RPC formatting calls
// (e.g. getDetailedMomentumsByHeight, getAccountBlocksByHeight/Page) to avoid
// redundant Pebble reads (P7-25).
type accountBlockFormatCache struct {
	ms          *chain.MomentumStore
	params      *common.ProtocolParams
	frontierH   uint64
	tokCtx      *rpcVmContext
	tokens      map[types.ZenonTokenStandard]*RPCToken
	momConfs    map[uint64]*RPCConfirmationDetail
	genesisConf *RPCConfirmationDetail
	genesisDone bool
}

func newAccountBlockFormatCache(ms *chain.MomentumStore, params *common.ProtocolParams) *accountBlockFormatCache {
	c := &accountBlockFormatCache{
		ms:       ms,
		params:   params,
		tokens:   make(map[types.ZenonTokenStandard]*RPCToken, 4),
		momConfs: make(map[uint64]*RPCConfirmationDetail, 8),
	}
	if ms != nil {
		if hh, err := ms.Identifier(); err == nil {
			c.frontierH = hh.Height
		}
		if vctx, err := newRPCVmContext(ms, types.TokenContract, params, nil); err == nil {
			c.tokCtx = vctx
		}
	}
	return c
}

func (c *accountBlockFormatCache) tokenFor(zts types.ZenonTokenStandard) *RPCToken {
	if c == nil || c.tokCtx == nil || zts == types.ZeroTokenStandard {
		return nil
	}
	if tok, ok := c.tokens[zts]; ok {
		return tok
	}
	var rpcTok *RPCToken
	if ti, tErr := token.GetTokenInfo(c.tokCtx, zts); tErr == nil && ti != nil {
		rpcTok = toRPCToken(ti)
	}
	c.tokens[zts] = rpcTok
	return rpcTok
}

func (c *accountBlockFormatCache) confirmationForMomentum(m *nom.Momentum) *RPCConfirmationDetail {
	if c == nil || m == nil || m.Height == 0 {
		return nil
	}
	if cd, ok := c.momConfs[m.Height]; ok {
		return cd
	}
	numConf := uint64(1)
	if c.frontierH >= m.Height {
		numConf = c.frontierH - m.Height + 1
	}
	cd := &RPCConfirmationDetail{
		NumConfirmations:  numConf,
		MomentumHeight:    m.Height,
		MomentumHash:      m.Hash.String(),
		MomentumTimestamp: int64(m.TimestampUnix),
	}
	c.momConfs[m.Height] = cd
	if m.Height == 1 {
		c.genesisConf = cd
		c.genesisDone = true
	}
	return cd
}

func (c *accountBlockFormatCache) confirmationForHeight(confH uint64) *RPCConfirmationDetail {
	if c == nil || c.ms == nil || confH == 0 {
		return nil
	}
	if cd, ok := c.momConfs[confH]; ok {
		return cd
	}
	m, err := c.ms.HeaderByHeight(confH)
	if err != nil || m == nil {
		c.momConfs[confH] = nil
		return nil
	}
	return c.confirmationForMomentum(m)
}

func (c *accountBlockFormatCache) genesisConfirmationDetail() *RPCConfirmationDetail {
	if c == nil || c.ms == nil {
		return nil
	}
	if !c.genesisDone {
		c.genesisConf = c.confirmationForHeight(1)
		c.genesisDone = true
	}
	return c.genesisConf
}

func buildBaseRPCAccountBlock(blk *nom.AccountBlock) *RPCAccountBlock {
	data := blk.Data
	if data == nil {
		data = []byte{}
	}
	return &RPCAccountBlock{
		Version:              blk.Version,
		ChainIdentifier:      blk.ChainIdentifier,
		BlockType:            blk.BlockType,
		Hash:                 blk.Hash.String(),
		PreviousHash:         blk.PreviousHash.String(),
		Height:               blk.Height,
		MomentumAcknowledged: toRPCHashHeight(blk.MomentumAcknowledged),
		Address:              blk.Address.String(),
		ToAddress:            blk.ToAddress.String(),
		Amount:               AmountJSON(blk.Amount),
		TokenStandard:        blk.TokenStandard.String(),
		FromBlockHash:        blk.FromBlockHash.String(),
		DescendantBlocks:     populateRPCDescendants(blk),
		Data:                 OptionalB64Bytes(data),
		FusedPlasma:          blk.FusedPlasma,
		Difficulty:           blk.Difficulty,
		Nonce:                blk.Nonce.String(),
		BasePlasma:           blk.BasePlasma,
		UsedPlasma:           blk.TotalPlasma,
		ChangesHash:          blk.ChangesHash.String(),
		PublicKey:            NullableB64Bytes(blk.PublicKey),
		Signature:            NullableB64Bytes(blk.Signature),
	}
}

func (c *accountBlockFormatCache) genesisPairedPlaceholder() *RPCAccountBlock {
	// P7-31: canonical genesis-receive placeholder pairedAccountBlock carries
	// blockType: 4 (BlockTypeContractSend), data: null, and momentum-1 confirmationDetail.
	placeholder := buildBaseRPCAccountBlock(&nom.AccountBlock{
		BlockType: nom.BlockTypeContractSend,
	})
	placeholder.Data = nil
	if cd := c.genesisConfirmationDetail(); cd != nil {
		cp := *cd
		placeholder.ConfirmationDetail = &cp
	}
	return placeholder
}

func (c *accountBlockFormatCache) formatBlock(blk *nom.AccountBlock, precomputedConf *RPCConfirmationDetail, includePaired bool) *RPCAccountBlock {
	if blk == nil {
		return nil
	}
	out := buildBaseRPCAccountBlock(blk)
	if c == nil || c.ms == nil {
		return out
	}
	if blk.TokenStandard != types.ZeroTokenStandard {
		out.Token = c.tokenFor(blk.TokenStandard)
	}
	if precomputedConf != nil {
		cp := *precomputedConf
		out.ConfirmationDetail = &cp
	} else if confH, ok, err := c.ms.GetBlockConfirmationHeight(blk.Hash); err == nil && ok && confH > 0 {
		if cd := c.confirmationForHeight(confH); cd != nil {
			cp := *cd
			out.ConfirmationDetail = &cp
		}
	}
	if includePaired {
		if blk.BlockType == nom.BlockTypeGenesisReceive {
			out.PairedAccountBlock = c.genesisPairedPlaceholder()
		} else {
			var paired *nom.AccountBlock
			if blk.FromBlockHash != types.ZeroHash {
				if pb, err := c.ms.GetAccountBlockByHash(blk.FromBlockHash); err == nil && pb != nil {
					paired = pb
				}
			} else if blk.BlockType == nom.BlockTypeUserSend || blk.BlockType == nom.BlockTypeContractSend {
				if recvHdr, err := c.ms.GetAccountMailbox(blk.Address).GetReceivingBlock(blk.Hash); err == nil && recvHdr != nil {
					if pb, err := c.ms.GetAccountStore(recvHdr.Address).ByHeight(recvHdr.Height); err == nil && pb != nil {
						paired = pb
					}
				}
			}
			if paired != nil {
				out.PairedAccountBlock = c.formatBlock(paired, nil, false)
			}
		}
	}
	return out
}

// ToRPCAccountBlock converts a domain *nom.AccountBlock into its enriched RPC
// wrapper using an optional read-only MomentumStore (for token metadata,
// confirmationDetail, and pairedAccountBlock). Iterative over descendants!
func ToRPCAccountBlock(blk *nom.AccountBlock, ms *chain.MomentumStore, params *common.ProtocolParams, includePaired bool) *RPCAccountBlock {
	if blk == nil {
		return nil
	}
	if ms == nil {
		return buildBaseRPCAccountBlock(blk)
	}
	cache := newAccountBlockFormatCache(ms, params)
	return cache.formatBlock(blk, nil, includePaired)
}

// incomingAmount decodes an incoming AccountBlock amount field with strict
// per-occurrence JSON validation (P7-36, P7-46):
//   - Bare JSON numbers (including earlier duplicate "amount" keys like
//     {"amount": 5, "amount": "1"}) fail immediately with -32602.
//   - >77-digit decimal strings fail with -32602.
//   - Non-decimal strings ("", "abc", "1.5", "1e3", " 5", "0x5") parse as 0
//     and continue to the verifier.
//   - Negative decimal strings (e.g. "-1") set negative=true for canonical
//     verifier precedence.
type incomingAmount struct {
	val      common.Uint256
	negative bool
}

func (a *incomingAmount) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		a.val = common.ZeroUint256()
		a.negative = false
		return nil
	}
	if trimmed[0] != '"' {
		return &RPCError{Code: ErrCodeInvalidParams, Message: "invalid argument 0: invalid amount: amount must be a base-10 string"}
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("invalid argument 0: invalid amount: %s", sanitizeJSONErr(err))}
	}
	if err := jsonx.CheckAmountDigits(s); err != nil {
		if errors.Is(err, jsonx.ErrAmountTooManyDigits) {
			return &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("invalid argument 0: invalid amount: %v", err)}
		}
		// Non-decimal strings ("", "abc", "1.5", "1e3", " 5", "0x5") -> zero (0).
		a.val = common.ZeroUint256()
		a.negative = false
		return nil
	}
	if len(s) > 0 && s[0] == '-' {
		for i := 1; i < len(s); i++ {
			if s[i] != '0' {
				a.val = common.ZeroUint256()
				a.negative = true
				return nil
			}
		}
		a.val = common.ZeroUint256()
		a.negative = false
		return nil
	}
	u, err := jsonx.ParseAmountUint256(s)
	if err != nil {
		return &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("invalid argument 0: invalid amount: %v", err)}
	}
	a.val = u
	a.negative = false
	return nil
}

// ParseIncomingAccountBlockJSON parses an incoming AccountBlock JSON parameter
// (e.g. ledger.publishRawTransaction), enforcing MaxDescendantDepth (10,000),
// at most maxIncomingAccountBlocks (10,000) blocks in the whole descendant
// tree, and MaxAmountDigits (77) (spec/08 §3.2, spec/02 §7).
//
// Descendant blocks are traversed iteratively with an explicit heap stack, so
// the Go stack does not grow with descendant nesting. Other nested values, such
// as containers under unknown fields, are still decoded recursively by
// encoding/json; their nesting is bounded by the jsonx.CheckDepth limit of
// 10,000 applied to the whole input first.
func ParseIncomingAccountBlockJSON(raw json.RawMessage) (*nom.AccountBlock, error) {
	blk, negAmt, err := parseIncomingAccountBlockJSON(raw)
	if err != nil {
		return nil, err
	}
	if negAmt {
		return nil, &RPCError{Code: ErrCodeDefault, Message: vmerr.ErrABAmountNegative.Error()}
	}
	return blk, nil
}

// parseIncomingAccountBlockJSON parses an incoming AccountBlock JSON payload
// while deferring non-zero negative amount strings via negativeAmount so
// publishRawTransaction can apply canonical pre-verifier and verifier refusal
// precedence before reporting ErrABAmountNegative (P7-36, P7-46).
func parseIncomingAccountBlockJSON(raw json.RawMessage) (*nom.AccountBlock, bool, error) {
	if isJSONNull(raw) {
		// P7-13: publishRawTransaction([null]) decodes nil *AccountBlock and
		// returns -32000 from the handler rather than -32602.
		return nil, false, &RPCError{Code: ErrCodeDefault, Message: "account block must not be null"}
	}
	if err := jsonx.CheckDepth(raw, jsonx.MaxDescendantDepth); err != nil {
		return nil, false, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("invalid argument 0: account block JSON invalid or exceeds max depth: %v", err)}
	}
	return parseAccountBlockTree(newDescendantSource(raw))
}

// maxIncomingAccountBlocks caps the blocks, the root included, that one
// incoming account block JSON value may carry in its descendant tree. The
// depth check bounds nesting but not width: without this cap a request of a
// few MiB could list hundreds of thousands of descendants, each costing a
// decode and a *nom.AccountBlock. Each frame's element count is charged
// against the cap before its child slice is allocated.
//
// No acceptable request comes near it. ledger.publishRawTransaction, the only
// caller, takes user blocks, and the verifier refuses any user block that has
// descendants (ErrABDescendantMustBeZero). Descendants are produced by the VM
// for contract receives (at most MaxDescendantDepth of them, with no
// grandchildren) and never arrive through this parser. Upstream go-zenon has no
// count limit; 10,000 matches jsonx.MaxDescendantDepth.
const maxIncomingAccountBlocks = 10_000

// parseAccountBlockTree decodes the account block in src.buf, which must
// already have passed jsonx.CheckDepth, together with its descendant tree.
func parseAccountBlockTree(src *descendantSource) (*nom.AccountBlock, bool, error) {
	type wireHashHeight struct {
		Hash   types.Hash `json:"hash"`
		Height uint64     `json:"height"`
	}

	type wireBlock struct {
		Version              uint64                   `json:"version"`
		ChainIdentifier      uint64                   `json:"chainIdentifier"`
		BlockType            uint64                   `json:"blockType"`
		Hash                 types.Hash               `json:"hash"`
		PreviousHash         types.Hash               `json:"previousHash"`
		Height               uint64                   `json:"height"`
		MomentumAcknowledged *wireHashHeight          `json:"momentumAcknowledged"`
		Address              types.Address            `json:"address"`
		ToAddress            types.Address            `json:"toAddress"`
		Amount               incomingAmount           `json:"amount"`
		TokenStandard        types.ZenonTokenStandard `json:"tokenStandard"`
		FromBlockHash        types.Hash               `json:"fromBlockHash"`
		DescendantBlocks     []json.RawMessage        `json:"descendantBlocks"`
		Data                 B64Bytes                 `json:"data"`
		FusedPlasma          uint64                   `json:"fusedPlasma"`
		Difficulty           uint64                   `json:"difficulty"`
		Nonce                string                   `json:"nonce"`
		BasePlasma           uint64                   `json:"basePlasma"`
		UsedPlasma           uint64                   `json:"usedPlasma"`
		TotalPlasma          uint64                   `json:"totalPlasma"`
		ChangesHash          types.Hash               `json:"changesHash"`
		PublicKey            NullableB64Bytes         `json:"publicKey"`
		Signature            NullableB64Bytes         `json:"signature"`
	}

	// parseOne decodes the block at src.buf[start:end] with the same
	// json.Unmarshal(…, &wireBlock) call as always, but on a shell in which
	// every array-valued descendantBlocks member is replaced by a short
	// marker, so the block's own bytes are scanned once rather than once per
	// ancestor (LUP-198). The returned list points at the descendant array
	// that encoding/json selected, as a span of src.buf (no copy).
	//
	// cuts and shell are scratch reused across blocks: the json.Unmarshaler
	// contract requires decoders to copy what they keep, and the returned
	// list holds offsets only.
	var (
		cuts  []descendantCut
		shell []byte
	)
	parseOne := func(src *descendantSource, start jsonPos, end int) (*nom.AccountBlock, descendantList, bool, error) {
		cuts = src.descendantArrays(cuts[:0], start, end)
		item := src.buf[start.off:end]
		if len(cuts) > 0 {
			shell = src.appendShell(shell[:0], start.off, end, cuts)
			item = shell
		}
		var w wireBlock
		if err := json.Unmarshal(item, &w); err != nil {
			var re *RPCError
			if errors.As(err, &re) {
				return nil, descendantList{}, false, re
			}
			return nil, descendantList{}, false, &RPCError{Code: ErrCodeInvalidParams, Message: fmt.Sprintf("invalid argument 0: %s", sanitizeJSONErr(err))}
		}
		blk := &nom.AccountBlock{
			Version:         w.Version,
			ChainIdentifier: w.ChainIdentifier,
			BlockType:       w.BlockType,
			Hash:            w.Hash,
			PreviousHash:    w.PreviousHash,
			Height:          w.Height,
			Address:         w.Address,
			ToAddress:       w.ToAddress,
			Amount:          w.Amount.val,
			TokenStandard:   w.TokenStandard,
			FromBlockHash:   w.FromBlockHash,
			Data:            []byte(w.Data),
			FusedPlasma:     w.FusedPlasma,
			Difficulty:      w.Difficulty,
			BasePlasma:      w.BasePlasma,
			TotalPlasma:     w.UsedPlasma,
			ChangesHash:     w.ChangesHash,
			PublicKey:       []byte(w.PublicKey),
			Signature:       []byte(w.Signature),
		}
		if blk.TotalPlasma == 0 && w.TotalPlasma != 0 {
			blk.TotalPlasma = w.TotalPlasma
		}
		if w.MomentumAcknowledged != nil {
			blk.MomentumAcknowledged.Hash = w.MomentumAcknowledged.Hash
			blk.MomentumAcknowledged.Height = w.MomentumAcknowledged.Height
		}
		if w.Nonce != "" {
			// P7-36: tolerate non-hex nonce strings by zeroing so verifier runs cleanly.
			if parsedNonce, nErr := nom.ParseNonce(w.Nonce); nErr == nil {
				blk.Nonce = parsedNonce
			}
		}
		return blk, src.selectedDescendants(cuts, w.DescendantBlocks), w.Amount.negative, nil
	}

	root, rootDescs, rootNeg, err := parseOne(src, jsonPos{}, len(src.buf))
	if err != nil {
		return nil, false, err
	}

	// The traversal order below (each frame's descendants parsed left to
	// right, then the most recently pushed frame popped first) is the P7
	// error-precedence contract and must not change.
	type frame struct {
		parent *nom.AccountBlock
		descs  descendantList
		depth  int
	}
	stack := make([]frame, 0, 8)
	if !rootDescs.empty() {
		stack = append(stack, frame{parent: root, descs: rootDescs, depth: 1})
	}
	remaining := maxIncomingAccountBlocks - 1 // the root is already parsed
	for len(stack) > 0 {
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if top.depth > jsonx.MaxDescendantDepth {
			return nil, false, &RPCError{Code: ErrCodeInvalidParams, Message: "invalid argument 0: descendantBlocks exceeds max depth 10000"}
		}
		if top.descs.count > remaining {
			return nil, false, &RPCError{Code: ErrCodeInvalidParams, Message: "invalid argument 0: descendantBlocks exceeds max total blocks 10000"}
		}
		remaining -= top.descs.count
		src := top.descs.src
		top.parent.DescendantBlocks = make([]*nom.AccountBlock, 0, top.descs.count)
		for pos := top.descs.first(); pos.off >= 0; {
			descEnd := src.valueEnd(pos)
			// Element spans carry no surrounding whitespace, so only a 4-byte
			// element can be null. Checking the length first also spares the
			// race detector a range check over every subtree.
			if descEnd.off-pos.off == len("null") && isJSONNull(src.buf[pos.off:descEnd.off]) {
				return nil, false, &RPCError{Code: ErrCodeInvalidParams, Message: "invalid argument 0: descendant block must not be null"}
			}
			child, grandDescs, _, err := parseOne(src, pos, descEnd.off)
			if err != nil {
				return nil, false, err
			}
			if child.Address == types.ZeroAddress && child.Hash == types.ZeroHash && child.BlockType == 0 && child.Height == 0 && child.Version == 0 {
				return nil, false, &RPCError{Code: ErrCodeInvalidParams, Message: "invalid argument 0: descendant block must not be empty"}
			}
			top.parent.DescendantBlocks = append(top.parent.DescendantBlocks, child)
			if !grandDescs.empty() {
				stack = append(stack, frame{parent: child, descs: grandDescs, depth: top.depth + 1})
			}
			pos = top.descs.next(descEnd)
		}
	}
	return root, rootNeg, nil
}

// -----------------------------------------------------------------------------
// Linear-time descendantBlocks traversal (LUP-198)
//
// Decoding descendantBlocks as []json.RawMessage made every nesting level
// re-validate and copy its whole subtree, which is O(size × depth): one 4.3 MiB
// publishRawTransaction nested 4,900 deep cost 13.5 s of CPU and 20 GiB of
// allocations. The helpers below keep encoding/json as the only decoder of
// block fields, but give it each block's own bytes only:
//
//  1. newDescendantSource makes one structural pass over the (already
//     validated) input and records the end offset of every object/array of at
//     least minIndexedContainer bytes. Offsets travel as jsonPos, which
//     carries the index position of the next indexed container, so skipping
//     a nested subtree later costs one index read: no rescan, no search.
//  2. descendantArrays walks a block's top-level members and finds those
//     encoding/json binds to the descendantBlocks field (see
//     isDescendantBlocksKey) whose value is an array.
//  3. appendShell copies the block with each such array replaced by the
//     marker [k]. Arrays decode into []json.RawMessage without error, so
//     decoding the shell produces the same field values and the same first
//     error as decoding the block itself. The marker left in DescendantBlocks
//     names the array encoding/json kept (the last one, or none after a later
//     null).
//
// Every input byte is therefore decoded once and skipped a bounded number of
// times, and descendant blocks are sub-slices of the request, not copies.
// -----------------------------------------------------------------------------

// minIndexedContainer is the smallest object/array whose end offset is
// recorded. Smaller containers are rescanned when skipped; they hold fewer
// than minIndexedContainer bytes, so the rescans stay a constant factor.
const minIndexedContainer = 64

// descendantBlocksField is the JSON name of wireBlock.DescendantBlocks.
const descendantBlocksField = "descendantBlocks"

// containerSpan is an indexed object/array, buf[start:end]. next is the index
// position of the first container that starts at or after end, that is, just
// past every container indexed inside this one.
type containerSpan struct {
	start, end, next int
}

// jsonPos is an offset into a descendantSource together with idx, the index
// position of the first indexed container that starts at or after off.
//
// Carrying idx with every offset is what makes skipping O(1): an indexed
// container at off is index[idx], found without a search. Offsets are not
// visited in order (frames are popped last-in first-out, so the traversal
// returns to arrays that lie before ones it has already parsed, and each
// element is skipped once when its list is counted and again when it is
// parsed), so one forward cursor would not do; each jsonPos is derived from
// the position it was reached from instead. Every step keeps idx exact:
// whitespace, punctuation, strings and scalars contain no container; entering
// indexed container idx gives idx+1; skipping it gives its next; and an
// unindexed container holds nothing indexed, so idx stays.
type jsonPos struct {
	off, idx int
}

// descendantCut is the array value of one descendantBlocks member of a block:
// buf[start.off:end].
type descendantCut struct {
	start jsonPos
	end   int
}

// descendantSource is a validated JSON document plus the index of its large
// containers, sorted by start offset.
type descendantSource struct {
	buf   []byte
	index []containerSpan
	// work counts the index entries valueEnd reads plus the container bytes
	// it rescans: a deterministic measure of skipping cost, used by tests.
	work int
}

// descendantList is the JSON array whose elements are one block's
// descendants. The zero value means the block has none.
type descendantList struct {
	src   *descendantSource
	start jsonPos // the array's '['
	end   int     // offset just past the array's ']'
	// count is the number of elements, > 0 when src != nil. Counting stops
	// past maxIncomingAccountBlocks, which is enough to reject the list.
	count int
}

func (l descendantList) empty() bool { return l.src == nil }

// first returns the position of the first element, or off -1 when there is
// none.
func (l descendantList) first() jsonPos {
	if l.src == nil {
		return jsonPos{off: -1}
	}
	i := skipJSONSpace(l.src.buf, l.start.off+1)
	if i >= l.end || l.src.buf[i] == ']' {
		return jsonPos{off: -1}
	}
	return jsonPos{off: i, idx: l.src.enter(l.start)}
}

// next returns the position of the element after the one ending at elemEnd,
// or off -1 after the last element.
func (l descendantList) next(elemEnd jsonPos) jsonPos {
	buf := l.src.buf
	i := skipJSONSpace(buf, elemEnd.off)
	if i >= l.end || buf[i] != ',' {
		return jsonPos{off: -1}
	}
	return jsonPos{off: skipJSONSpace(buf, i+1), idx: elemEnd.idx}
}

// newDescendantSource indexes buf, which must already be valid JSON
// (jsonx.CheckDepth). Malformed input cannot make it panic.
func newDescendantSource(buf []byte) *descendantSource {
	var index []containerSpan
	var open []int // positions in index of the containers still open
	for i := 0; i < len(buf); i++ {
		switch buf[i] {
		case '"':
			i = jsonStringEnd(buf, i) - 1
		case '{', '[':
			open = append(open, len(index))
			index = append(index, containerSpan{start: i, end: -1})
		case '}', ']':
			if len(open) == 0 {
				continue
			}
			at := open[len(open)-1]
			open = open[:len(open)-1]
			if i+1-index[at].start >= minIndexedContainer {
				index[at].end = i + 1
				// The next container recorded is the first to start after
				// this one ends. In valid JSON later truncations (below) only
				// drop containers recorded after this point (an enclosing
				// container is larger, so it is kept), and whatever takes
				// position next starts later still.
				index[at].next = len(index)
			} else {
				// Everything recorded after a small container lies inside it and
				// is smaller still, so dropping the tail keeps index sorted.
				index = index[:at]
			}
		}
	}
	// Only malformed input leaves containers open; drop them.
	for len(open) > 0 {
		index = index[:open[len(open)-1]]
		open = open[:len(open)-1]
	}
	return &descendantSource{buf: buf, index: index}
}

// indexed reports whether the container at p is in the index, as index[p.idx].
func (s *descendantSource) indexed(p jsonPos) bool {
	return p.idx < len(s.index) && s.index[p.idx].start == p.off
}

// enter returns the idx of positions just inside the container at p: the
// containers indexed inside an indexed container follow it in the index, and
// an unindexed one holds none.
func (s *descendantSource) enter(p jsonPos) int {
	if s.indexed(p) {
		return p.idx + 1
	}
	return p.idx
}

// valueEnd returns the position just past the JSON value starting at p.
func (s *descendantSource) valueEnd(p jsonPos) jsonPos {
	buf := s.buf
	pos := p.off
	if pos >= len(buf) {
		return jsonPos{off: len(buf), idx: p.idx}
	}
	switch buf[pos] {
	case '"':
		return jsonPos{off: jsonStringEnd(buf, pos), idx: p.idx}
	case '{', '[':
		if s.indexed(p) {
			s.work++
			c := s.index[p.idx]
			return jsonPos{off: c.end, idx: c.next}
		}
		// Smaller than minIndexedContainer, so nothing inside is indexed
		// either and p.idx still names the next indexed container.
		depth := 0
		for i := pos; i < len(buf); i++ {
			switch buf[i] {
			case '"':
				i = jsonStringEnd(buf, i) - 1
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					s.work += i + 1 - pos
					return jsonPos{off: i + 1, idx: p.idx}
				}
			}
		}
		s.work += len(buf) - pos
		return jsonPos{off: len(buf), idx: p.idx}
	default: // number, true, false or null
		i := pos
		for i < len(buf) {
			switch buf[i] {
			case ',', '}', ']', ' ', '\t', '\r', '\n':
				return jsonPos{off: i, idx: p.idx}
			}
			i++
		}
		return jsonPos{off: i, idx: p.idx}
	}
}

// descendantArrays appends to cuts, in document order, the array values of
// the top-level members of the object at buf[start.off:end] that bind to the
// descendantBlocks field. Nothing is appended when the value is not an
// object.
func (s *descendantSource) descendantArrays(cuts []descendantCut, start jsonPos, end int) []descendantCut {
	buf := s.buf
	i := skipJSONSpace(buf, start.off)
	if i >= end || buf[i] != '{' {
		return cuts
	}
	idx := s.enter(jsonPos{off: i, idx: start.idx})
	i = skipJSONSpace(buf, i+1)
	for i < end && buf[i] == '"' {
		keyEnd := jsonStringEnd(buf, i)
		key := buf[i:keyEnd]
		i = skipJSONSpace(buf, keyEnd)
		if i >= end || buf[i] != ':' {
			return cuts
		}
		i = skipJSONSpace(buf, i+1)
		if i >= end {
			return cuts
		}
		val := jsonPos{off: i, idx: idx}
		valEnd := s.valueEnd(val)
		if buf[i] == '[' && isDescendantBlocksKey(key) {
			cuts = append(cuts, descendantCut{start: val, end: valEnd.off})
		}
		idx = valEnd.idx
		i = skipJSONSpace(buf, valEnd.off)
		if i < end && buf[i] == ',' {
			i = skipJSONSpace(buf, i+1)
		}
	}
	return cuts
}

// appendShell appends buf[start:end] to out with each cuts[k] (ascending,
// non-overlapping, inside the range) replaced by the marker [k].
func (s *descendantSource) appendShell(out []byte, start, end int, cuts []descendantCut) []byte {
	prev := start
	for k, c := range cuts {
		out = append(out, s.buf[prev:c.start.off]...)
		out = append(out, '[')
		out = strconv.AppendInt(out, int64(k), 10)
		out = append(out, ']')
		prev = c.end
	}
	return append(out, s.buf[prev:end]...)
}

// selectedDescendants maps the DescendantBlocks value decoded from a shell
// back to the original array it stands for.
//
// With repeated descendantBlocks keys the decoded marker names the last array
// (none after a later null), and that array's elements are parsed afresh, so
// the last array wins whole. That is what decoding into []json.RawMessage has
// always done here, and the parity oracle in the tests (the pre-LUP-198
// parser) checks against exactly that. Upstream go-zenon decodes into
// []*AccountBlockMarshal instead, where encoding/json reuses the earlier
// array's element structs and merges a later element into them field by
// field. That existing difference is outside the oracle's scope; it only
// affects requests ledger.publishRawTransaction refuses anyway, since a user
// block must have no descendants.
func (s *descendantSource) selectedDescendants(cuts []descendantCut, decoded []json.RawMessage) descendantList {
	if len(decoded) == 0 {
		return descendantList{}
	}
	if len(decoded) == 1 {
		if k, ok := parseShellMarker(decoded[0]); ok && k < len(cuts) {
			l := descendantList{src: s, start: cuts[k].start, end: cuts[k].end}
			for pos := l.first(); pos.off >= 0 && l.count <= maxIncomingAccountBlocks; pos = l.next(s.valueEnd(pos)) {
				l.count++
			}
			if l.count == 0 {
				return descendantList{}
			}
			return l
		}
	}
	// Unreachable while isDescendantBlocksKey matches exactly the keys
	// encoding/json binds to the field: decoded then holds the elements of an
	// array that was not cut. They are verbatim copies, so parsing them as a
	// standalone array still gives the previous result.
	size := 1 + len(decoded)
	for _, d := range decoded {
		size += len(d)
	}
	arr := make([]byte, 0, size)
	arr = append(arr, '[')
	for i, d := range decoded {
		if i > 0 {
			arr = append(arr, ',')
		}
		arr = append(arr, d...)
	}
	arr = append(arr, ']')
	return descendantList{src: newDescendantSource(arr), end: len(arr), count: len(decoded)}
}

// parseShellMarker parses the decimal index written by appendShell.
func parseShellMarker(m json.RawMessage) (int, bool) {
	if len(m) == 0 || len(m) > 10 || (len(m) > 1 && m[0] == '0') {
		return 0, false
	}
	k := 0
	for _, c := range m {
		if c < '0' || c > '9' {
			return 0, false
		}
		k = k*10 + int(c-'0')
	}
	return k, true
}

// isDescendantBlocksKey reports whether the quoted JSON object key binds to
// wireBlock.DescendantBlocks. encoding/json (both the v1 decoder and the v2
// engine with v1 options) takes the exact name, or failing that a name equal
// under strings.EqualFold, after unescaping. No other wireBlock field name
// folds to descendantBlocks, so the fold test alone is exact.
func isDescendantBlocksKey(quoted []byte) bool {
	if len(quoted) < 2 {
		return false
	}
	inner := quoted[1 : len(quoted)-1]
	// Each rune that folds to an ASCII letter takes 1–3 bytes of UTF-8 or a
	// 6-byte \uXXXX escape, which bounds the encoded length of a match.
	if len(inner) < len(descendantBlocksField) || len(inner) > 6*len(descendantBlocksField) {
		return false
	}
	if bytes.IndexByte(inner, '\\') < 0 {
		return bytes.EqualFold(inner, []byte(descendantBlocksField))
	}
	var key string
	if err := json.Unmarshal(quoted, &key); err != nil {
		return false
	}
	return strings.EqualFold(key, descendantBlocksField)
}

// jsonStringEnd returns the offset just past the JSON string starting at the
// quote buf[start], or len(buf) when it is unterminated.
func jsonStringEnd(buf []byte, start int) int {
	j := start + 1
	for {
		k := bytes.IndexByte(buf[j:], '"')
		if k < 0 {
			return len(buf)
		}
		j += k
		backslashes := 0
		for p := j - 1; p > start && buf[p] == '\\'; p-- {
			backslashes++
		}
		if backslashes%2 == 0 {
			return j + 1
		}
		j++
	}
}

func skipJSONSpace(buf []byte, i int) int {
	for i < len(buf) {
		switch buf[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

// RPCDetailedMomentum enforces the exact spec/08 §3.1 key structure:
// {"blocks": [...], "momentum": {...}}.
type RPCDetailedMomentum struct {
	Blocks   []*RPCAccountBlock `json:"blocks"`
	Momentum *RPCMomentum       `json:"momentum"`
}

// RPCDetailedMomentumList enforces spec/08 §3.1: `more` has `omitempty` (omitted when false).
type RPCDetailedMomentumList struct {
	List  []*RPCDetailedMomentum `json:"list"`
	Count int                    `json:"count"`
	More  bool                   `json:"more,omitempty"`
}

// RPCMomentumList is the paginated Momentum list response.
type RPCMomentumList struct {
	List  []*RPCMomentum `json:"list"`
	Count int            `json:"count"`
}

// RPCAccountBlockList enforces spec/08 §3.1: `more` is ALWAYS present (no omitempty!).
type RPCAccountBlockList struct {
	List  []*RPCAccountBlock `json:"list"`
	Count int                `json:"count"`
	More  bool               `json:"more"`
}

// RPCBalanceInfoEntry maps a ZTS token to its Token metadata + balance string.
type RPCBalanceInfoEntry struct {
	Token   *RPCToken  `json:"token"`
	Balance AmountJSON `json:"balance"`
}

// RPCAccountInfo matches ledger.getAccountInfoByAddress (spec/08 §3.2).
type RPCAccountInfo struct {
	Address       string                          `json:"address"`
	AccountHeight uint64                          `json:"accountHeight"`
	BalanceInfo   map[string]*RPCBalanceInfoEntry `json:"balanceInfoMap"`
}

// -----------------------------------------------------------------------------
// Mandatory PascalCase Embedded Contract Schemas (spec/08 §3.1–§3.2)
// -----------------------------------------------------------------------------

// RPCPlasmaVariables matches embedded.plasma.getVariables (PascalCase keys!).
type RPCPlasmaVariables struct {
	MaxBasePlasmaInMomentum uint64 `json:"MaxBasePlasmaInMomentum"`
	FusedPlasmaTarget       uint64 `json:"FusedPlasmaTarget"`
	PowPlasmaTarget         uint64 `json:"PowPlasmaTarget"`
	MaxPriceChangePercent   uint64 `json:"MaxPriceChangePercent"`
	PriceChangeDenominator  uint64 `json:"PriceChangeDenominator"`
}

// RPCTimeChallengeInfo matches embedded.bridge/liquidity.getTimeChallengesInfo (PascalCase keys!).
type RPCTimeChallengeInfo struct {
	MethodName           string `json:"MethodName"`
	ParamsHash           string `json:"ParamsHash"`
	ChallengeStartHeight uint64 `json:"ChallengeStartHeight"`
}
