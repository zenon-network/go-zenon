// Command plasma-setvars queries or updates on-chain Dynamic Plasma controller
// variables via Plasma.SetVariables (0x15db3894) over HTTP(S) or WebSocket
// (WS/WSS) JSON-RPC 2.0, then verifies the updated values via
// embedded.plasma.getVariables.
//
// Built-in profiles:
//   - stress  (default): 25,200,000 maxBase (120 TPS cap), 10,500,000 fusedTarget (50 TPS), 1,050,000 powTarget (5 TPS), 10%, denom 20
//   - flat:              25,200,000 maxBase (120 TPS cap), 21,000,000 fusedTarget (100 TPS), 1,050,000 powTarget (5 TPS), 10%, denom 20
//   - default:            4,200,000 maxBase (20 TPS cap),   1,050,000 fusedTarget (5 TPS),   1,050,000 powTarget (5 TPS), 10%, denom 20
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/wallet"
)

const (
	defaultRPCURL       = "https://testnet.zenon.info:35997"
	defaultPasswordEnv  = "ZNN_KEYFILE_PASSWORD"
	defaultHeadroom     = uint64(2)
	defaultTimeout      = 90 * time.Second
	defaultPollInterval = 1 * time.Second
)

// Profiles maps named throughput profiles to validated pow.PlasmaVariables.
var Profiles = func() map[string]pow.PlasmaVariables {
	m := make(map[string]pow.PlasmaVariables, 4)
	for _, name := range []string{
		pow.PlasmaProfileStress,
		pow.PlasmaProfileFlat,
		pow.PlasmaProfileHigh,
		pow.PlasmaProfileDefault,
	} {
		if v, ok := pow.PlasmaVariablesForProfile(name); ok {
			m[name] = v
		}
	}
	return m
}()

type cliOptions struct {
	rpcURL         string
	profile        string
	maxBase        uint64
	maxBaseSet     bool
	fusedTarget    uint64
	fusedTargetSet bool
	powTarget      uint64
	powTargetSet   bool
	maxPct         uint64
	maxPctSet      bool
	denom          uint64
	denomSet       bool
	expectedChain  uint64
	keyFile        string
	passwordEnv    string
	passwordFile   string
	mnemonicEnv    string
	mnemonicFile   string
	accountIndex   uint
	plasmaHeadroom uint64
	getOnly        bool
	dryRun         bool
	waitConfirm    bool
	timeout        time.Duration
	pollInterval   time.Duration
}

type rpcError struct {
	Code    int64  `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string {
	return fmt.Sprintf("RPC error %d: %s", e.Code, e.Message)
}

type rpcClient struct {
	rawURL string
	parsed *url.URL
	http   *http.Client
	nextID atomic.Uint64
}

func sanitizeURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	cp := *u
	cp.User = nil
	return cp.String()
}

func (c *rpcClient) displayURL() string {
	if c == nil {
		return ""
	}
	return sanitizeURL(c.parsed)
}

func newRPCClient(rawURL string, timeout time.Duration) (*rpcClient, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			ue.URL = "<redacted>"
		}
		return nil, fmt.Errorf("parse --rpc URL: %w", err)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "ws", "wss":
	default:
		return nil, fmt.Errorf("unsupported --rpc scheme %q (want http, https, ws, or wss)", u.Scheme)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("missing host in --rpc URL %q", sanitizeURL(u))
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &rpcClient{
		rawURL: rawURL,
		parsed: u,
		http:   &http.Client{Timeout: timeout},
	}, nil
}

func (c *rpcClient) Call(ctx context.Context, method string, params any, out any) error {
	return c.call(ctx, method, params, out, false)
}

func (c *rpcClient) CallAllowNull(ctx context.Context, method string, params any, out any) error {
	return c.call(ctx, method, params, out, true)
}

func (c *rpcClient) call(ctx context.Context, method string, params any, out any, allowNull bool) error {
	if params == nil {
		params = []any{}
	}
	id := c.nextID.Add(1)
	reqBody, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return err
	}

	var respBody []byte
	switch strings.ToLower(c.parsed.Scheme) {
	case "http", "https":
		respBody, err = c.callHTTP(ctx, reqBody)
	case "ws", "wss":
		respBody, err = c.callWS(ctx, reqBody)
	default:
		return fmt.Errorf("unsupported scheme %q", c.parsed.Scheme)
	}
	if err != nil {
		return err
	}

	var env struct {
		ID     json.RawMessage `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *rpcError       `json:"error"`
	}
	if err := json.Unmarshal(respBody, &env); err != nil {
		return fmt.Errorf("%s: decode JSON-RPC response: %w (raw=%q)", method, err, truncateStr(string(respBody), 200))
	}
	trimmedID := bytes.TrimSpace(env.ID)
	if len(trimmedID) == 0 || bytes.Equal(trimmedID, []byte("null")) {
		return fmt.Errorf("%s: missing JSON-RPC response id (want %d)", method, id)
	}
	var respID uint64
	if err := json.Unmarshal(trimmedID, &respID); err != nil || respID != id {
		return fmt.Errorf("%s: JSON-RPC response id mismatch: got %s, want %d", method, string(trimmedID), id)
	}
	if env.Error != nil {
		return fmt.Errorf("%s: %w", method, env.Error)
	}
	if out != nil {
		trimmedRes := bytes.TrimSpace(env.Result)
		if len(trimmedRes) == 0 || bytes.Equal(trimmedRes, []byte("null")) {
			if allowNull {
				return nil
			}
			return fmt.Errorf("%s: empty or null JSON-RPC result", method)
		}
		if err := json.Unmarshal(trimmedRes, out); err != nil {
			return fmt.Errorf("%s: unmarshal result: %w", method, err)
		}
	}
	return nil
}

