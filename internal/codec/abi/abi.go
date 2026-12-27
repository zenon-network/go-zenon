package abi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/zenon-network/go-zenon-v1/internal/crypto"
)

// Argument represents a single typed ABI input parameter.
type Argument struct {
	Name string
	Type Type
}

// Arguments is an ordered list of ABI parameters.
type Arguments []Argument

// headSize returns the byte size of the tuple head for args: the sum of every
// argument's headBytes. NewType only bounds a single T[N] so that its own head
// fits in int; several such arrays (or one plus any other argument) can still
// sum past math.MaxInt and wrap, e.g. 2 x uint8[math.MaxInt/32] goes negative
// and 3 x wraps back to a plausible positive size. Every sum is checked.
func (args Arguments) headSize() (int, error) {
	total := 0
	for i, arg := range args {
		hb, err := arg.Type.headBytes()
		if err != nil {
			return 0, fmt.Errorf("abi: arg %d: %w", i, err)
		}
		if hb > math.MaxInt-total {
			return 0, fmt.Errorf("%w: arg %d (%s) adds %d bytes to a %d-byte head", ErrHeadSizeOverflow, i, arg.Type.String(), hb, total)
		}
		total += hb
	}
	return total, nil
}

// Method represents a callable embedded contract ABI function.
type Method struct {
	Name   string
	Inputs Arguments
	sig    string
	id     [4]byte
}

// Sig returns the canonical method signature "{Name}({t_0},{t_1},...)".
func (m Method) Sig() string {
	return m.sig
}

// Id returns the 4-byte FIPS-202 SHA3-256 method selector.
func (m Method) Id() [4]byte {
	return m.id
}

// Variable represents an embedded contract storage ABI variable.
type Variable struct {
	Name   string
	Inputs Arguments
}

// ABI holds parsed methods and storage variables for a Zenon embedded contract.
type ABI struct {
	Methods     map[string]Method
	Variables   map[string]Variable
	methodsByID map[[4]byte]string
}

