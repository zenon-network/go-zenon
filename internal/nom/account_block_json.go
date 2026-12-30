package nom

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/zenon-network/go-zenon-v1/internal/codec/jsonx"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// JSON field names for AccountBlock (spec/03 §3.3, spec/08 §3.1: TotalPlasma -> "usedPlasma").
var accountBlockJSONFields = []string{
	"version",              // 0
	"chainIdentifier",      // 1
	"blockType",            // 2
	"hash",                 // 3
	"previousHash",         // 4
	"height",               // 5
	"momentumAcknowledged", // 6
	"address",              // 7
	"toAddress",            // 8
	"amount",               // 9
	"tokenStandard",        // 10
	"fromBlockHash",        // 11
	"descendantBlocks",     // 12
	"data",                 // 13
	"fusedPlasma",          // 14
	"difficulty",           // 15
	"nonce",                // 16
	"basePlasma",           // 17
	"usedPlasma",           // 18
	"changesHash",          // 19
	"publicKey",            // 20
	"signature",            // 21
}

func appendJSONBytesRequired(dst []byte, b []byte) []byte {
	dst = append(dst, '"')
	if len(b) > 0 {
		encodedLen := base64.StdEncoding.EncodedLen(len(b))
		start := len(dst)
		dst = append(dst, make([]byte, encodedLen)...)
		base64.StdEncoding.Encode(dst[start:], b)
	}
	return append(dst, '"')
}

func appendJSONBytesNullable(dst []byte, b []byte) []byte {
	// nil marshals as null; empty non-nil []byte{} marshals as "", spec/03 §3.3.
	if b == nil {
		return append(dst, "null"...)
	}
	return appendJSONBytesRequired(dst, b)
}

// MarshalJSON implements json.Marshaler iteratively (zero recursion, O(N) time,
// safe up to MaxDescendantDepth = 10,000) matching spec/03 §3.3 and spec/08 §3.1.
func (ab *AccountBlock) MarshalJSON() ([]byte, error) {
	if ab == nil {
		return []byte("null"), nil
	}

	type marshalFrame struct {
		blk       *AccountBlock
		nextChild int
	}

	var out []byte
	stack := []marshalFrame{{blk: ab, nextChild: 0}}

	for len(stack) > 0 {
		topIdx := len(stack) - 1
		f := &stack[topIdx]
		b := f.blk

		if f.nextChild == 0 {
			out = append(out, `{"version":`...)
			out = strconv.AppendUint(out, b.Version, 10)
			out = append(out, `,"chainIdentifier":`...)
			out = strconv.AppendUint(out, b.ChainIdentifier, 10)
			out = append(out, `,"blockType":`...)
			out = strconv.AppendUint(out, b.BlockType, 10)
			out = append(out, `,"hash":"`...)
			out = append(out, b.Hash.String()...)
			out = append(out, `","previousHash":"`...)
			out = append(out, b.PreviousHash.String()...)
			out = append(out, `","height":`...)
			out = strconv.AppendUint(out, b.Height, 10)
			out = append(out, `,"momentumAcknowledged":{"hash":"`...)
			out = append(out, b.MomentumAcknowledged.Hash.String()...)
			out = append(out, `","height":`...)
			out = strconv.AppendUint(out, b.MomentumAcknowledged.Height, 10)
			out = append(out, `},"address":"`...)
			out = append(out, b.Address.String()...)
			out = append(out, `","toAddress":"`...)
			out = append(out, b.ToAddress.String()...)
			out = append(out, `","amount":"`...)
			out = append(out, b.Amount.String()...)
			out = append(out, `","tokenStandard":"`...)
			out = append(out, b.TokenStandard.String()...)
			out = append(out, `","fromBlockHash":"`...)
			out = append(out, b.FromBlockHash.String()...)
			out = append(out, `","descendantBlocks":[`...)
		}

		if f.nextChild < len(b.DescendantBlocks) {
			if len(stack) > MaxDescendantDepth {
				return nil, ErrMaxDescendantDepth
			}
			if f.nextChild > 0 {
				out = append(out, ',')
			}
			child := b.DescendantBlocks[f.nextChild]
			f.nextChild++
			if child == nil {
				out = append(out, "null"...)
				continue
			}
			stack = append(stack, marshalFrame{blk: child, nextChild: 0})
			continue
		}

		out = append(out, `],"data":`...)
		out = appendJSONBytesNullable(out, b.Data)
		out = append(out, `,"fusedPlasma":`...)
		out = strconv.AppendUint(out, b.FusedPlasma, 10)
		out = append(out, `,"difficulty":`...)
		out = strconv.AppendUint(out, b.Difficulty, 10)
		out = append(out, `,"nonce":"`...)
		out = append(out, b.Nonce.String()...)
		out = append(out, `","basePlasma":`...)
		out = strconv.AppendUint(out, b.BasePlasma, 10)
		out = append(out, `,"usedPlasma":`...)
		out = strconv.AppendUint(out, b.TotalPlasma, 10)
		out = append(out, `,"changesHash":"`...)
		out = append(out, b.ChangesHash.String()...)
		out = append(out, `","publicKey":`...)
		out = appendJSONBytesNullable(out, b.PublicKey)
		out = append(out, `,"signature":`...)
		out = appendJSONBytesNullable(out, b.Signature)
		out = append(out, '}')

		stack = stack[:topIdx]
	}

	return out, nil
}

