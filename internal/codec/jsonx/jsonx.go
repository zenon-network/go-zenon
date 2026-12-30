package jsonx

import (
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"strconv"

	"github.com/zenon-network/go-zenon-v1/internal/common"
)

// Protocol JSON safety caps (spec/02 §7, spec/03 §3.3).
const (
	MaxAmountDigits    = common.MaxAmountDigits // 77
	MaxDescendantDepth = 10_000
)

// JSON validation and parsing sentinel errors.
var (
	ErrInvalidJSON         = errors.New("jsonx: invalid JSON syntax")
	ErrTrailingTokens      = errors.New("jsonx: trailing tokens after top-level JSON value")
	ErrMaxDepthExceeded    = errors.New("jsonx: maximum JSON nesting depth exceeded")
	ErrInvalidDepthLimit   = errors.New("jsonx: invalid depth limit")
	ErrFloatOverflow       = errors.New("jsonx: JSON number overflows float64 to infinity")
	ErrAmountTooManyDigits = errors.New("jsonx: amount exceeds maximum digits")
	ErrInvalidAmount       = errors.New("jsonx: invalid decimal amount")
	ErrExpectedObject      = errors.New("jsonx: expected JSON object")
	ErrExpectedArray       = errors.New("jsonx: expected JSON array")
)

// EqualFoldASCII reports whether a and b are equal under ASCII case-folding
// ('A'..'Z' <-> 'a'..'z') with zero allocations.
func EqualFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca == cb {
			continue
		}
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

// MatchField matches a JSON object key against declared field names using Go
// encoding/json semantics (spec/03 §3.3): exact match wins over any case-folded
// match; otherwise the first field in declaration order matching under ASCII
// case-folding wins. Returns -1 when no field matches (unknown key).
func MatchField(key string, fields []string) int {
	for i, f := range fields {
		if f == key {
			return i
		}
	}
	for i, f := range fields {
		if EqualFoldASCII(f, key) {
			return i
		}
	}
	return -1
}

// CheckAmountDigits enforces the pre-parse MaxAmountDigits (77) cap on a decimal
// amount string before integer parsing. An optional leading '-' is excluded from
// the 77-character cap, while an optional leading '+' counts toward the 77-char
// cap (e.g. "+" + 76 digits passes; "+" + 77 digits is rejected).
func CheckAmountDigits(s string) error {
	if len(s) == 0 {
		return ErrInvalidAmount
	}
	digits := s
	if digits[0] == '-' {
		digits = digits[1:]
		if len(digits) == 0 {
			return ErrInvalidAmount
		}
		if len(digits) > MaxAmountDigits {
			return ErrAmountTooManyDigits
		}
	} else {
		if len(digits) > MaxAmountDigits {
			return ErrAmountTooManyDigits
		}
		if digits[0] == '+' {
			digits = digits[1:]
			if len(digits) == 0 {
				return ErrInvalidAmount
			}
		}
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return ErrInvalidAmount
		}
	}
	return nil
}

// ParseAmountUint256 parses an unsigned base-10 JSON amount string into a
// Uint256, enforcing MaxAmountDigits (77) before integer parsing.
func ParseAmountUint256(s string) (common.Uint256, error) {
	u, err := common.ParseDecimal(s, MaxAmountDigits)
	if err != nil {
		if errors.Is(err, common.ErrDecimalTooManyDigits) {
			return common.ZeroUint256(), ErrAmountTooManyDigits
		}
		return common.ZeroUint256(), err
	}
	return u, nil
}

// ParseAmountBigInt parses a signed or unsigned base-10 JSON amount string into
// a *big.Int after enforcing MaxAmountDigits (77) on the digit count.
func ParseAmountBigInt(s string) (*big.Int, error) {
	if err := CheckAmountDigits(s); err != nil {
		return nil, err
	}
	v, ok := new(big.Int).SetString(s, 10)
	if !ok {
		return nil, ErrInvalidAmount
	}
	return v, nil
}

// CheckDepth validates RFC 8259 JSON syntax and enforces container nesting depth
// <= maxDepth using an explicit heap stack (zero recursion), rejecting trailing
// tokens and truncated or malformed inputs.
func CheckDepth(data []byte, maxDepth int) error {
	return validateIterative(data, maxDepth, false)
}

