package p2p

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/codec/rlp"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
)

// Default P2P network configuration values (spec/08 §1.1).
const (
	DefaultNodeName          = "znn-node"
	DefaultListenHost        = "0.0.0.0"
	DefaultListenPort        = 35995
	DefaultMinPeers          = 8
	DefaultMinConnectedPeers = 16
	DefaultMaxPeers          = 60
	DefaultMaxPendingPeers   = 10
)

// Base P2P protocol constants shared across Legacy DevP2P and Modern libp2p (spec/08 §1.1–§1.3).
const (
	BaseProtocolVersion uint64 = 4
	BaseProtocolLength  uint64 = 16

	HandshakeMsgCode uint64 = 0x00
	DiscMsgCode      uint64 = 0x01
	PingMsgCode      uint64 = 0x02
	PongMsgCode      uint64 = 0x03

	// MaxMsgSize is the post-handshake maximum subprotocol payload size (10 MiB).
	MaxMsgSize uint32 = 10 * 1024 * 1024 // 10,485,760 bytes
)

// Sentinel errors returned by internal/p2p components.
var (
	ErrInvalidNodeID     = errors.New("p2p: invalid node ID")
	ErrMsgTooLarge       = errors.New("p2p: message payload exceeds maximum size")
	ErrServerStopped     = errors.New("p2p: server stopped")
	ErrServerRunning     = errors.New("p2p: server already running")
	ErrInvalidEnode      = errors.New("p2p: invalid enode URL")
	ErrInvalidPrivateKey = errors.New("p2p: invalid network private key")
	ErrPipeClosed        = io.ErrClosedPipe
)

// NodeID is a 64-byte uncompressed secp256k1 public key (BE_32(X) || BE_32(Y))
// uniquely identifying a Zenon network node.
type NodeID [64]byte

// ParseNodeID decodes a 128-character hex string (with optional 0x/0X prefix)
// and validates that (X, Y) lies on secp256k1 with 0 < X, Y < p.
func ParseNodeID(hexStr string) (NodeID, error) {
	var id NodeID
	if len(hexStr) == 130 && (hexStr[0:2] == "0x" || hexStr[0:2] == "0X") {
		hexStr = hexStr[2:]
	}
	if len(hexStr) != 128 {
		return id, fmt.Errorf("%w: expected 128 hex chars, got %d", ErrInvalidNodeID, len(hexStr))
	}
	b, err := hex.DecodeString(hexStr)
	if err != nil {
		return id, fmt.Errorf("%w: %v", ErrInvalidNodeID, err)
	}
	if err := crypto.ValidateNodeID64(b); err != nil {
		return id, fmt.Errorf("%w: %v", ErrInvalidNodeID, err)
	}
	copy(id[:], b)
	return id, nil
}

// NodeIDFromBytes validates a 64-byte secp256k1 public key and returns a NodeID.
func NodeIDFromBytes(b []byte) (NodeID, error) {
	var id NodeID
	if err := crypto.ValidateNodeID64(b); err != nil {
		return id, fmt.Errorf("%w: %v", ErrInvalidNodeID, err)
	}
	copy(id[:], b)
	return id, nil
}

// IsZero reports whether all 64 bytes of id are zero.
func (id NodeID) IsZero() bool {
	return id == (NodeID{})
}

// Hex returns the lowercase 128-character hex encoding of id.
func (id NodeID) Hex() string {
	return hex.EncodeToString(id[:])
}

// String returns the lowercase 128-character hex encoding of id.
func (id NodeID) String() string {
	return id.Hex()
}

// ShortHex returns a compact 16-hex-char prefix for log readability.
func (id NodeID) ShortHex() string {
	return hex.EncodeToString(id[:8])
}

// Uncompressed65 returns the 65-byte uncompressed secp256k1 encoding (0x04 || id).
func (id NodeID) Uncompressed65() [65]byte {
	var out [65]byte
	out[0] = 0x04
	copy(out[1:], id[:])
	return out
}

// Compressed33 validates id on secp256k1 and returns its 33-byte compressed form.
func (id NodeID) Compressed33() ([33]byte, error) {
	pub65 := id.Uncompressed65()
	return crypto.CompressPubkey(pub65[:])
}

// KeccakHash returns the legacy Keccak-256 digest of the 64-byte NodeID, used
// for Discovery v4 Kademlia XOR distance calculations.
func (id NodeID) KeccakHash() [32]byte {
	return crypto.Keccak256(id[:])
}