func decodeJSONBase64Nullable(raw []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return nil, err
	}
	if s == "" {
		return []byte{}, nil
	}
	return base64.StdEncoding.DecodeString(s)
}

func decodeJSONHashHeight(raw []byte) (types.HashHeight, error) {
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return types.ZeroHashHeight, nil
	}
	var hh types.HashHeight
	fields := []string{"hash", "height"}
	err := jsonx.IterObject(trimmed, jsonx.MaxDescendantDepth, func(key string, val []byte) error {
		switch jsonx.MatchField(key, fields) {
		case 0:
			return hh.Hash.UnmarshalJSON(val)
		case 1:
			if bytes.Equal(bytes.TrimSpace(val), []byte("null")) {
				return nil
			}
			return json.Unmarshal(val, &hh.Height)
		}
		return nil
	})
	if err != nil {
		return types.ZeroHashHeight, err
	}
	return hh, nil
}

// UnmarshalJSON implements json.Unmarshaler iteratively using jsonx.Cursor
// (O(N) linear time, zero recursion, safe up to MaxDescendantDepth = 10,000),
// enforcing MaxAmountDigits = 77 pre-parse, ASCII case-folding keys, and
// last-duplicate-wins semantics (spec/03 §3.3).
func (ab *AccountBlock) UnmarshalJSON(data []byte) error {
	if ab == nil {
		return ErrNilAccountBlock
	}
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		return ErrInvalidNonceHex
	}

	// Each descendant level adds 2 JSON containers ({ and [), plus 2 for leaf fields/momentumAcknowledged.
	maxJSONDepth := 2*MaxDescendantDepth + 8
	cur, err := jsonx.NewCursor(trimmed, maxJSONDepth)
	if err != nil {
		return err
	}

	if err := cur.BeginObject(); err != nil {
		return err
	}

	type unmarshalFrame struct {
		blk      *AccountBlock
		inArray  bool
		depth    int
		hasNonce bool
	}

	*ab = AccountBlock{}
	stack := []unmarshalFrame{{blk: ab, inArray: false, depth: 0}}

	for len(stack) > 0 {
		topIdx := len(stack) - 1
		f := stack[topIdx]

		if f.inArray {
			more, err := cur.MoreArray()
			if err != nil {
				return err
			}
			if !more {
				stack = stack[:topIdx]
				continue
			}
			if f.depth >= MaxDescendantDepth {
				return ErrMaxDescendantDepth
			}
			nextByte, err := cur.Peek()
			if err != nil {
				return err
			}
			if nextByte == 'n' {
				raw, err := cur.ReadRawValue()
				if err != nil {
					return err
				}
				if !bytes.Equal(raw, []byte("null")) {
					return jsonx.ErrInvalidJSON
				}
				return errors.New("descendant block at index " + strconv.Itoa(len(f.blk.DescendantBlocks)) + " is null")
			}
			if err := cur.BeginObject(); err != nil {
				return err
			}
			child := &AccountBlock{}
			f.blk.DescendantBlocks = append(f.blk.DescendantBlocks, child)
			stack = append(stack, unmarshalFrame{blk: child, inArray: false, depth: f.depth + 1})
			continue
		}

		key, ok, err := cur.NextKey()
		if err != nil {
			return err
		}
		if !ok {
			if !stack[topIdx].hasNonce {
				return ErrInvalidNonceHex
			}
			stack = stack[:topIdx]
			continue
		}

		fieldIdx := jsonx.MatchField(key, accountBlockJSONFields)
		if fieldIdx == 12 {
			// descendantBlocks: stream iteratively instead of calling ReadRawValue (prevents O(N^2)!).
			nextByte, err := cur.Peek()
			if err != nil {
				return err
			}
			if nextByte == 'n' {
				raw, err := cur.ReadRawValue()
				if err != nil {
					return err
				}
				if !bytes.Equal(raw, []byte("null")) {
					return jsonx.ErrInvalidJSON
				}
				f.blk.DescendantBlocks = nil
				continue
			}
			if err := cur.BeginArray(); err != nil {
				return err
			}
			// Reset on duplicate descendantBlocks key so last occurrence wins.
			f.blk.DescendantBlocks = nil
			stack = append(stack, unmarshalFrame{blk: f.blk, inArray: true, depth: f.depth})
			continue
		}

		if fieldIdx < 0 {
			if err := cur.SkipValue(); err != nil {
				return err
			}
			continue
		}

		raw, err := cur.ReadRawValue()
		if err != nil {
			return err
		}
		isNull := bytes.Equal(bytes.TrimSpace(raw), []byte("null"))

		switch fieldIdx {
		case 0:
			if !isNull {
				if err := json.Unmarshal(raw, &f.blk.Version); err != nil {
					return err
				}
			}
		case 1:
			if !isNull {
				if err := json.Unmarshal(raw, &f.blk.ChainIdentifier); err != nil {
					return err
				}
			}
		case 2:
			if !isNull {
				if err := json.Unmarshal(raw, &f.blk.BlockType); err != nil {
					return err
				}
			}
		case 3:
			if err := f.blk.Hash.UnmarshalJSON(raw); err != nil {
				return err
			}
		case 4:
			if err := f.blk.PreviousHash.UnmarshalJSON(raw); err != nil {
				return err
			}
		case 5:
			if !isNull {
				if err := json.Unmarshal(raw, &f.blk.Height); err != nil {
					return err
				}
			}
		case 6:
			hh, err := decodeJSONHashHeight(raw)
			if err != nil {
				return err
			}
			f.blk.MomentumAcknowledged = hh
		case 7:
			if err := f.blk.Address.UnmarshalJSON(raw); err != nil {
				return err
			}
		case 8:
			if err := f.blk.ToAddress.UnmarshalJSON(raw); err != nil {
				return err
			}
		case 9:
			if isNull {
				f.blk.Amount = common.ZeroUint256()
			} else {
				var s string
				if err := json.Unmarshal(raw, &s); err != nil {
					return err
				}
				amt, err := jsonx.ParseAmountUint256(s)
				if err != nil {
					return err
				}
				f.blk.Amount = amt
			}
		case 10:
			if err := f.blk.TokenStandard.UnmarshalJSON(raw); err != nil {
				return err
			}
		case 11:
			if err := f.blk.FromBlockHash.UnmarshalJSON(raw); err != nil {
				return err
			}
		case 13:
			b, err := decodeJSONBase64Nullable(raw)
			if err != nil {
				return err
			}
			f.blk.Data = b
		case 14:
			if !isNull {
				if err := json.Unmarshal(raw, &f.blk.FusedPlasma); err != nil {
					return err
				}
			}
		case 15:
			if !isNull {
				if err := json.Unmarshal(raw, &f.blk.Difficulty); err != nil {
					return err
				}
			}
		case 16:
			if isNull {
				f.blk.Nonce = Nonce{}
				stack[topIdx].hasNonce = false
				continue
			}
			if err := f.blk.Nonce.UnmarshalJSON(raw); err != nil {
				return err
			}
			stack[topIdx].hasNonce = true
		case 17:
			if !isNull {
				if err := json.Unmarshal(raw, &f.blk.BasePlasma); err != nil {
					return err
				}
			}
		case 18:
			if !isNull {
				if err := json.Unmarshal(raw, &f.blk.TotalPlasma); err != nil {
					return err
				}
			}
		case 19:
			if err := f.blk.ChangesHash.UnmarshalJSON(raw); err != nil {
				return err
			}
		case 20:
			b, err := decodeJSONBase64Nullable(raw)
			if err != nil {
				return err
			}
			f.blk.PublicKey = b
		case 21:
			b, err := decodeJSONBase64Nullable(raw)
			if err != nil {
				return err
			}
			f.blk.Signature = b
		}
	}

	return cur.Finish()
}