// IsValidJSON reports whether s is valid JSON matching RFC 8259 and Go
// encoding/json.Unmarshal rules for Bridge metadata validation: rejects empty
// input, malformed syntax, nesting depth > MaxDescendantDepth (10,000),
// trailing tokens, and numbers overflowing float64 to +Inf/-Inf.
func IsValidJSON(s string) bool {
	return IsValidJSONBytes([]byte(s))
}

// IsValidJSONBytes is the byte-slice counterpart of IsValidJSON.
func IsValidJSONBytes(data []byte) bool {
	return validateIterative(data, MaxDescendantDepth, true) == nil
}

type parseExpect uint8

const (
	expectValueNoClose parseExpect = iota
	expectValueOrArrayClose
	expectObjectKeyOrClose
	expectObjectKey
	expectColon
	expectAfterValue
)

func skipWS(b []byte, pos int) int {
	for pos < len(b) {
		switch b[pos] {
		case ' ', '\t', '\r', '\n':
			pos++
		default:
			return pos
		}
	}
	return pos
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func scanString(b []byte, start int) (int, error) {
	i := start + 1
	for i < len(b) {
		c := b[i]
		if c == '"' {
			return i + 1, nil
		}
		if c < 0x20 {
			return 0, ErrInvalidJSON
		}
		if c == '\\' {
			i++
			if i >= len(b) {
				return 0, ErrInvalidJSON
			}
			switch b[i] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				i++
			case 'u':
				if i+5 > len(b) ||
					!isHexDigit(b[i+1]) || !isHexDigit(b[i+2]) ||
					!isHexDigit(b[i+3]) || !isHexDigit(b[i+4]) {
					return 0, ErrInvalidJSON
				}
				i += 5
			default:
				return 0, ErrInvalidJSON
			}
		} else {
			i++
		}
	}
	return 0, ErrInvalidJSON
}

func scanNumber(b []byte, start int, checkFloatOverflow bool) (int, error) {
	i := start
	if i < len(b) && b[i] == '-' {
		i++
	}
	if i >= len(b) {
		return 0, ErrInvalidJSON
	}
	if b[i] == '0' {
		i++
		if i < len(b) && b[i] >= '0' && b[i] <= '9' {
			return 0, ErrInvalidJSON
		}
	} else if b[i] >= '1' && b[i] <= '9' {
		i++
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	} else {
		return 0, ErrInvalidJSON
	}

	if i < len(b) && b[i] == '.' {
		i++
		if i >= len(b) || b[i] < '0' || b[i] > '9' {
			return 0, ErrInvalidJSON
		}
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}

	if i < len(b) && (b[i] == 'e' || b[i] == 'E') {
		i++
		if i < len(b) && (b[i] == '+' || b[i] == '-') {
			i++
		}
		if i >= len(b) || b[i] < '0' || b[i] > '9' {
			return 0, ErrInvalidJSON
		}
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}

	if checkFloatOverflow {
		f, err := strconv.ParseFloat(string(b[start:i]), 64)
		if err != nil && math.IsInf(f, 0) {
			return 0, ErrFloatOverflow
		}
	}
	return i, nil
}