// MarshalText implements encoding.TextMarshaler.
func (id NodeID) MarshalText() ([]byte, error) {
	return []byte(id.Hex()), nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (id *NodeID) UnmarshalText(text []byte) error {
	parsed, err := ParseNodeID(strings.TrimSpace(string(text)))
	if err != nil {
		return err
	}
	*id = parsed
	return nil
}

// DiscReason identifies why a P2P peer connection was terminated (spec/08 §1.1).
// Wire encoding in discMsg (0x01) is RLP([uint8(reason)]).
// Note: DiscSubprotocolError is 0x0c (12), NOT 0x10.
type DiscReason uint8

const (
	DiscRequested           DiscReason = 0x00
	DiscNetworkError        DiscReason = 0x01
	DiscProtocolError       DiscReason = 0x02
	DiscUselessPeer         DiscReason = 0x03
	DiscTooManyPeers        DiscReason = 0x04
	DiscAlreadyConnected    DiscReason = 0x05
	DiscIncompatibleVersion DiscReason = 0x06
	DiscInvalidIdentity     DiscReason = 0x07
	DiscQuitting            DiscReason = 0x08
	DiscUnexpectedIdentity  DiscReason = 0x09
	DiscSelf                DiscReason = 0x0a
	DiscReadTimeout         DiscReason = 0x0b
	DiscSubprotocolError    DiscReason = 0x0c
)

// String returns the canonical human-readable name for a DiscReason.
func (d DiscReason) String() string {
	switch d {
	case DiscRequested:
		return "disconnect requested"
	case DiscNetworkError:
		return "network error"
	case DiscProtocolError:
		return "breach of protocol"
	case DiscUselessPeer:
		return "useless peer"
	case DiscTooManyPeers:
		return "too many peers"
	case DiscAlreadyConnected:
		return "already connected"
	case DiscIncompatibleVersion:
		return "incompatible p2p protocol version"
	case DiscInvalidIdentity:
		return "invalid node identity"
	case DiscQuitting:
		return "client quitting"
	case DiscUnexpectedIdentity:
		return "unexpected identity"
	case DiscSelf:
		return "connected to self"
	case DiscReadTimeout:
		return "read timeout"
	case DiscSubprotocolError:
		return "subprotocol error"
	default:
		return fmt.Sprintf("unknown disconnect reason %d", uint8(d))
	}
}

// Error implements error so subprotocol handlers can return a DiscReason directly.
func (d DiscReason) Error() string {
	return d.String()
}

// Cap identifies a subprotocol capability advertised in the base P2P handshake.
type Cap struct {
	Name    string
	Version uint
}

// String returns "name/version".
func (c Cap) String() string {
	return fmt.Sprintf("%s/%d", c.Name, c.Version)
}

// Msg is a framed P2P message exchanged over Legacy RLPx or Modern libp2p /znn/eth/1.
type Msg struct {
	Code       uint64
	Size       uint32
	Payload    []byte
	ReceivedAt time.Time
}

// MsgReader reads framed P2P messages from a peer stream.
type MsgReader interface {
	ReadMsg() (Msg, error)
}

// MsgWriter writes framed P2P messages to a peer stream.
type MsgWriter interface {
	WriteMsg(Msg) error
}

// MsgReadWriter combines MsgReader and MsgWriter for a subprotocol session.
type MsgReadWriter interface {
	MsgReader
	MsgWriter
}

// Send writes a framed P2P message with the given code and raw RLP payload.
func Send(w MsgWriter, code uint64, payload []byte) error {
	if uint64(len(payload)) > uint64(MaxMsgSize) {
		return fmt.Errorf("%w: %d > %d", ErrMsgTooLarge, len(payload), MaxMsgSize)
	}
	return w.WriteMsg(Msg{
		Code:    code,
		Size:    uint32(len(payload)),
		Payload: payload,
	})
}

// PeerInfo describes a connected remote peer for stats.networkInfo and diagnostics.
type PeerInfo struct {
	ID         NodeID
	Name       string
	RemoteAddr string
	ListenPort uint16
	Inbound    bool
	Caps       []Cap
}

// Peer represents an active remote P2P connection handed to a subprotocol handler.
type Peer interface {
	ID() NodeID
	Name() string
	RemoteAddr() string
	Inbound() bool
	// Legacy reports whether the peer is connected over legacy DevP2P, the only
	// transport go-zenon up to v0.0.10 speaks.
	Legacy() bool
	Disconnect(reason DiscReason)
}

// Protocol describes a P2P subprotocol (e.g., "eth"/61 with Length 16).
type Protocol struct {
	Name    string
	Version uint
	Length  uint64
	Run     func(peer Peer, rw MsgReadWriter) error
}

// Server is the transport-agnostic P2P server interface implemented by
// LegacyServer, Libp2pServer, and SwitcherServer.
type Server interface {
	Start(ctx context.Context) error
	Stop() error
	SelfID() NodeID
	ListenAddr() string
	Peers() []PeerInfo
	PeerCount() int
	AddPeer(raw string) error
}

// ProtoHandshake is the base P2P handshake payload (msgCode 0x00) shared by
// Legacy DevP2P and Modern libp2p /znn/eth/1:
// RLP([Version, Name, [[CapName, CapVersion], ...], ListenPort, ID[64]]).
type ProtoHandshake struct {
	Version    uint64
	Name       string
	Caps       []Cap
	ListenPort uint64
	ID         NodeID
}

// EncodeProtoHandshake encodes h into canonical RLP.
func EncodeProtoHandshake(h ProtoHandshake) []byte {
	var capsBuf []byte
	for _, c := range h.Caps {
		var entry []byte
		entry = rlp.AppendBytes(entry, []byte(c.Name))
		entry = rlp.AppendUint64(entry, uint64(c.Version))
		capsBuf = rlp.AppendList(capsBuf, entry)
	}

	var body []byte
	body = rlp.AppendUint64(body, h.Version)
	body = rlp.AppendBytes(body, []byte(h.Name))
	body = rlp.AppendList(body, capsBuf)
	body = rlp.AppendUint64(body, h.ListenPort)
	body = rlp.AppendBytes(body, h.ID[:])
	return rlp.AppendList(nil, body)
}

// DecodeProtoHandshake decodes a canonical RLP base handshake message and
// validates that ID is an on-curve 64-byte secp256k1 NodeID.
func DecodeProtoHandshake(raw []byte) (ProtoHandshake, error) {
	var h ProtoHandshake
	list, rest, err := rlp.SplitList(raw)
	if err != nil {
		return h, fmt.Errorf("p2p: handshake outer list: %w", err)
	}
	if len(rest) != 0 {
		return h, fmt.Errorf("p2p: handshake: %w", rlp.ErrTrailingBytes)
	}

	h.Version, list, err = rlp.DecodeUint64(list)
	if err != nil {
		return h, fmt.Errorf("p2p: handshake version: %w", err)
	}

	nameBytes, list, err := rlp.SplitString(list)
	if err != nil {
		return h, fmt.Errorf("p2p: handshake name: %w", err)
	}
	h.Name = string(nameBytes)

	capsList, list, err := rlp.SplitList(list)
	if err != nil {
		return h, fmt.Errorf("p2p: handshake caps: %w", err)
	}
	for len(capsList) > 0 {
		var capItem []byte
		capItem, capsList, err = rlp.SplitList(capsList)
		if err != nil {
			return h, fmt.Errorf("p2p: handshake cap entry: %w", err)
		}
		var capName []byte
		capName, capItem, err = rlp.SplitString(capItem)
		if err != nil {
			return h, fmt.Errorf("p2p: handshake cap name: %w", err)
		}
		var capVer uint64
		capVer, capItem, err = rlp.DecodeUint64(capItem)
		if err != nil {
			return h, fmt.Errorf("p2p: handshake cap version: %w", err)
		}
		if len(capItem) != 0 {
			return h, fmt.Errorf("p2p: handshake cap trailing bytes: %w", rlp.ErrTrailingBytes)
		}
		h.Caps = append(h.Caps, Cap{Name: string(capName), Version: uint(capVer)})
	}

	h.ListenPort, list, err = rlp.DecodeUint64(list)
	if err != nil {
		return h, fmt.Errorf("p2p: handshake listen port: %w", err)
	}

	idBytes, list, err := rlp.SplitString(list)
	if err != nil {
		return h, fmt.Errorf("p2p: handshake node ID: %w", err)
	}
	id, err := NodeIDFromBytes(idBytes)
	if err != nil {
		return h, fmt.Errorf("p2p: handshake node ID: %w", err)
	}
	h.ID = id

	// Allow optional trailing fields for forward compatibility (devp2p RLPx `Rest` pattern),
	// while still verifying each remaining item is valid canonical RLP.
	for len(list) > 0 {
		_, _, list, err = rlp.Split(list)
		if err != nil {
			return h, fmt.Errorf("p2p: handshake extra fields: %w", err)
		}
	}

	return h, nil
}

// EncodeDiscReason encodes a disconnect reason as RLP([uint8(reason)]) for discMsg (0x01).
func EncodeDiscReason(r DiscReason) []byte {
	return rlp.AppendList(nil, rlp.AppendUint64(nil, uint64(r)))
}

// DecodeDiscReason decodes a discMsg (0x01) payload. Accepts canonical RLP list
// [reason] as well as bare uint8 for defensive wire compatibility.
func DecodeDiscReason(raw []byte) (DiscReason, error) {
	if len(raw) == 0 {
		return DiscProtocolError, fmt.Errorf("p2p: empty disc payload")
	}
	kind, content, rest, err := rlp.Split(raw)
	if err != nil {
		return DiscProtocolError, fmt.Errorf("p2p: disc payload: %w", err)
	}
	if len(rest) != 0 {
		return DiscProtocolError, fmt.Errorf("p2p: disc payload: %w", rlp.ErrTrailingBytes)
	}
	var v uint64
	if kind == rlp.KindList {
		if len(content) == 0 {
			return DiscRequested, nil
		}
		v, _, err = rlp.DecodeUint64(content)
		if err != nil {
			return DiscProtocolError, fmt.Errorf("p2p: disc reason: %w", err)
		}
	} else {
		v, _, err = rlp.DecodeUint64(raw)
		if err != nil {
			return DiscProtocolError, fmt.Errorf("p2p: disc reason: %w", err)
		}
	}
	if v > 0xff {
		return DiscProtocolError, fmt.Errorf("p2p: disc reason out of uint8 range: %d", v)
	}
	return DiscReason(v), nil
}

// EmptyListRLP is the canonical RLP encoding of an empty list (0xc0), used for
// ping (0x02) and pong (0x03) control messages.
var EmptyListRLP = []byte{0xc0}