func (c *rpcClient) callHTTP(ctx context.Context, reqBody []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.rawURL, bytes.NewReader(reqBody))
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			ue.URL = c.displayURL()
		}
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			ue.URL = c.displayURL()
		}
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d from %s: %s", resp.StatusCode, c.displayURL(), truncateStr(string(body), 200))
	}
	return body, nil
}

const wsAcceptGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

func expectedWSAccept(wsKey string) string {
	sum := sha1.Sum([]byte(wsKey + wsAcceptGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func headerContainsToken(h http.Header, key, want string) bool {
	for _, v := range h.Values(key) {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), want) {
				return true
			}
		}
	}
	return false
}

func validateWSHandshakeResponse(br *bufio.Reader, wsKey string) error {
	req, _ := http.NewRequest(http.MethodGet, "/", nil)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		return fmt.Errorf("ws handshake read response: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		return fmt.Errorf("ws handshake failed: HTTP %d %s (want 101 Switching Protocols)", resp.StatusCode, resp.Status)
	}
	if !headerContainsToken(resp.Header, "Upgrade", "websocket") {
		return fmt.Errorf("ws handshake missing Upgrade: websocket header")
	}
	if !headerContainsToken(resp.Header, "Connection", "upgrade") {
		return fmt.Errorf("ws handshake missing Connection: upgrade header")
	}
	wantAccept := expectedWSAccept(wsKey)
	if gotAccept := strings.TrimSpace(resp.Header.Get("Sec-WebSocket-Accept")); gotAccept != wantAccept {
		return fmt.Errorf("ws handshake Sec-WebSocket-Accept mismatch: got %q, want %q", gotAccept, wantAccept)
	}
	return nil
}

func (c *rpcClient) callWS(ctx context.Context, reqBody []byte) ([]byte, error) {
	hostPort := c.parsed.Host
	isTLS := strings.EqualFold(c.parsed.Scheme, "wss")
	if _, _, err := net.SplitHostPort(hostPort); err != nil {
		if isTLS {
			hostPort += ":443"
		} else {
			hostPort += ":80"
		}
	}

	dialer := &net.Dialer{Timeout: 10 * time.Second}
	var conn net.Conn
	var err error
	if isTLS {
		conn, err = (&tls.Dialer{
			NetDialer: dialer,
			Config:    &tls.Config{ServerName: c.parsed.Hostname()},
		}).DialContext(ctx, "tcp", hostPort)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", hostPort)
	}
	if err != nil {
		return nil, fmt.Errorf("ws dial %s: %w", hostPort, err)
	}
	defer conn.Close()

	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	}

	path := c.parsed.RequestURI()
	if path == "" {
		path = "/"
	}
	var keyBytes [16]byte
	if _, err := rand.Read(keyBytes[:]); err != nil {
		return nil, err
	}
	wsKey := base64.StdEncoding.EncodeToString(keyBytes[:])
	authHdr := ""
	if c.parsed.User != nil {
		pw, _ := c.parsed.User.Password()
		cred := base64.StdEncoding.EncodeToString([]byte(c.parsed.User.Username() + ":" + pw))
		authHdr = "Authorization: Basic " + cred + "\r\n"
	}
	upgradeReq := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\n%sUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		path, c.parsed.Host, authHdr, wsKey)
	if _, err := conn.Write([]byte(upgradeReq)); err != nil {
		return nil, err
	}

	br := bufio.NewReader(conn)
	if err := validateWSHandshakeResponse(br, wsKey); err != nil {
		return nil, err
	}

	if err := wsWriteClientFrame(conn, 0x1, reqBody); err != nil {
		return nil, err
	}
	payload, err := wsReadServerMessage(conn, br)
	if err != nil {
		return nil, err
	}
	_ = wsWriteClientFrame(conn, 0x8, nil)
	return payload, nil
}

func wsWriteClientFrame(w io.Writer, opcode byte, payload []byte) error {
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
	if _, err := rand.Read(mask[:]); err != nil {
		return err
	}
	hdr = append(hdr, mask[:]...)
	masked := make([]byte, n)
	for i := 0; i < n; i++ {
		masked[i] = payload[i] ^ mask[i&3]
	}
	if _, err := w.Write(hdr); err != nil {
		return err
	}
	if n > 0 {
		if _, err := w.Write(masked); err != nil {
			return err
		}
	}
	return nil
}

const maxWSMessageBytes = 4 << 20

