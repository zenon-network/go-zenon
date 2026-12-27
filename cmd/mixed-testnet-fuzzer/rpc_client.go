package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/rpc"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/wallet"
)

const OneCoin uint64 = 100_000_000

func Coins(n uint64) common.Uint256 {
	v, _ := common.FromUint64(n).Mul(common.FromUint64(OneCoin))
	return v
}

func ZNN() types.ZenonTokenStandard { return types.ZnnTokenStandard }
func QSR() types.ZenonTokenStandard { return types.QsrTokenStandard }

type RPCErrorObj struct {
	Code    int64  `json:"code"`
	Message string `json:"message"`
}

func (e *RPCErrorObj) Error() string {
	return fmt.Sprintf("RPC error %d: %s", e.Code, e.Message)
}

type RPCMomentum struct {
	Version         uint64            `json:"version"`
	ChainIdentifier uint64            `json:"chainIdentifier"`
	Hash            string            `json:"hash"`
	PreviousHash    string            `json:"previousHash"`
	Height          uint64            `json:"height"`
	Timestamp       int64             `json:"timestamp"`
	Data            *string           `json:"data,omitempty"`
	Content         []json.RawMessage `json:"content"`
	ChangesHash     string            `json:"changesHash"`
	PublicKey       *string           `json:"publicKey,omitempty"`
	Signature       *string           `json:"signature,omitempty"`
	Producer        string            `json:"producer"`
	NextFusionPrice *uint64           `json:"nextFusionPrice,omitempty"`
	NextWorkPrice   *uint64           `json:"nextWorkPrice,omitempty"`
}

func (m RPCMomentum) Equal(o RPCMomentum) bool {
	if m.Version != o.Version ||
		m.ChainIdentifier != o.ChainIdentifier ||
		m.Hash != o.Hash ||
		m.PreviousHash != o.PreviousHash ||
		m.Height != o.Height ||
		m.Timestamp != o.Timestamp ||
		m.ChangesHash != o.ChangesHash ||
		m.Producer != o.Producer {
		return false
	}
	if !optStrEq(m.Data, o.Data) || !optStrEq(m.PublicKey, o.PublicKey) || !optStrEq(m.Signature, o.Signature) {
		return false
	}
	if optU64(m.NextFusionPrice) != optU64(o.NextFusionPrice) || optU64(m.NextWorkPrice) != optU64(o.NextWorkPrice) {
		return false
	}
	if len(m.Content) != len(o.Content) {
		return false
	}
	for i := range m.Content {
		if !jsonEqualBytes(m.Content[i], o.Content[i]) {
			return false
		}
	}
	return true
}

func optStrEq(a, b *string) bool {
	sa, sb := "", ""
	if a != nil {
		sa = *a
	}
	if b != nil {
		sb = *b
	}
	return sa == sb
}

func optU64(p *uint64) uint64 {
	if p == nil {
		return 0
	}
	return *p
}

func jsonEqualBytes(a, b []byte) bool {
	var va, vb any
	if err := json.Unmarshal(a, &va); err != nil {
		return bytes.Equal(a, b)
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		return bytes.Equal(a, b)
	}
	na, _ := json.Marshal(va)
	nb, _ := json.Marshal(vb)
	return bytes.Equal(na, nb)
}

type RPCNetworkInfo struct {
	NumPeers int               `json:"numPeers"`
	Peers    []json.RawMessage `json:"peers"`
}

type RPCPlasmaInfo struct {
	CurrentPlasma uint64          `json:"currentPlasma"`
	MaxPlasma     uint64          `json:"maxPlasma"`
	QsrAmount     json.RawMessage `json:"qsrAmount"`
}

type RPCPowResponse struct {
	AvailablePlasma     uint64 `json:"availablePlasma"`
	BasePlasma          uint64 `json:"basePlasma"`
	RequiredDifficulty  uint64 `json:"requiredDifficulty"`
	RequiredFusedPlasma uint64 `json:"requiredFusedPlasma"`
}