// scanValueEnd validates and scans one complete JSON value starting at b[start]
// iteratively using an explicit heap stack with nesting bounded by maxDepth.
func scanValueEnd(b []byte, start int, maxDepth int, checkFloatOverflow bool) (int, error) {
	if maxDepth < 0 {
		return 0, ErrInvalidDepthLimit
	}
	var stack []byte
	expect := expectValueNoClose
	pos := skipWS(b, start)

	for {
		pos = skipWS(b, pos)
		switch expect {
		case expectValueOrArrayClose:
			if pos >= len(b) {
				return 0, ErrInvalidJSON
			}
			if b[pos] == ']' {
				stack = stack[:len(stack)-1]
				pos++
				expect = expectAfterValue
				continue
			}
			expect = expectValueNoClose
			continue

		case expectValueNoClose:
			if pos >= len(b) {
				return 0, ErrInvalidJSON
			}
			switch c := b[pos]; c {
			case '{':
				if len(stack) >= maxDepth {
					return 0, ErrMaxDepthExceeded
				}
				stack = append(stack, '{')
				pos++
				expect = expectObjectKeyOrClose
			case '[':
				if len(stack) >= maxDepth {
					return 0, ErrMaxDepthExceeded
				}
				stack = append(stack, '[')
				pos++
				expect = expectValueOrArrayClose
			case '"':
				end, err := scanString(b, pos)
				if err != nil {
					return 0, err
				}
				pos = end
				expect = expectAfterValue
			case 't':
				if pos+4 > len(b) || string(b[pos:pos+4]) != "true" {
					return 0, ErrInvalidJSON
				}
				pos += 4
				expect = expectAfterValue
			case 'f':
				if pos+5 > len(b) || string(b[pos:pos+5]) != "false" {
					return 0, ErrInvalidJSON
				}
				pos += 5
				expect = expectAfterValue
			case 'n':
				if pos+4 > len(b) || string(b[pos:pos+4]) != "null" {
					return 0, ErrInvalidJSON
				}
				pos += 4
				expect = expectAfterValue
			default:
				if c == '-' || (c >= '0' && c <= '9') {
					end, err := scanNumber(b, pos, checkFloatOverflow)
					if err != nil {
						return 0, err
					}
					pos = end
					expect = expectAfterValue
				} else {
					return 0, ErrInvalidJSON
				}
			}

		case expectObjectKeyOrClose:
			if pos >= len(b) {
				return 0, ErrInvalidJSON
			}
			if b[pos] == '}' {
				stack = stack[:len(stack)-1]
				pos++
				expect = expectAfterValue
				continue
			}
			if b[pos] != '"' {
				return 0, ErrInvalidJSON
			}
			end, err := scanString(b, pos)
			if err != nil {
				return 0, err
			}
			pos = end
			expect = expectColon

		case expectObjectKey:
			if pos >= len(b) || b[pos] != '"' {
				return 0, ErrInvalidJSON
			}
			end, err := scanString(b, pos)
			if err != nil {
				return 0, err
			}
			pos = end
			expect = expectColon

		case expectColon:
			if pos >= len(b) || b[pos] != ':' {
				return 0, ErrInvalidJSON
			}
			pos++
			expect = expectValueNoClose

		case expectAfterValue:
			if len(stack) == 0 {
				return pos, nil
			}
			if pos >= len(b) {
				return 0, ErrInvalidJSON
			}
			top := stack[len(stack)-1]
			if top == '{' {
				if b[pos] == ',' {
					pos++
					expect = expectObjectKey
				} else if b[pos] == '}' {
					stack = stack[:len(stack)-1]
					pos++
				} else {
					return 0, ErrInvalidJSON
				}
			} else {
				if b[pos] == ',' {
					pos++
					expect = expectValueNoClose
				} else if b[pos] == ']' {
					stack = stack[:len(stack)-1]
					pos++
				} else {
					return 0, ErrInvalidJSON
				}
			}
		}
	}
}

func validateIterative(b []byte, maxDepth int, checkFloatOverflow bool) error {
	end, err := scanValueEnd(b, 0, maxDepth, checkFloatOverflow)
	if err != nil {
		return err
	}
	end = skipWS(b, end)
	if end != len(b) {
		return ErrTrailingTokens
	}
	return nil
}

// IterObject iterates top-level key-value pairs of a JSON object in wire order
// (so callers handling duplicate keys let the last occurrence win). Each value
// slice is scanned iteratively with nesting bounded by maxDepth (relative to
// the value itself) so deeply nested sub-values never recurse on the Go stack.
func IterObject(data []byte, maxDepth int, fn func(key string, rawVal []byte) error) error {
	if maxDepth < 0 {
		return ErrInvalidDepthLimit
	}
	pos := skipWS(data, 0)
	if pos >= len(data) || data[pos] != '{' {
		return ErrExpectedObject
	}
	pos = skipWS(data, pos+1)
	if pos >= len(data) {
		return ErrInvalidJSON
	}
	if data[pos] == '}' {
		if skipWS(data, pos+1) != len(data) {
			return ErrTrailingTokens
		}
		return nil
	}

	for {
		if pos >= len(data) || data[pos] != '"' {
			return ErrInvalidJSON
		}
		keyEnd, err := scanString(data, pos)
		if err != nil {
			return err
		}
		var key string
		if err := json.Unmarshal(data[pos:keyEnd], &key); err != nil {
			return ErrInvalidJSON
		}
		pos = skipWS(data, keyEnd)
		if pos >= len(data) || data[pos] != ':' {
			return ErrInvalidJSON
		}
		valStart := skipWS(data, pos+1)
		valEnd, err := scanValueEnd(data, valStart, maxDepth, false)
		if err != nil {
			return err
		}
		if fn != nil {
			if err := fn(key, data[valStart:valEnd]); err != nil {
				return err
			}
		}
		pos = skipWS(data, valEnd)
		if pos >= len(data) {
			return ErrInvalidJSON
		}
		if data[pos] == '}' {
			if skipWS(data, pos+1) != len(data) {
				return ErrTrailingTokens
			}
			return nil
		}
		if data[pos] != ',' {
			return ErrInvalidJSON
		}
		pos = skipWS(data, pos+1)
	}
}