func wsReadServerMessage(conn io.Writer, br *bufio.Reader) ([]byte, error) {
	var out bytes.Buffer
	for {
		var h [2]byte
		if _, err := io.ReadFull(br, h[:]); err != nil {
			return nil, err
		}
		fin := (h[0] & 0x80) != 0
		opcode := h[0] & 0x0F
		masked := (h[1] & 0x80) != 0
		length := uint64(h[1] & 0x7F)
		switch length {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(br, b[:]); err != nil {
				return nil, err
			}
			length = uint64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(br, b[:]); err != nil {
				return nil, err
			}
			length = binary.BigEndian.Uint64(b[:])
		}
		isControl := opcode >= 0x8
		if isControl {
			if length > 125 {
				return nil, fmt.Errorf("ws control frame too large (%d bytes)", length)
			}
		} else {
			rem := uint64(maxWSMessageBytes - out.Len())
			if length > rem {
				return nil, fmt.Errorf("ws message too large (>%d bytes)", maxWSMessageBytes)
			}
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(br, mask[:]); err != nil {
				return nil, err
			}
		}
		buf := make([]byte, length)
		if length > 0 {
			if _, err := io.ReadFull(br, buf); err != nil {
				return nil, err
			}
			if masked {
				for i := range buf {
					buf[i] ^= mask[i&3]
				}
			}
		}
		switch opcode {
		case 0x8:
			return nil, io.EOF
		case 0x9: // ping -> pong
			_ = wsWriteClientFrame(conn, 0xA, buf)
			continue
		case 0xA: // pong
			continue
		}
		if isControl {
			continue
		}
		out.Write(buf)
		if fin {
			return out.Bytes(), nil
		}
	}
}