type RPCClient struct {
	Name    string
	HTTPURL string
	WSAddr  string
	http    *http.Client
	nextID  *atomic.Uint64
}

func NewRPCClient(name string, httpPort, wsPort uint16) *RPCClient {
	return &RPCClient{
		Name:    name,
		HTTPURL: fmt.Sprintf("http://127.0.0.1:%d", httpPort),
		WSAddr:  fmt.Sprintf("127.0.0.1:%d", wsPort),
		http: &http.Client{
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				MaxIdleConnsPerHost: 32,
			},
		},
		nextID: &atomic.Uint64{},
	}
}

func (c *RPCClient) CallRaw(method string, params any) (json.RawMessage, *RPCErrorObj, error) {
	if params == nil {
		params = []any{}
	}
	id := c.nextID.Add(1)
	reqObj := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}
	reqBody, err := json.Marshal(reqObj)
	if err != nil {
		return nil, nil, err
	}
	resp, err := c.http.Post(c.HTTPURL, "application/json", bytes.NewReader(reqBody))
	if err != nil {
		return nil, nil, fmt.Errorf("%s HTTP POST %s: %w", c.Name, method, err)
	}
	defer resp.Body.Close()
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("%s read body %s: %w", c.Name, method, err)
	}

	var env struct {
		ID     *uint64         `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *RPCErrorObj    `json:"error"`
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if jErr := json.Unmarshal(bodyBytes, &env); jErr == nil && env.Error != nil {
			return nil, env.Error, nil
		}
		return nil, nil, fmt.Errorf("%s HTTP %d for %s: %s", c.Name, resp.StatusCode, method, string(bodyBytes))
	}
	if err := json.Unmarshal(bodyBytes, &env); err != nil {
		return nil, nil, fmt.Errorf("%s invalid JSON for %s: %s", c.Name, method, string(bodyBytes))
	}
	if env.Error != nil {
		return nil, env.Error, nil
	}
	if env.ID == nil || *env.ID != id {
		return nil, nil, fmt.Errorf("%s JSON-RPC id mismatch for %s: want %d got %v", c.Name, method, id, env.ID)
	}
	if len(env.Result) == 0 {
		return nil, nil, fmt.Errorf("%s missing result for %s: %s", c.Name, method, string(bodyBytes))
	}
	return env.Result, nil, nil
}

func (c *RPCClient) PostRawBody(rawBody string) (int, string, error) {
	resp, err := c.http.Post(c.HTTPURL, "application/json", strings.NewReader(rawBody))
	if err != nil {
		return 0, "", fmt.Errorf("%s raw POST: %w", c.Name, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), nil
}

func (c *RPCClient) Call(method string, params any, dst any) error {
	raw, rpcErr, err := c.CallRaw(method, params)
	if err != nil {
		return err
	}
	if rpcErr != nil {
		return fmt.Errorf("%s %s failed: %s", c.Name, method, rpcErr.Error())
	}
	if dst == nil {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("%s decode %s (%s): %w", c.Name, method, string(raw), err)
	}
	return nil
}

func (c *RPCClient) FrontierMomentum() (RPCMomentum, error) {
	var m RPCMomentum
	err := c.Call("ledger.getFrontierMomentum", []any{}, &m)
	return m, err
}

func (c *RPCClient) MomentumsByHeight(height, count uint64) ([]RPCMomentum, error) {
	var resp struct {
		List []RPCMomentum `json:"list"`
	}
	err := c.Call("ledger.getMomentumsByHeight", []any{height, count}, &resp)
	return resp.List, err
}

func (c *RPCClient) MomentumAt(height uint64) (RPCMomentum, error) {
	list, err := c.MomentumsByHeight(height, 1)
	if err != nil {
		return RPCMomentum{}, err
	}
	if len(list) == 0 {
		return RPCMomentum{}, fmt.Errorf("%s missing momentum at height %d", c.Name, height)
	}
	return list[0], nil
}

func (c *RPCClient) NetworkInfo() (RPCNetworkInfo, error) {
	var ni RPCNetworkInfo
	err := c.Call("stats.networkInfo", []any{}, &ni)
	return ni, err
}

func (c *RPCClient) AccountInfo(addr types.Address) (map[string]any, error) {
	var m map[string]any
	err := c.Call("ledger.getAccountInfoByAddress", []any{addr.String()}, &m)
	return m, err
}

func (c *RPCClient) FrontierAccountBlock(addr types.Address) (map[string]any, error) {
	raw, rpcErr, err := c.CallRaw("ledger.getFrontierAccountBlock", []any{addr.String()})
	if err != nil {
		return nil, err
	}
	if rpcErr != nil {
		return nil, fmt.Errorf("%s getFrontierAccountBlock: %s", c.Name, rpcErr.Error())
	}
	if string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func (c *RPCClient) UnconfirmedBlocks(addr types.Address) ([]map[string]any, error) {
	var resp struct {
		List []map[string]any `json:"list"`
	}
	err := c.Call("ledger.getUnconfirmedBlocksByAddress", []any{addr.String(), 0, 500}, &resp)
	return resp.List, err
}

func (c *RPCClient) UnreceivedBlocks(addr types.Address) ([]map[string]any, error) {
	var resp struct {
		List []map[string]any `json:"list"`
	}
	err := c.Call("ledger.getUnreceivedBlocksByAddress", []any{addr.String(), 0, 50}, &resp)
	return resp.List, err
}

func (c *RPCClient) BlockByHash(h types.Hash) (map[string]any, error) {
	raw, rpcErr, err := c.CallRaw("ledger.getAccountBlockByHash", []any{h.String()})
	if err != nil {
		return nil, err
	}
	if rpcErr != nil {
		return nil, fmt.Errorf("%s getAccountBlockByHash: %s", c.Name, rpcErr.Error())
	}
	if string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func (c *RPCClient) PlasmaInfo(addr types.Address) (RPCPlasmaInfo, error) {
	var pi RPCPlasmaInfo
	err := c.Call("embedded.plasma.get", []any{addr.String()}, &pi)
	return pi, err
}

func (c *RPCClient) RequiredPoW(addr types.Address, blockType uint64, toAddr types.Address, data []byte) (RPCPowResponse, error) {
	param := map[string]any{
		"address":   addr.String(),
		"blockType": blockType,
		"data":      base64.StdEncoding.EncodeToString(data),
	}
	if blockType == nom.BlockTypeUserSend {
		param["toAddress"] = toAddr.String()
	}
	var out RPCPowResponse
	err := c.Call("embedded.plasma.getRequiredPoWForAccountBlock", []any{param}, &out)
	return out, err
}

func (c *RPCClient) Sporks() ([]map[string]any, error) {
	var resp struct {
		List []map[string]any `json:"list"`
	}
	err := c.Call("embedded.spork.getAll", []any{0, 100}, &resp)
	return resp.List, err
}

func (c *RPCClient) PublishBlock(blk *nom.AccountBlock) (*RPCErrorObj, error) {
	raw, err := json.Marshal(blk)
	if err != nil {
		return nil, err
	}
	return c.PublishRawJSON(json.RawMessage(raw))
}

func (c *RPCClient) PublishRawJSON(wire json.RawMessage) (*RPCErrorObj, error) {
	_, rpcErr, err := c.CallRaw("ledger.publishRawTransaction", []any{wire})
	return rpcErr, err
}

func (c *RPCClient) WaitConfirmed(h types.Hash, timeout time.Duration) (uint64, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if blk, err := c.BlockByHash(h); err == nil && blk != nil {
			if cd, ok := blk["confirmationDetail"].(map[string]any); ok {
				if mh, ok := cd["momentumHeight"].(float64); ok && mh > 0 {
					return uint64(mh), nil
				}
			}
		}
		time.Sleep(400 * time.Millisecond)
	}
	return 0, fmt.Errorf("%s: block %s not confirmed within %s", c.Name, h, timeout)
}

func (c *RPCClient) WaitHeight(target uint64, timeout time.Duration) (RPCMomentum, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fm, err := c.FrontierMomentum(); err == nil && fm.Height >= target {
			return fm, nil
		}
		time.Sleep(400 * time.Millisecond)
	}
	cur := uint64(0)
	if fm, err := c.FrontierMomentum(); err == nil {
		cur = fm.Height
	}
	return RPCMomentum{}, fmt.Errorf("%s: did not reach height %d within %s (stuck at %d)", c.Name, target, timeout, cur)
}

// SubscribeMomentums opens a pure-stdlib RFC 6455 WebSocket to c.WSAddr, subscribes to
// `ledger.subscribe ["momentums"]`, and collects momentum hashes until `minCount` or `timeout`.
func (c *RPCClient) SubscribeMomentums(minCount int, timeout time.Duration) ([]string, error) {
	conn, err := net.DialTimeout("tcp", c.WSAddr, 5*time.Second)
	if err != nil {
		return nil, fmt.Errorf("ws dial %s: %w", c.WSAddr, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))

	var keyBytes [16]byte
	_, _ = rand.Read(keyBytes[:])
	wsKey := base64.StdEncoding.EncodeToString(keyBytes[:])
	if _, err := conn.Write([]byte(wsUpgradeRequest(c.WSAddr, wsKey))); err != nil {
		return nil, err
	}
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		return nil, fmt.Errorf("ws handshake failed: %q err=%v", statusLine, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}

	subMsg := `{"jsonrpc":"2.0","id":1,"method":"ledger.subscribe","params":["momentums"]}`
	if err := wsWriteFrame(conn, 0x1, []byte(subMsg)); err != nil {
		return nil, err
	}

	var hashes []string
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) && len(hashes) < minCount {
		payload, err := wsReadMessage(conn, br)
		if err != nil {
			if len(hashes) > 0 && !errors.Is(err, errWSProtocolError) && !errors.Is(err, errWSFrameTooBig) {
				break
			}
			return hashes, err
		}
		var msg struct {
			Params struct {
				Result []struct {
					Hash string `json:"hash"`
				} `json:"result"`
			} `json:"params"`
		}
		if json.Unmarshal(payload, &msg) == nil {
			for _, m := range msg.Params.Result {
				if m.Hash != "" {
					hashes = append(hashes, m.Hash)
				}
			}
		}
	}
	return hashes, nil
}

// wsUpgradeRequest is the RFC 6455 opening handshake the fuzzer sends. It
// carries no Origin header: generated configs leave WSOrigins empty, which every
// implementation treats as "admit clients that send no Origin" (LUP-132, #5).
func wsUpgradeRequest(hostPort, key string) string {
	return fmt.Sprintf("GET / HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", hostPort, key)
}

func wsWriteFrame(w io.Writer, opcode byte, payload []byte) error {
	var hdr []byte
	hdr = append(hdr, 0x80|(opcode&0x0F))
	n := len(payload)
	switch {
	case n < 126:
		hdr = append(hdr, 0x80|byte(n))
	case n < 65536:
		hdr = append(hdr, 0x80|126)
		var b [2]byte
		binary.BigEndian.PutUint16(b[:], uint16(n))
		hdr = append(hdr, b[:]...)
	default:
		hdr = append(hdr, 0x80|127)
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(n))
		hdr = append(hdr, b[:]...)
	}
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	hdr = append(hdr, mask[:]...)
	masked := make([]byte, n)
	for i := 0; i < n; i++ {
		masked[i] = payload[i] ^ mask[i&3]
	}
	if _, err := w.Write(hdr); err != nil {
		return err
	}
	_, err := w.Write(masked)
	return err
}

const (
	wsMaxMessageSize    uint64 = rpc.MaxWSFrameSize // 15 MiB, matching internal/rpc
	wsMaxControlPayload uint64 = 125                // RFC 6455 §5.5
	wsReadChunkBytes    uint64 = 32 * 1024          // incremental read buffer cap
)

var (
	errWSFrameTooBig   = errors.New("ws: frame or message exceeds max size")
	errWSProtocolError = errors.New("ws: protocol violation")
)

func wsReadMessage(conn io.Writer, br *bufio.Reader) ([]byte, error) {
	return wsReadMessageWithLimit(conn, br, wsMaxMessageSize)
}

func wsReadMessageWithLimit(conn io.Writer, br *bufio.Reader, maxSize uint64) ([]byte, error) {
	var (
		out        bytes.Buffer
		inFragment bool
		chunk      []byte
	)
	for {
		var h [2]byte
		if _, err := io.ReadFull(br, h[:]); err != nil {
			if inFragment && errors.Is(err, io.EOF) {
				return nil, io.ErrUnexpectedEOF
			}
			return nil, err
		}
		fin := (h[0] & 0x80) != 0
		rsv := h[0] & 0x70
		opcode := h[0] & 0x0F
		masked := (h[1] & 0x80) != 0
		if rsv != 0 {
			return nil, fmt.Errorf("%w: non-zero RSV bits 0x%x", errWSProtocolError, rsv)
		}
		// RFC 6455 §5.1: server-to-client frames MUST NOT be masked.
		if masked {
			return nil, fmt.Errorf("%w: masked frame from server", errWSProtocolError)
		}
		length := uint64(h[1] & 0x7F)
		if length == 126 {
			var b [2]byte
			if _, err := io.ReadFull(br, b[:]); err != nil {
				if errors.Is(err, io.EOF) {
					return nil, io.ErrUnexpectedEOF
				}
				return nil, err
			}
			length = uint64(binary.BigEndian.Uint16(b[:]))
		} else if length == 127 {
			var b [8]byte
			if _, err := io.ReadFull(br, b[:]); err != nil {
				if errors.Is(err, io.EOF) {
					return nil, io.ErrUnexpectedEOF
				}
				return nil, err
			}
			// RFC 6455 §5.2: the most significant bit of a 64-bit length MUST be 0.
			if b[0]&0x80 != 0 {
				return nil, fmt.Errorf("%w: 64-bit payload length MSB set", errWSProtocolError)
			}
			length = binary.BigEndian.Uint64(b[:])
		}

		isControl := opcode >= 0x8
		if isControl {
			switch opcode {
			case 0x8, 0x9, 0xA:
			default:
				return nil, fmt.Errorf("%w: unsupported control opcode 0x%x", errWSProtocolError, opcode)
			}
			if !fin || length > wsMaxControlPayload {
				return nil, fmt.Errorf("%w: invalid control frame (opcode=0x%x fin=%v len=%d)", errWSProtocolError, opcode, fin, length)
			}
		} else {
			switch opcode {
			case 0x1, 0x2:
				if inFragment {
					return nil, fmt.Errorf("%w: unexpected data frame opcode 0x%x during fragmented message", errWSProtocolError, opcode)
				}
			case 0x0:
				if !inFragment {
					return nil, fmt.Errorf("%w: unexpected continuation frame without initial data frame", errWSProtocolError)
				}
			default:
				return nil, fmt.Errorf("%w: unsupported data opcode 0x%x", errWSProtocolError, opcode)
			}
			if length > maxSize || length > maxSize-uint64(out.Len()) {
				return nil, fmt.Errorf("%w: payload length %d (accumulated %d, limit %d)", errWSFrameTooBig, length, out.Len(), maxSize)
			}
		}

		if isControl {
			var ctrl [wsMaxControlPayload]byte
			buf := ctrl[:length]
			if length > 0 {
				if _, err := io.ReadFull(br, buf); err != nil {
					if errors.Is(err, io.EOF) {
						return nil, io.ErrUnexpectedEOF
					}
					return nil, err
				}
			}
			switch opcode {
			case 0x9: // ping
				if conn != nil {
					_ = wsWriteFrame(conn, 0xA, buf)
				}
			case 0xA: // pong
			case 0x8: // close
				return nil, io.EOF
			}
			continue
		}

		// Read data payloads incrementally so a malformed or truncated wire header
		// never pre-allocates up to maxSize before the bytes arrive.
		if length > 0 {
			wantChunk := int(min(length, wsReadChunkBytes))
			if len(chunk) < wantChunk {
				chunk = make([]byte, wantChunk)
			}
			var readSoFar uint64
			for readSoFar < length {
				step := min(length-readSoFar, uint64(len(chunk)))
				buf := chunk[:step]
				if _, err := io.ReadFull(br, buf); err != nil {
					if errors.Is(err, io.EOF) {
						return nil, io.ErrUnexpectedEOF
					}
					return nil, err
				}
				out.Write(buf)
				readSoFar += step
			}
		}
		if fin {
			return out.Bytes(), nil
		}
		inFragment = true
	}
}

type TestAccount struct {
	Label   string
	KeyPair *wallet.KeyPair
	Address types.Address
	ChainID uint64
}

func NewTestAccount(label string, kp *wallet.KeyPair, chainID uint64) TestAccount {
	return TestAccount{
		Label:   label,
		KeyPair: kp,
		Address: kp.Address,
		ChainID: chainID,
	}
}

type BlockMutator struct {
	BeforeHash      func(*nom.AccountBlock)
	AfterSign       func(*nom.AccountBlock)
	SkipPoW         bool
	DifficultyDelta *int64
	ForcePoW        bool
}

func (a TestAccount) NextChainTip(rpc *RPCClient) (uint64, types.Hash, error) {
	if unc, err := rpc.UnconfirmedBlocks(a.Address); err == nil && len(unc) > 0 {
		var bestH uint64
		var bestHash string
		for _, b := range unc {
			h := uint64(0)
			if hf, ok := b["height"].(float64); ok {
				h = uint64(hf)
			}
			if h > bestH {
				bestH = h
				if hs, ok := b["hash"].(string); ok {
					bestHash = hs
				}
			}
		}
		if bestH > 0 && bestHash != "" {
			ph, err := types.ParseHash(bestHash)
			if err == nil {
				return bestH + 1, ph, nil
			}
		}
	}
	if front, err := rpc.FrontierAccountBlock(a.Address); err == nil && front != nil {
		h := uint64(0)
		if hf, ok := front["height"].(float64); ok {
			h = uint64(hf)
		}
		if hs, ok := front["hash"].(string); ok && h > 0 && hs != "" {
			ph, err := types.ParseHash(hs)
			if err == nil {
				return h + 1, ph, nil
			}
		}
	}
	return 1, types.ZeroHash, nil
}

func (a TestAccount) BuildBlock(
	rpc *RPCClient,
	blockType uint64,
	toAddr types.Address,
	zts types.ZenonTokenStandard,
	amount common.Uint256,
	data []byte,
	fromBlockHash types.Hash,
	mut *BlockMutator,
) (*nom.AccountBlock, error) {
	height, prevHash, err := a.NextChainTip(rpc)
	if err != nil {
		return nil, err
	}
	fm, err := rpc.FrontierMomentum()
	if err != nil {
		return nil, err
	}
	fmHash, err := types.ParseHash(fm.Hash)
	if err != nil {
		return nil, err
	}

	pubCopy := make([]byte, len(a.KeyPair.Public))
	copy(pubCopy, a.KeyPair.Public)
	dataCopy := make([]byte, len(data))
	copy(dataCopy, data)

	blk := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      a.ChainID,
		BlockType:            blockType,
		Address:              a.Address,
		ToAddress:            toAddr,
		Amount:               amount,
		TokenStandard:        zts,
		FromBlockHash:        fromBlockHash,
		Height:               height,
		PreviousHash:         prevHash,
		MomentumAcknowledged: types.HashHeight{Hash: fmHash, Height: fm.Height},
		Data:                 dataCopy,
		PublicKey:            pubCopy,
	}

	skipPoW := false
	forcePoW := false
	var diffDelta *int64
	if mut != nil {
		skipPoW = mut.SkipPoW
		forcePoW = mut.ForcePoW
		diffDelta = mut.DifficultyDelta
		if mut.BeforeHash != nil {
			mut.BeforeHash(blk)
		}
	}

	req, reqErr := rpc.RequiredPoW(blk.Address, blk.BlockType, blk.ToAddress, blk.Data)
	if reqErr == nil {
		if req.RequiredDifficulty == 0 && !forcePoW {
			if req.RequiredFusedPlasma > 0 {
				blk.FusedPlasma = req.RequiredFusedPlasma
			} else {
				blk.FusedPlasma = req.BasePlasma
			}
		} else {
			if forcePoW {
				blk.FusedPlasma = 0
			} else {
				blk.FusedPlasma = req.AvailablePlasma
			}
			diff := req.RequiredDifficulty
			if forcePoW && diff == 0 {
				bp := req.BasePlasma
				if bp < 21_000 {
					bp = 21_000
				}
				diff = bp * 1500
			}
			if diffDelta != nil {
				if *diffDelta < 0 {
					d := uint64(-*diffDelta)
					if diff > d {
						diff -= d
					} else {
						diff = 0
					}
				} else {
					diff += uint64(*diffDelta)
				}
			}
			if !skipPoW && diff > 0 {
				nonce, mErr := pow.MinePoWNonce(context.Background(), blk.Address, blk.PreviousHash, diff)
				if mErr != nil {
					return nil, fmt.Errorf("mine PoW (diff=%d): %w", diff, mErr)
				}
				blk.Difficulty = diff
				blk.Nonce = nonce
			}
		}
	} else if !skipPoW {
		// Node refused to price intentionally malformed block; set sensible fusedPlasma
		// so publish hits the verifier/embedded rule being tested.
		blk.FusedPlasma = 21_000 + uint64(len(blk.Data))*68
	}

	blk.Hash = blk.ComputeHash()
	sig, err := a.KeyPair.Sign(blk.Hash[:])
	if err != nil {
		return nil, err
	}
	blk.Signature = sig[:]

	if mut != nil && mut.AfterSign != nil {
		mut.AfterSign(blk)
	}
	return blk, nil
}

func (a TestAccount) Send(rpc *RPCClient, to types.Address, zts types.ZenonTokenStandard, amount common.Uint256, data []byte) (*nom.AccountBlock, error) {
	blk, err := a.BuildBlock(rpc, nom.BlockTypeUserSend, to, zts, amount, data, types.ZeroHash, nil)
	if err != nil {
		return nil, err
	}
	rpcErr, err := rpc.PublishBlock(blk)
	if err != nil {
		return nil, err
	}
	if rpcErr != nil {
		return nil, fmt.Errorf("%s send from %s to %s failed: %s", rpc.Name, a.Label, to, rpcErr.Error())
	}
	return blk, nil
}

func (a TestAccount) SendAndConfirm(rpc *RPCClient, to types.Address, zts types.ZenonTokenStandard, amount common.Uint256, data []byte, timeout time.Duration) (*nom.AccountBlock, uint64, error) {
	blk, err := a.Send(rpc, to, zts, amount, data)
	if err != nil {
		return nil, 0, err
	}
	h, err := rpc.WaitConfirmed(blk.Hash, timeout)
	return blk, h, err
}

func (a TestAccount) SendAndConfirmBoth(rpc, peer *RPCClient, to types.Address, zts types.ZenonTokenStandard, amount common.Uint256, data []byte, timeout time.Duration) (*nom.AccountBlock, uint64, error) {
	blk, h, err := a.SendAndConfirm(rpc, to, zts, amount, data, timeout)
	if err != nil {
		return nil, 0, err
	}
	if _, err := peer.WaitConfirmed(blk.Hash, timeout); err != nil {
		return nil, 0, err
	}
	return blk, h, nil
}

func (a TestAccount) Receive(rpc *RPCClient, fromHash types.Hash, mut *BlockMutator) (*nom.AccountBlock, error) {
	blk, err := a.BuildBlock(rpc, nom.BlockTypeUserReceive, types.ZeroAddress, types.ZeroTokenStandard, common.ZeroUint256(), nil, fromHash, mut)
	if err != nil {
		return nil, err
	}
	rpcErr, err := rpc.PublishBlock(blk)
	if err != nil {
		return nil, err
	}
	if rpcErr != nil {
		return nil, fmt.Errorf("%s receive %s by %s failed: %s", rpc.Name, fromHash, a.Label, rpcErr.Error())
	}
	return blk, nil
}

func (a TestAccount) ReceiveAllBoth(rpc, peer *RPCClient, timeout time.Duration) (int, error) {
	unrec, err := rpc.UnreceivedBlocks(a.Address)
	if err != nil {
		return 0, err
	}
	var hashes []types.Hash
	for _, item := range unrec {
		hs, ok := item["hash"].(string)
		if !ok || hs == "" {
			continue
		}
		h, err := types.ParseHash(hs)
		if err != nil {
			continue
		}
		recv, err := a.Receive(rpc, h, nil)
		if err != nil {
			return len(hashes), err
		}
		hashes = append(hashes, recv.Hash)
	}
	for _, h := range hashes {
		if _, err := rpc.WaitConfirmed(h, timeout); err != nil {
			return len(hashes), err
		}
		if _, err := peer.WaitConfirmed(h, timeout); err != nil {
			return len(hashes), err
		}
	}
	return len(hashes), nil
}

type DiffPublishResult struct {
	RefErr error
	V1Err  error
}

func (d DiffPublishResult) BothRejected() bool { return d.RefErr != nil && d.V1Err != nil }
func (d DiffPublishResult) BothAccepted() bool { return d.RefErr == nil && d.V1Err == nil }
func (d DiffPublishResult) Diverged() bool     { return (d.RefErr == nil) != (d.V1Err == nil) }

func PublishDifferential(refRPC, v1RPC *RPCClient, blk *nom.AccountBlock) (DiffPublishResult, error) {
	raw, err := json.Marshal(blk)
	if err != nil {
		return DiffPublishResult{}, err
	}
	return PublishDifferentialJSON(refRPC, v1RPC, json.RawMessage(raw))
}

func PublishDifferentialJSON(refRPC, v1RPC *RPCClient, wire json.RawMessage) (DiffPublishResult, error) {
	var (
		wg               sync.WaitGroup
		refRPCErr        *RPCErrorObj
		v1RPCErr         *RPCErrorObj
		refNetErr, v1Net error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		refRPCErr, refNetErr = refRPC.PublishRawJSON(wire)
	}()
	go func() {
		defer wg.Done()
		v1RPCErr, v1Net = v1RPC.PublishRawJSON(wire)
	}()
	wg.Wait()
	if refNetErr != nil {
		return DiffPublishResult{}, refNetErr
	}
	if v1Net != nil {
		return DiffPublishResult{}, v1Net
	}
	var res DiffPublishResult
	if refRPCErr != nil {
		res.RefErr = errors.New(refRPCErr.Error())
	}
	if v1RPCErr != nil {
		res.V1Err = errors.New(v1RPCErr.Error())
	}
	return res, nil
}