type jsonEntry struct {
	Type   string `json:"type"`
	Name   string `json:"name"`
	Inputs []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"inputs"`
}

// JSON parses a Zenon ABI JSON definition from an io.Reader.
func JSON(reader io.Reader) (ABI, error) {
	raw, err := io.ReadAll(reader)
	if err != nil {
		return ABI{}, err
	}
	return ParseJSON(raw)
}

// ParseJSON parses a Zenon ABI JSON definition from raw bytes.
func ParseJSON(data []byte) (ABI, error) {
	var entries []jsonEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return ABI{}, err
	}

	parsed := ABI{
		Methods:     make(map[string]Method),
		Variables:   make(map[string]Variable),
		methodsByID: make(map[[4]byte]string),
	}

	for _, e := range entries {
		args := make(Arguments, len(e.Inputs))
		typeNames := make([]string, len(e.Inputs))
		for i, in := range e.Inputs {
			typ, err := NewType(in.Type)
			if err != nil {
				return ABI{}, err
			}
			args[i] = Argument{Name: in.Name, Type: typ}
			typeNames[i] = typ.String()
		}
		// Reject schemas whose aggregate head cannot be addressed, for every entry
		// kind, so neither PackMethod/PackVariable nor the unpack paths ever see one.
		if _, err := args.headSize(); err != nil {
			return ABI{}, fmt.Errorf("abi: entry %q: %w", e.Name, err)
		}

		kind := e.Type
		if kind == "" {
			kind = "function"
		}

		switch kind {
		case "function":
			sig := fmt.Sprintf("%s(%s)", e.Name, strings.Join(typeNames, ","))
			sum := crypto.SHA3256([]byte(sig))
			var id [4]byte
			copy(id[:], sum[:4])
			parsed.Methods[e.Name] = Method{
				Name:   e.Name,
				Inputs: args,
				sig:    sig,
				id:     id,
			}
			parsed.methodsByID[id] = e.Name
		case "variable":
			if len(args) == 0 {
				return ABI{}, ErrEmptyVariableInputs
			}
			parsed.Variables[e.Name] = Variable{
				Name:   e.Name,
				Inputs: args,
			}
		default:
			return ABI{}, fmt.Errorf("abi: unsupported entry type %q", e.Type)
		}
	}

	return parsed, nil
}

// MethodById looks up a method by the leading 4-byte FIPS-202 SHA3-256 selector of sigdata.
func (a ABI) MethodById(sigdata []byte) (*Method, error) {
	if len(sigdata) < 4 {
		return nil, ErrMethodNotFound
	}
	var want [4]byte
	copy(want[:], sigdata[:4])
	if name, ok := a.methodsByID[want]; ok {
		m := a.Methods[name]
		return &m, nil
	}
	for _, m := range a.Methods {
		if m.id == want {
			mc := m
			return &mc, nil
		}
	}
	return nil, ErrMethodNotFound
}

// PackMethod encodes a method call as 4-byte SHA3-256 selector || ABI-encoded arguments.
func (a ABI) PackMethod(name string, args ...any) ([]byte, error) {
	m, ok := a.Methods[name]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrMethodNotFound, name)
	}
	packedArgs, err := m.Inputs.Pack(args...)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 4+len(packedArgs))
	copy(out[:4], m.id[:])
	copy(out[4:], packedArgs)
	return out, nil
}

// PackVariable encodes a storage variable's fields without a method selector.
func (a ABI) PackVariable(name string, args ...any) ([]byte, error) {
	v, ok := a.Variables[name]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrVariableNotFound, name)
	}
	packed, err := v.Inputs.Pack(args...)
	if err != nil {
		return nil, fmt.Errorf("%w: variable %s: %w", ErrInvalidVariableData, name, err)
	}
	return packed, nil
}

// UnpackMethod unpacks a non-empty method call (requiring len(data) > 4 and matching selector).
func (a ABI) UnpackMethod(dst any, name string, data []byte) error {
	m, ok := a.Methods[name]
	if !ok {
		return fmt.Errorf("%w: %s", ErrMethodNotFound, name)
	}
	if len(m.Inputs) == 0 {
		return fmt.Errorf("%w: method %s has no inputs; use UnpackEmptyMethod", ErrInvalidMethodData, name)
	}
	if len(data) <= 4 {
		return fmt.Errorf("%w: method %s requires > 4 bytes, got %d", ErrInvalidMethodData, name, len(data))
	}
	if !bytes.Equal(data[:4], m.id[:]) {
		return fmt.Errorf("%w: selector mismatch for %s", ErrInvalidMethodData, name)
	}
	return m.Inputs.Unpack(dst, data[4:])
}

// UnpackEmptyMethod validates an argument-free method call (requiring len(data) == 4 and matching selector).
func (a ABI) UnpackEmptyMethod(name string, data []byte) error {
	m, ok := a.Methods[name]
	if !ok {
		return fmt.Errorf("%w: %s", ErrMethodNotFound, name)
	}
	if len(m.Inputs) != 0 {
		return fmt.Errorf("%w: method %s expects %d arguments", ErrInvalidMethodData, name, len(m.Inputs))
	}
	if len(data) != 4 {
		return fmt.Errorf("%w: empty method %s requires 4 bytes, got %d", ErrInvalidMethodData, name, len(data))
	}
	if !bytes.Equal(data[:4], m.id[:]) {
		return fmt.Errorf("%w: selector mismatch for %s", ErrInvalidMethodData, name)
	}
	return nil
}

// UnpackVariable unpacks a contract storage variable (requiring len(data) > 0).
func (a ABI) UnpackVariable(dst any, name string, data []byte) error {
	v, ok := a.Variables[name]
	if !ok {
		return fmt.Errorf("%w: %s", ErrVariableNotFound, name)
	}
	if len(data) == 0 {
		return fmt.Errorf("%w: empty data for variable %s", ErrInvalidVariableData, name)
	}
	if err := v.Inputs.Unpack(dst, data); err != nil {
		return fmt.Errorf("%w: variable %s: %w", ErrInvalidVariableData, name, err)
	}
	return nil
}

// HasTrailingBytes implements Quirk 6 (PL-8 / PR #339): unpacks data[4:] using method's
// inputs, canonically re-packs them, and reports whether len(packed)+4 != len(data).
func HasTrailingBytes(method *Method, data []byte) (bool, error) {
	if method == nil || len(data) < 4 {
		return false, ErrInvalidMethodData
	}
	if !bytes.Equal(data[:4], method.id[:]) {
		return false, ErrInvalidMethodData
	}
	if len(method.Inputs) == 0 {
		return len(data) != 4, nil
	}
	vals, err := method.Inputs.UnpackValues(data[4:])
	if err != nil {
		return false, err
	}
	repacked, err := method.Inputs.Pack(vals...)
	if err != nil {
		return false, err
	}
	return len(repacked)+4 != len(data), nil
}