// IterArray iterates top-level elements of a JSON array in order, scanning each
// element iteratively with nesting bounded by maxDepth (zero recursion).
func IterArray(data []byte, maxDepth int, fn func(index int, rawElem []byte) error) error {
	if maxDepth < 0 {
		return ErrInvalidDepthLimit
	}
	pos := skipWS(data, 0)
	if pos >= len(data) || data[pos] != '[' {
		return ErrExpectedArray
	}
	pos = skipWS(data, pos+1)
	if pos >= len(data) {
		return ErrInvalidJSON
	}
	if data[pos] == ']' {
		if skipWS(data, pos+1) != len(data) {
			return ErrTrailingTokens
		}
		return nil
	}

	for idx := 0; ; idx++ {
		elemStart := pos
		elemEnd, err := scanValueEnd(data, elemStart, maxDepth, false)
		if err != nil {
			return err
		}
		if fn != nil {
			if err := fn(idx, data[elemStart:elemEnd]); err != nil {
				return err
			}
		}
		pos = skipWS(data, elemEnd)
		if pos >= len(data) {
			return ErrInvalidJSON
		}
		if data[pos] == ']' {
			if skipWS(data, pos+1) != len(data) {
				return ErrTrailingTokens
			}
			return nil
		}
		if data[pos] != ',' {
			return ErrInvalidJSON
		}
		pos = skipWS(data, pos+1)
	}
}

type cursorFrame struct {
	kind  byte // '{' or '['
	first bool
}

// Cursor is an O(N) linear-time, stack-safe iterative streaming JSON reader.
// Every byte of input is visited at most once, enabling O(N) unmarshaling of
// deeply nested structures (such as 10,000-deep AccountBlock.descendantBlocks)
// without Go call-stack recursion or quadratic re-scanning.
type Cursor struct {
	data     []byte
	pos      int
	maxDepth int
	stack    []cursorFrame
}

// NewCursor constructs a streaming Cursor over data bounding total container
// nesting depth to maxDepth.
func NewCursor(data []byte, maxDepth int) (*Cursor, error) {
	if maxDepth < 0 {
		return nil, ErrInvalidDepthLimit
	}
	return &Cursor{
		data:     data,
		pos:      skipWS(data, 0),
		maxDepth: maxDepth,
	}, nil
}

// Depth returns the current container nesting depth.
func (c *Cursor) Depth() int {
	return len(c.stack)
}

// Peek returns the next non-whitespace byte without advancing the cursor.
func (c *Cursor) Peek() (byte, error) {
	c.pos = skipWS(c.data, c.pos)
	if c.pos >= len(c.data) {
		return 0, ErrInvalidJSON
	}
	return c.data[c.pos], nil
}

// BeginObject consumes '{' and pushes an object frame onto the cursor stack.
func (c *Cursor) BeginObject() error {
	c.pos = skipWS(c.data, c.pos)
	if c.pos >= len(c.data) || c.data[c.pos] != '{' {
		return ErrExpectedObject
	}
	if len(c.stack) >= c.maxDepth {
		return ErrMaxDepthExceeded
	}
	c.stack = append(c.stack, cursorFrame{kind: '{', first: true})
	c.pos++
	return nil
}