func truncateStr(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

type frontierMomentumResp struct {
	Version         uint64 `json:"version"`
	ChainIdentifier uint64 `json:"chainIdentifier"`
	Hash            string `json:"hash"`
	Height          uint64 `json:"height"`
	NextFusionPrice uint64 `json:"nextFusionPrice"`
	NextWorkPrice   uint64 `json:"nextWorkPrice"`
}

type frontierAccountBlockResp struct {
	Hash   string `json:"hash"`
	Height uint64 `json:"height"`
}

type requiredPoWResp struct {
	AvailablePlasma     uint64 `json:"availablePlasma"`
	BasePlasma          uint64 `json:"basePlasma"`
	RequiredDifficulty  uint64 `json:"requiredDifficulty"`
	RequiredFusedPlasma uint64 `json:"requiredFusedPlasma"`
}

type accountBlockStatusResp struct {
	Hash               string          `json:"hash"`
	Height             uint64          `json:"height"`
	ConfirmationDetail json.RawMessage `json:"confirmationDetail"`
}

type plasmaVariablesRPC struct {
	MaxBasePlasmaInMomentum uint64 `json:"MaxBasePlasmaInMomentum"`
	FusedPlasmaTarget       uint64 `json:"FusedPlasmaTarget"`
	PowPlasmaTarget         uint64 `json:"PowPlasmaTarget"`
	MaxPriceChangePercent   uint8  `json:"MaxPriceChangePercent"`
	PriceChangeDenominator  uint8  `json:"PriceChangeDenominator"`
}

func (v plasmaVariablesRPC) toPow() pow.PlasmaVariables {
	return pow.PlasmaVariables{
		MaxBasePlasmaInMomentum: v.MaxBasePlasmaInMomentum,
		FusedPlasmaTarget:       v.FusedPlasmaTarget,
		PowPlasmaTarget:         v.PowPlasmaTarget,
		MaxPriceChangePercent:   v.MaxPriceChangePercent,
		PriceChangeDenominator:  v.PriceChangeDenominator,
	}
}

func resolveTargetVariables(opts cliOptions) (pow.PlasmaVariables, error) {
	vars, ok := Profiles[strings.ToLower(strings.TrimSpace(opts.profile))]
	if !ok {
		return pow.PlasmaVariables{}, fmt.Errorf("unknown --profile %q (want stress, flat, or default)", opts.profile)
	}
	if opts.maxBaseSet || opts.maxBase > 0 {
		vars.MaxBasePlasmaInMomentum = opts.maxBase
	}
	if opts.fusedTargetSet || opts.fusedTarget > 0 {
		vars.FusedPlasmaTarget = opts.fusedTarget
	}
	if opts.powTargetSet || opts.powTarget > 0 {
		vars.PowPlasmaTarget = opts.powTarget
	}
	if opts.maxPctSet || opts.maxPct > 0 {
		if opts.maxPct < 1 || opts.maxPct > 100 {
			return pow.PlasmaVariables{}, fmt.Errorf("--max-pct %d out of range [1, 100]", opts.maxPct)
		}
		vars.MaxPriceChangePercent = uint8(opts.maxPct)
	}
	if opts.denomSet || opts.denom > 0 {
		if opts.denom < 1 || opts.denom > 100 {
			return pow.PlasmaVariables{}, fmt.Errorf("--denom %d out of range [1, 100]", opts.denom)
		}
		vars.PriceChangeDenominator = uint8(opts.denom)
	}
	if err := vars.Validate(); err != nil {
		return pow.PlasmaVariables{}, fmt.Errorf("invalid PlasmaVariables %+v: %w", vars, err)
	}
	return vars, nil
}

func loadSporkKeyPair(opts cliOptions) (*wallet.KeyPair, func(), error) {
	if uint64(opts.accountIndex) > math.MaxUint32 {
		return nil, nil, fmt.Errorf("--index %d out of uint32 range [0, %d]", opts.accountIndex, uint32(math.MaxUint32))
	}
	if opts.keyFile != "" {
		pw, err := readSecret(opts.passwordFile, opts.passwordEnv, "keyfile password")
		if err != nil {
			return nil, nil, err
		}
		kf, err := wallet.ReadKeyFile(opts.keyFile)
		if err != nil {
			return nil, nil, fmt.Errorf("read keyfile %q: %w", opts.keyFile, err)
		}
		ks, err := kf.Decrypt(pw)
		if err != nil {
			return nil, nil, fmt.Errorf("decrypt keyfile %q: %w", opts.keyFile, err)
		}
		kp, err := ks.DeriveForIndex(uint32(opts.accountIndex))
		if err != nil {
			ks.Zeroize()
			return nil, nil, fmt.Errorf("derive account index %d: %w", opts.accountIndex, err)
		}
		return kp, func() {
			kp.Zeroize()
			ks.Zeroize()
		}, nil
	}

	if opts.mnemonicFile != "" || opts.mnemonicEnv != "" {
		mnemonic, err := readSecret(opts.mnemonicFile, opts.mnemonicEnv, "mnemonic")
		if err != nil {
			return nil, nil, err
		}
		ks, err := wallet.NewKeyStoreFromMnemonic(mnemonic)
		if err != nil {
			return nil, nil, fmt.Errorf("parse mnemonic: %w", err)
		}
		kp, err := ks.DeriveForIndex(uint32(opts.accountIndex))
		if err != nil {
			ks.Zeroize()
			return nil, nil, fmt.Errorf("derive account index %d: %w", opts.accountIndex, err)
		}
		return kp, func() {
			kp.Zeroize()
			ks.Zeroize()
		}, nil
	}

	return nil, nil, errors.New("spork authority key required: provide --keyfile (with --password-file or --password-env) or --mnemonic-file / --mnemonic-env")
}

func readSecret(filePath, envName, label string) (string, error) {
	if filePath != "" {
		raw, err := os.ReadFile(filePath)
		if err != nil {
			return "", fmt.Errorf("read %s file %q: %w", label, filePath, err)
		}
		return strings.TrimRight(string(raw), "\r\n"), nil
	}
	if envName != "" {
		val, ok := os.LookupEnv(envName)
		if !ok || val == "" {
			return "", fmt.Errorf("%s environment variable %q is unset or empty", label, envName)
		}
		return strings.TrimRight(val, "\r\n"), nil
	}
	return "", fmt.Errorf("missing %s source", label)
}

// minValidPriceValue computes the exact minimum PriceValue = F*pW + W*pF
// required to satisfy pow.ValidPrice(F, W*PoWDifficultyPerPlasma, basePlasma, pF, pW, true)
// without overflow (all intermediates fit within 197 bits).
func minValidPriceValue(basePlasma, pF, pW uint64) common.Uint256 {
	numPF, _ := common.FromUint64(pow.AccountBlockBasePlasma).Mul(common.FromUint64(pF))
	scaledPF, _, _ := numPF.DivMod(common.FromUint64(pow.PriceScaleFactor))
	rhs1, _ := scaledPF.Mul(common.FromUint64(pW))
	rhs, _ := rhs1.Mul(common.FromUint64(basePlasma))
	if rhs.IsZero() {
		return common.ZeroUint256()
	}
	num, _ := rhs.Add(common.FromUint64(pow.AccountBlockBasePlasma - 1))
	q, _, _ := num.DivMod(common.FromUint64(pow.AccountBlockBasePlasma))
	return q
}

// ceilDivU256ByU64 computes ceil(num / denom) for denom > 0, returning (0, false)
// if the exact quotient does not fit in uint64.
func ceilDivU256ByU64(num common.Uint256, denom uint64) (uint64, bool) {
	if num.IsZero() {
		return 0, true
	}
	q, rem, err := num.DivMod(common.FromUint64(denom))
	if err != nil {
		return 0, false
	}
	if !rem.IsZero() {
		var ov bool
		q, ov = q.Add(common.FromUint64(1))
		if ov {
			return 0, false
		}
	}
	return q.Uint64()
}

func computeTxPlasmaAndDifficulty(
	basePlasma, availablePlasma, rpcReqFused, rpcReqDiff uint64,
	isDP bool, pF, pW uint64,
	headroom uint64,
) (fusedPlasma, difficulty uint64, err error) {
	if headroom == 0 {
		headroom = 1
	}

	maxBlock := pow.MaxPlasmaForAccountBlock(isDP)
	maxPoW := pow.MaxPoWPlasmaForAccountBlock(isDP)
	maxAvailF := availablePlasma
	if maxAvailF > maxBlock {
		maxAvailF = maxBlock
	}

	if !isDP {
		if basePlasma > maxBlock {
			return 0, 0, fmt.Errorf("basePlasma %d exceeds pre-DP block plasma cap %d", basePlasma, maxBlock)
		}
		if maxAvailF >= basePlasma {
			return basePlasma, 0, nil
		}
		fused := maxAvailF
		rem := basePlasma - fused
		remBudget := maxBlock - fused
		if maxPoW < remBudget {
			remBudget = maxPoW
		}
		if rem > remBudget {
			return 0, 0, fmt.Errorf("pre-DP work plasma requirement %d exceeds remaining block PoW budget %d (basePlasma=%d, availableFusion=%d)",
				rem, remBudget, basePlasma, availablePlasma)
		}
		diff := rem * pow.PoWDifficultyPerPlasma
		maxAllowedDiff := remBudget * pow.PoWDifficultyPerPlasma
		if rpcReqDiff > diff {
			if rpcReqDiff <= maxAllowedDiff {
				diff = rpcReqDiff
			} else {
				diff = maxAllowedDiff
			}
		}
		return fused, diff, nil
	}

	if pF == 0 || pW == 0 {
		return 0, 0, fmt.Errorf("invalid Dynamic Plasma resource prices: pF=%d pW=%d", pF, pW)
	}

	minPV := minValidPriceValue(basePlasma, pF, pW)

	// Priority 1: pure fusion (zero PoW mining) when feasible within availablePlasma & maxBlock.
	if minF, ok := ceilDivU256ByU64(minPV, pW); ok && minF <= maxAvailF {
		floorFused := minF
		if rpcReqFused > floorFused && rpcReqFused <= maxAvailF {
			floorFused = rpcReqFused
		}
		desired := floorFused
		if headroom > 1 {
			if floorFused <= maxAvailF/headroom {
				desired = floorFused * headroom
			} else {
				desired = maxAvailF
			}
		}
		if !pow.ValidPrice(desired, 0, basePlasma, pF, pW, true) || desired > maxBlock {
			return 0, 0, fmt.Errorf("constructed fusion bid exceeds protocol limits (fused=%d, maxBlock=%d)", desired, maxBlock)
		}
		return desired, 0, nil
	}

	// Feasibility check across the entire valid polytope:
	//   0 <= F <= maxAvailF, 0 <= W <= maxPoW, F + W <= maxBlock.
	var bestF, bestW uint64
	if pW >= pF {
		bestF = maxAvailF
		bestW = maxBlock - bestF
		if bestW > maxPoW {
			bestW = maxPoW
		}
	} else {
		bestW = maxPoW
		if bestW > maxBlock {
			bestW = maxBlock
		}
		bestF = maxBlock - bestW
		if bestF > maxAvailF {
			bestF = maxAvailF
		}
	}
	if pow.PriceValue(bestF, bestW, pF, pW).Cmp(minPV) < 0 {
		return 0, 0, fmt.Errorf("no valid Dynamic Plasma bid exists within block cap %d (basePlasma=%d, availableFusion=%d, pF=%d, pW=%d)",
			maxBlock, basePlasma, availablePlasma, pF, pW)
	}

	// Priority 2: mixed fusion + PoW (or pure PoW). Maximize fused plasma (minimizing
	// PoW mining) while keeping enough room under F + W <= maxBlock for valid work.
	fused := maxAvailF
	if pF > pW {
		// Need F*pW + (maxBlock - F)*pF >= minPV  <=>  F <= floor((maxBlock*pF - minPV) / (pF - pW)).
		maxBlockTerm, _ := common.FromUint64(maxBlock).Mul(common.FromUint64(pF))
		surplus, underflow := maxBlockTerm.Sub(minPV)
		if underflow {
			return 0, 0, fmt.Errorf("no valid Dynamic Plasma bid exists within block cap %d (basePlasma=%d, pF=%d, pW=%d)",
				maxBlock, basePlasma, pF, pW)
		}
		maxFeasibleF, _, _ := surplus.DivMod(common.FromUint64(pF - pW))
		if mf, ok := maxFeasibleF.Uint64(); ok && mf < fused {
			fused = mf
		}
	}

	fTerm, _ := common.FromUint64(fused).Mul(common.FromUint64(pW))
	var minW uint64
	if minPV.Cmp(fTerm) > 0 {
		remPV, _ := minPV.Sub(fTerm)
		w, ok := ceilDivU256ByU64(remPV, pF)
		if !ok {
			return 0, 0, fmt.Errorf("required Dynamic Plasma work overflows uint64 (basePlasma=%d, pF=%d, pW=%d)",
				basePlasma, pF, pW)
		}
		minW = w
	}

	remBudget := maxBlock - fused
	if maxPoW < remBudget {
		remBudget = maxPoW
	}
	if minW > remBudget {
		return 0, 0, fmt.Errorf("no valid Dynamic Plasma bid exists within block cap %d (fused=%d, minWork=%d, remBudget=%d)",
			maxBlock, fused, minW, remBudget)
	}

	work := minW
	if headroom > 1 {
		if work <= remBudget/headroom {
			work *= headroom
		} else {
			work = remBudget
		}
	}

	diff := work * pow.PoWDifficultyPerPlasma
	maxAllowedDiff := remBudget * pow.PoWDifficultyPerPlasma
	if rpcReqDiff > diff {
		if rpcReqDiff <= maxAllowedDiff {
			diff = rpcReqDiff
		} else {
			diff = maxAllowedDiff
		}
	}

	if !pow.ValidPrice(fused, diff, basePlasma, pF, pW, true) ||
		fused+pow.PoWPlasma(diff, true) > maxBlock ||
		diff > pow.MaxDifficultyForAccountBlock(true) {
		return 0, 0, fmt.Errorf("constructed Dynamic Plasma bid exceeds protocol limits (fused=%d, diff=%d, maxBlock=%d)",
			fused, diff, maxBlock)
	}
	return fused, diff, nil
}

func formatVarsSummary(label string, v pow.PlasmaVariables) string {
	maxTPS := float64(v.MaxBasePlasmaInMomentum) / float64(pow.AccountBlockBasePlasma) / 10.0
	fusedTPS := float64(v.FusedPlasmaTarget) / float64(pow.AccountBlockBasePlasma) / 10.0
	powTPS := float64(v.PowPlasmaTarget) / float64(pow.AccountBlockBasePlasma) / 10.0
	return fmt.Sprintf(
		"%s:\n  MaxBasePlasmaInMomentum = %d (%d simple sends/momentum, %.1f TPS cap)\n  FusedPlasmaTarget       = %d (%d simple sends/momentum, %.1f TPS target)\n  PowPlasmaTarget         = %d (%d simple sends/momentum, %.1f TPS target)\n  MaxPriceChangePercent   = %d\n  PriceChangeDenominator  = %d",
		label,
		v.MaxBasePlasmaInMomentum, v.MaxBasePlasmaInMomentum/pow.AccountBlockBasePlasma, maxTPS,
		v.FusedPlasmaTarget, v.FusedPlasmaTarget/pow.AccountBlockBasePlasma, fusedTPS,
		v.PowPlasmaTarget, v.PowPlasmaTarget/pow.AccountBlockBasePlasma, powTPS,
		v.MaxPriceChangePercent,
		v.PriceChangeDenominator,
	)
}

func run(ctx context.Context, opts cliOptions, stdout io.Writer) error {
	if opts.timeout <= 0 {
		opts.timeout = defaultTimeout
	}
	if opts.pollInterval <= 0 {
		opts.pollInterval = defaultPollInterval
	}
	ctx, cancel := context.WithTimeout(ctx, opts.timeout)
	defer cancel()

	client, err := newRPCClient(opts.rpcURL, 15*time.Second)
	if err != nil {
		return err
	}

	var fm frontierMomentumResp
	if err := client.Call(ctx, "ledger.getFrontierMomentum", []any{}, &fm); err != nil {
		return fmt.Errorf("fetch frontier momentum: %w", err)
	}
	if opts.expectedChain > 0 && fm.ChainIdentifier != opts.expectedChain {
		return fmt.Errorf("chainId mismatch: node reports %d, expected --chain-id %d", fm.ChainIdentifier, opts.expectedChain)
	}
	if !opts.getOnly && !opts.dryRun && fm.ChainIdentifier == common.AlphanetParams().ChainIdentifier() && opts.expectedChain != fm.ChainIdentifier {
		return fmt.Errorf("refusing to publish Plasma.SetVariables on Alphanet mainnet (chainId=%d) without explicit --chain-id %d",
			fm.ChainIdentifier, fm.ChainIdentifier)
	}

	var curVarsRPC plasmaVariablesRPC
	if err := client.Call(ctx, "embedded.plasma.getVariables", []any{}, &curVarsRPC); err != nil {
		return fmt.Errorf("fetch current plasma variables: %w", err)
	}
	curVars := curVarsRPC.toPow()
	pF, pW := pow.ActivePrices(fm.Version, fm.NextFusionPrice, fm.NextWorkPrice)

	fmt.Fprintf(stdout, "Connected: %s (chainId=%d, height=%d, momentumVersion=%d, activePrices=(pF=%d, pW=%d))\n",
		client.displayURL(), fm.ChainIdentifier, fm.Height, fm.Version, pF, pW)
	fmt.Fprintln(stdout, formatVarsSummary("Current On-Chain PlasmaVariables", curVars))

	if opts.getOnly {
		return nil
	}

	targetVars, err := resolveTargetVariables(opts)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, formatVarsSummary("Target PlasmaVariables", targetVars))

	if curVars == targetVars {
		fmt.Fprintln(stdout, "On-chain PlasmaVariables already match target; nothing to submit.")
		return nil
	}

	kp, cleanupKey, err := loadSporkKeyPair(opts)
	if err != nil {
		return err
	}
	defer cleanupKey()

	packedData, err := plasma.ABI().PackMethod(
		"SetVariables",
		targetVars.MaxBasePlasmaInMomentum,
		targetVars.FusedPlasmaTarget,
		targetVars.PowPlasmaTarget,
		targetVars.MaxPriceChangePercent,
		targetVars.PriceChangeDenominator,
	)
	if err != nil {
		return fmt.Errorf("ABI pack Plasma.SetVariables: %w", err)
	}

	// Read frontier momentum, account frontier, and PoW quote consistently against
	// a single frontier momentum hash so acknowledgment, prices, and quote cannot
	// mix two different momentums across a slot boundary.
	const maxSnapshotAttempts = 5
	var (
		frontierAcct frontierAccountBlockResp
		reqPoW       requiredPoWResp
		consistent   bool
	)
	for attempt := 0; attempt < maxSnapshotAttempts; attempt++ {
		var fmBefore frontierMomentumResp
		if err := client.Call(ctx, "ledger.getFrontierMomentum", []any{}, &fmBefore); err != nil {
			return fmt.Errorf("fetch frontier momentum: %w", err)
		}
		if opts.expectedChain > 0 && fmBefore.ChainIdentifier != opts.expectedChain {
			return fmt.Errorf("chainId mismatch: node reports %d, expected --chain-id %d", fmBefore.ChainIdentifier, opts.expectedChain)
		}
		if !opts.dryRun && fmBefore.ChainIdentifier == common.AlphanetParams().ChainIdentifier() && opts.expectedChain != fmBefore.ChainIdentifier {
			return fmt.Errorf("refusing to publish Plasma.SetVariables on Alphanet mainnet (chainId=%d) without explicit --chain-id %d",
				fmBefore.ChainIdentifier, fmBefore.ChainIdentifier)
		}

		frontierAcct = frontierAccountBlockResp{}
		if err := client.CallAllowNull(ctx, "ledger.getFrontierAccountBlock", []any{kp.Address.String()}, &frontierAcct); err != nil {
			return fmt.Errorf("fetch spork account frontier (%s): %w", kp.Address, err)
		}

		reqPoW = requiredPoWResp{}
		if err := client.Call(ctx, "embedded.plasma.getRequiredPoWForAccountBlock", []any{
			map[string]any{
				"address":   kp.Address.String(),
				"blockType": nom.BlockTypeUserSend,
				"toAddress": types.PlasmaContract.String(),
				"data":      base64.StdEncoding.EncodeToString(packedData),
			},
		}, &reqPoW); err != nil {
			return fmt.Errorf("query required plasma/PoW: %w", err)
		}

		var fmAfter frontierMomentumResp
		if err := client.Call(ctx, "ledger.getFrontierMomentum", []any{}, &fmAfter); err != nil {
			return fmt.Errorf("re-fetch frontier momentum: %w", err)
		}
		if fmAfter.Hash != "" && fmAfter.Hash == fmBefore.Hash && fmAfter.Height == fmBefore.Height {
			fm = fmBefore
			pF, pW = pow.ActivePrices(fm.Version, fm.NextFusionPrice, fm.NextWorkPrice)
			consistent = true
			break
		}
	}
	if !consistent {
		return fmt.Errorf("frontier momentum changed across %d consecutive quote attempts; retry when chain head stabilizes", maxSnapshotAttempts)
	}

	prevHash := types.ZeroHash
	if frontierAcct.Hash != "" {
		prevHash, err = types.HexToHash(frontierAcct.Hash)
		if err != nil {
			return fmt.Errorf("parse account frontier hash %q: %w", frontierAcct.Hash, err)
		}
	}
	maHash, err := types.HexToHash(fm.Hash)
	if err != nil {
		return fmt.Errorf("parse frontier momentum hash %q: %w", fm.Hash, err)
	}

	basePlasma := reqPoW.BasePlasma
	if basePlasma == 0 {
		// Fallback canonical base plasma for Plasma.SetVariables: 52,500 + 68 * (len(data)-4)
		basePlasma = pow.EmbeddedSimplePlasma + uint64(len(packedData)-4)*pow.ABByteDataPlasma
	}
	fusedPlasma, difficulty, err := computeTxPlasmaAndDifficulty(
		basePlasma, reqPoW.AvailablePlasma, reqPoW.RequiredFusedPlasma, reqPoW.RequiredDifficulty,
		fm.Version >= 2, pF, pW, opts.plasmaHeadroom,
	)
	if err != nil {
		return fmt.Errorf("compute tx plasma/difficulty: %w", err)
	}

	var nonce nom.Nonce
	if difficulty > 0 {
		fmt.Fprintf(stdout, "Mining PoW nonce (difficulty=%d, availableFused=%d)...\n", difficulty, reqPoW.AvailablePlasma)
		nonce, err = pow.MinePoWNonce(ctx, kp.Address, prevHash, difficulty)
		if err != nil {
			return fmt.Errorf("mine PoW nonce: %w", err)
		}
	}

	blk := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      fm.ChainIdentifier,
		BlockType:            nom.BlockTypeUserSend,
		PreviousHash:         prevHash,
		Height:               frontierAcct.Height + 1,
		MomentumAcknowledged: types.HashHeight{Hash: maHash, Height: fm.Height},
		Address:              kp.Address,
		ToAddress:            types.PlasmaContract,
		Amount:               common.ZeroUint256(),
		TokenStandard:        types.ZnnTokenStandard,
		Data:                 packedData,
		FusedPlasma:          fusedPlasma,
		Difficulty:           difficulty,
		Nonce:                nonce,
		PublicKey:            append([]byte(nil), kp.Public...),
	}
	blk.Hash = blk.ComputeHash()
	sig, err := kp.Sign(blk.Hash[:])
	if err != nil {
		return fmt.Errorf("sign account block: %w", err)
	}
	blk.Signature = sig[:]

	fmt.Fprintf(stdout, "Signed Plasma.SetVariables tx:\n  sender      = %s (height=%d)\n  toAddress   = %s\n  selector    = 0x%s (%d bytes ABI)\n  txHash      = %s\n  fusedPlasma = %d (available=%d, basePlasma=%d)\n  difficulty  = %d\n",
		blk.Address, blk.Height, blk.ToAddress,
		hex.EncodeToString(packedData[:4]), len(packedData),
		blk.Hash, blk.FusedPlasma, reqPoW.AvailablePlasma, basePlasma, blk.Difficulty)

	if opts.dryRun {
		fmt.Fprintln(stdout, "Dry-run enabled; transaction was NOT published.")
		return nil
	}

	rpcBlock := map[string]any{
		"version":         blk.Version,
		"chainIdentifier": blk.ChainIdentifier,
		"blockType":       blk.BlockType,
		"hash":            blk.Hash.String(),
		"previousHash":    blk.PreviousHash.String(),
		"height":          blk.Height,
		"momentumAcknowledged": map[string]any{
			"hash":   blk.MomentumAcknowledged.Hash.String(),
			"height": blk.MomentumAcknowledged.Height,
		},
		"address":          blk.Address.String(),
		"toAddress":        blk.ToAddress.String(),
		"amount":           blk.Amount.String(),
		"tokenStandard":    blk.TokenStandard.String(),
		"fromBlockHash":    blk.FromBlockHash.String(),
		"descendantBlocks": []any{},
		"data":             base64.StdEncoding.EncodeToString(blk.Data),
		"fusedPlasma":      blk.FusedPlasma,
		"difficulty":       blk.Difficulty,
		"nonce":            blk.Nonce.String(),
		"publicKey":        base64.StdEncoding.EncodeToString(blk.PublicKey),
		"signature":        base64.StdEncoding.EncodeToString(blk.Signature),
	}

	if err := client.Call(ctx, "ledger.publishRawTransaction", []any{rpcBlock}, nil); err != nil {
		return fmt.Errorf("publish Plasma.SetVariables: %w", err)
	}
	fmt.Fprintf(stdout, "Published tx %s via ledger.publishRawTransaction.\n", blk.Hash)

	if !opts.waitConfirm {
		return nil
	}

	fmt.Fprintln(stdout, "Waiting for send confirmation and PlasmaContract auto-receive...")
	sendConfirmed := false
	ticker := time.NewTicker(opts.pollInterval)
	defer ticker.Stop()

	for {
		if !sendConfirmed {
			var st accountBlockStatusResp
			if err := client.CallAllowNull(ctx, "ledger.getAccountBlockByHash", []any{blk.Hash.String()}, &st); err == nil {
				if len(st.ConfirmationDetail) > 0 && !bytes.Equal(bytes.TrimSpace(st.ConfirmationDetail), []byte("null")) {
					sendConfirmed = true
					fmt.Fprintf(stdout, "Send block %s confirmed on-chain; awaiting PlasmaContract auto-receive...\n", blk.Hash)
				}
			}
		}

		if sendConfirmed {
			var gotRPC plasmaVariablesRPC
			if err := client.Call(ctx, "embedded.plasma.getVariables", []any{}, &gotRPC); err == nil {
				if gotRPC.toPow() == targetVars {
					fmt.Fprintln(stdout, formatVarsSummary("Verified Active On-Chain PlasmaVariables", gotRPC.toPow()))
					return nil
				}
			}
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("timed out waiting for embedded.plasma.getVariables to match target (sendConfirmed=%v): %w", sendConfirmed, ctx.Err())
		case <-ticker.C:
		}
	}
}