// NextKey reads the next object key and consumes its separating ':'.
// When the object closes ('}'), it pops the object frame and returns ("", false, nil).
func (c *Cursor) NextKey() (key string, ok bool, err error) {
	if len(c.stack) == 0 || c.stack[len(c.stack)-1].kind != '{' {
		return "", false, ErrExpectedObject
	}
	top := &c.stack[len(c.stack)-1]
	c.pos = skipWS(c.data, c.pos)
	if c.pos >= len(c.data) {
		return "", false, ErrInvalidJSON
	}
	if top.first {
		if c.data[c.pos] == '}' {
			c.stack = c.stack[:len(c.stack)-1]
			c.pos++
			return "", false, nil
		}
		top.first = false
	} else {
		if c.data[c.pos] == '}' {
			c.stack = c.stack[:len(c.stack)-1]
			c.pos++
			return "", false, nil
		}
		if c.data[c.pos] != ',' {
			return "", false, ErrInvalidJSON
		}
		c.pos = skipWS(c.data, c.pos+1)
	}

	if c.pos >= len(c.data) || c.data[c.pos] != '"' {
		return "", false, ErrInvalidJSON
	}
	keyEnd, err := scanString(c.data, c.pos)
	if err != nil {
		return "", false, err
	}
	if err := json.Unmarshal(c.data[c.pos:keyEnd], &key); err != nil {
		return "", false, ErrInvalidJSON
	}
	c.pos = skipWS(c.data, keyEnd)
	if c.pos >= len(c.data) || c.data[c.pos] != ':' {
		return "", false, ErrInvalidJSON
	}
	c.pos = skipWS(c.data, c.pos+1)
	return key, true, nil
}

// BeginArray consumes '[' and pushes an array frame onto the cursor stack.
func (c *Cursor) BeginArray() error {
	c.pos = skipWS(c.data, c.pos)
	if c.pos >= len(c.data) || c.data[c.pos] != '[' {
		return ErrExpectedArray
	}
	if len(c.stack) >= c.maxDepth {
		return ErrMaxDepthExceeded
	}
	c.stack = append(c.stack, cursorFrame{kind: '[', first: true})
	c.pos++
	return nil
}

// MoreArray advances to the next array element (consuming ',' after prior
// elements) or pops the array frame on ']' and returns (false, nil).
func (c *Cursor) MoreArray() (bool, error) {
	if len(c.stack) == 0 || c.stack[len(c.stack)-1].kind != '[' {
		return false, ErrExpectedArray
	}
	top := &c.stack[len(c.stack)-1]
	c.pos = skipWS(c.data, c.pos)
	if c.pos >= len(c.data) {
		return false, ErrInvalidJSON
	}
	if top.first {
		if c.data[c.pos] == ']' {
			c.stack = c.stack[:len(c.stack)-1]
			c.pos++
			return false, nil
		}
		top.first = false
		return true, nil
	}
	if c.data[c.pos] == ']' {
		c.stack = c.stack[:len(c.stack)-1]
		c.pos++
		return false, nil
	}
	if c.data[c.pos] != ',' {
		return false, ErrInvalidJSON
	}
	c.pos = skipWS(c.data, c.pos+1)
	if c.pos >= len(c.data) || c.data[c.pos] == ']' {
		return false, ErrInvalidJSON
	}
	return true, nil
}

// ReadRawValue consumes and returns the raw JSON bytes of the next value,
// enforcing the remaining container depth budget (maxDepth - Depth()).
func (c *Cursor) ReadRawValue() ([]byte, error) {
	c.pos = skipWS(c.data, c.pos)
	remDepth := c.maxDepth - len(c.stack)
	end, err := scanValueEnd(c.data, c.pos, remDepth, false)
	if err != nil {
		return nil, err
	}
	raw := c.data[c.pos:end]
	c.pos = end
	return raw, nil
}

// SkipValue skips the next JSON value while enforcing the remaining depth budget.
func (c *Cursor) SkipValue() error {
	_, err := c.ReadRawValue()
	return err
}

// Finish asserts all containers have been closed and no trailing tokens remain.
func (c *Cursor) Finish() error {
	if len(c.stack) != 0 {
		return ErrInvalidJSON
	}
	c.pos = skipWS(c.data, c.pos)
	if c.pos != len(c.data) {
		return ErrTrailingTokens
	}
	return nil
}