func parseFlags(args []string) (cliOptions, error) {
	fs := flag.NewFlagSet("plasma-setvars", flag.ContinueOnError)
	var opts cliOptions
	fs.StringVar(&opts.rpcURL, "rpc", defaultRPCURL, "Node RPC endpoint (http://, https://, ws://, or wss://)")
	fs.StringVar(&opts.profile, "profile", "stress", "Throughput profile: stress (120 cap / 50 target), flat (120 cap / 100 target), high (150 cap / 120 target), or default (20 cap / 5 target)")
	fs.Uint64Var(&opts.maxBase, "max-base", 0, "Override maxBasePlasmaInMomentum (range [210000, 2100000000])")
	fs.Uint64Var(&opts.fusedTarget, "fused-target", 0, "Override fusedPlasmaTarget")
	fs.Uint64Var(&opts.powTarget, "pow-target", 0, "Override powPlasmaTarget")
	fs.Uint64Var(&opts.maxPct, "max-pct", 0, "Override maxPriceChangePercent (range [1, 100])")
	fs.Uint64Var(&opts.denom, "denom", 0, "Override priceChangeDenominator (range [1, 100])")
	fs.Uint64Var(&opts.expectedChain, "chain-id", 0, "Safety check: fail if node chainIdentifier differs (required when publishing to Alphanet chain-id 1; e.g. 73404 for testnet)")
	fs.StringVar(&opts.keyFile, "keyfile", "", "Path to Zenon encrypted keyfile for SporkAddress")
	fs.StringVar(&opts.passwordEnv, "password-env", defaultPasswordEnv, "Environment variable containing keyfile password")
	fs.StringVar(&opts.passwordFile, "password-file", "", "Path to file containing keyfile password (takes precedence over --password-env)")
	fs.StringVar(&opts.mnemonicEnv, "mnemonic-env", "", "Environment variable containing BIP-39 mnemonic (alternative to --keyfile)")
	fs.StringVar(&opts.mnemonicFile, "mnemonic-file", "", "Path to file containing BIP-39 mnemonic (alternative to --keyfile)")
	fs.UintVar(&opts.accountIndex, "index", 0, "SLIP-0010 account derivation index m/44'/73404'/<index>'")
	fs.Uint64Var(&opts.plasmaHeadroom, "plasma-headroom", defaultHeadroom, "Dynamic Plasma headroom multiplier on fused plasma bid")
	fs.BoolVar(&opts.getOnly, "get", false, "Read-only: print current on-chain Plasma variables and exit")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "Build, pack, and sign SetVariables transaction without publishing")
	fs.BoolVar(&opts.waitConfirm, "wait", true, "Wait for confirmation and verify via embedded.plasma.getVariables")
	fs.DurationVar(&opts.timeout, "timeout", defaultTimeout, "End-to-end command and confirmation timeout")
	if err := fs.Parse(args); err != nil {
		return cliOptions{}, err
	}
	if fs.NArg() > 0 {
		return cliOptions{}, fmt.Errorf("unexpected positional arguments %v (use --flag=false for boolean flags, e.g. --wait=false)", fs.Args())
	}
	if uint64(opts.accountIndex) > math.MaxUint32 {
		return cliOptions{}, fmt.Errorf("--index %d out of uint32 range [0, %d]", opts.accountIndex, uint32(math.MaxUint32))
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "max-base":
			opts.maxBaseSet = true
		case "fused-target":
			opts.fusedTargetSet = true
		case "pow-target":
			opts.powTargetSet = true
		case "max-pct":
			opts.maxPctSet = true
		case "denom":
			opts.denomSet = true
		}
	})
	return opts, nil
}

func main() {
	opts, err := parseFlags(os.Args[1:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		fmt.Fprintf(os.Stderr, "plasma-setvars: %v\n", err)
		os.Exit(2)
	}
	if err := run(context.Background(), opts, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "plasma-setvars: %v\n", err)
		os.Exit(1)
	}
}
