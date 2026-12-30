package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/chain/cache"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/pillar"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/rpc"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/token"
	"github.com/zenon-network/go-zenon-v1/internal/vm/supervisor"
	"github.com/zenon-network/go-zenon-v1/internal/wallet"
)

func TestResolveTargetVariablesProfilesAndOverrides(t *testing.T) {
	stress, err := resolveTargetVariables(cliOptions{profile: "stress"})
	if err != nil {
		t.Fatalf("stress profile: %v", err)
	}
	if stress.MaxBasePlasmaInMomentum != 25_200_000 || stress.FusedPlasmaTarget != 10_500_000 ||
		stress.PowPlasmaTarget != 1_050_000 || stress.MaxPriceChangePercent != 10 || stress.PriceChangeDenominator != 20 {
		t.Fatalf("unexpected stress profile: %+v", stress)
	}

	flat, err := resolveTargetVariables(cliOptions{profile: "flat"})
	if err != nil {
		t.Fatalf("flat profile: %v", err)
	}
	if flat.MaxBasePlasmaInMomentum != 25_200_000 || flat.FusedPlasmaTarget != 21_000_000 ||
		flat.PowPlasmaTarget != 1_050_000 || flat.MaxPriceChangePercent != 10 || flat.PriceChangeDenominator != 20 {
		t.Fatalf("unexpected flat profile: %+v", flat)
	}

	if _, err := resolveTargetVariables(cliOptions{profile: "stress", fusedTarget: 25_000_000, powTarget: 1_050_000}); err == nil {
		t.Fatal("expected error when fusedTarget + powTarget > maxBasePlasmaInMomentum")
	}
	if _, err := resolveTargetVariables(cliOptions{profile: "unknown"}); err == nil {
		t.Fatal("expected error for unknown profile")
	}
}

func TestComputeTxPlasmaAndDifficulty(t *testing.T) {
	const setVarsBase uint64 = 63_380
	maxBlock := pow.PostDPMaxPlasmaForAccountBlock
	maxDiff := pow.PostDPMaxDifficultyForAccountBlock

	t.Run("zero_fusion_infeasible_work_returns_error", func(t *testing.T) {
		// At pW=4,000,000,000, SetVariables needs 253,520,000,000 work plasma > 210,000,000,000 cap.
		if _, _, err := computeTxPlasmaAndDifficulty(setVarsBase, 0, 0, 0, true, 1_000, 4_000_000_000, 2); err == nil {
			t.Fatal("expected infeasible bid error when required work plasma exceeds PoW cap")
		}
	})

	t.Run("extreme_uint64_prices_return_error_without_looping", func(t *testing.T) {
		if _, _, err := computeTxPlasmaAndDifficulty(setVarsBase, maxBlock, math.MaxUint64, math.MaxUint64, true, math.MaxUint64, math.MaxUint64, 2); err == nil {
			t.Fatal("expected error when required bid overflows uint64 / exceeds caps")
		}
		if _, _, err := computeTxPlasmaAndDifficulty(setVarsBase, maxBlock, 0, 0, true, 0, 1_000, 2); err == nil {
			t.Fatal("expected error for zero pF")
		}
	})

	t.Run("headroom_clamped_to_remaining_budget_after_committed_fusion", func(t *testing.T) {
		// base=63,380, pF=5e9, pW=1e9, avail=180e9, headroom=2:
		// naive 2x headroom would exceed 210e9 (180e9 + 54.76e9 = 234.76e9).
		fused, diff, err := computeTxPlasmaAndDifficulty(
			setVarsBase, 180_000_000_000, 0, 0,
			true, 5_000_000_000, 1_000_000_000, 2,
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		workPlasma := pow.PoWPlasma(diff, true)
		if fused+workPlasma > maxBlock {
			t.Fatalf("total plasma %d + %d = %d exceeds cap %d", fused, workPlasma, fused+workPlasma, maxBlock)
		}
		if diff > maxDiff {
			t.Fatalf("difficulty %d exceeds maxDiff %d", diff, maxDiff)
		}
		if !pow.ValidPrice(fused, diff, setVarsBase, 5_000_000_000, 1_000_000_000, true) {
			t.Fatalf("bid (fused=%d, diff=%d) fails ValidPrice", fused, diff)
		}
	})

	t.Run("rebalances_fusion_downward_when_work_cheaper_than_fusion", func(t *testing.T) {
		// base=63,380, pF=5e9, pW=1e9, avail=205e9:
		// using all 205e9 fusion requires 22.38e9 work -> 227.38e9 > 210e9 cap.
		// Rebalancing reduces fusion to 183,275,000,000 + work 26,725,000,000 = 210e9.
		for _, avail := range []uint64{205_000_000_000, 210_000_000_000} {
			fused, diff, err := computeTxPlasmaAndDifficulty(
				setVarsBase, avail, math.MaxUint64, math.MaxUint64,
				true, 5_000_000_000, 1_000_000_000, 2,
			)
			if err != nil {
				t.Fatalf("avail=%d: unexpected error: %v", avail, err)
			}
			workPlasma := pow.PoWPlasma(diff, true)
			if fused > avail {
				t.Fatalf("avail=%d: fused=%d exceeds available", avail, fused)
			}
			if fused+workPlasma > maxBlock {
				t.Fatalf("avail=%d: total plasma %d + %d = %d exceeds cap %d", avail, fused, workPlasma, fused+workPlasma, maxBlock)
			}
			if !pow.ValidPrice(fused, diff, setVarsBase, 5_000_000_000, 1_000_000_000, true) {
				t.Fatalf("avail=%d: bid (fused=%d, diff=%d) fails ValidPrice", avail, fused, diff)
			}
			if fused != 183_275_000_000 || workPlasma != 26_725_000_000 {
				t.Fatalf("avail=%d: got (fused=%d, work=%d), want (183275000000, 26725000000)", avail, fused, workPlasma)
			}
		}
	})

	t.Run("pre_dp_infeasible_pow_returns_error", func(t *testing.T) {
		if _, _, err := computeTxPlasmaAndDifficulty(100_000, 0, 0, 0, false, 1_000, 1_000, 2); err == nil {
			t.Fatal("expected error when pre-DP PoW exceeds PreDPMaxPoWPlasmaForAccountBlock")
		}
		fused, diff, err := computeTxPlasmaAndDifficulty(setVarsBase, 0, 0, math.MaxUint64, false, 1_000, 1_000, 2)
		if err != nil {
			t.Fatalf("pre-DP feasible work failed: %v", err)
		}
		if fused != 0 || diff > pow.PreDPMaxDifficultyForAccountBlock {
			t.Fatalf("unexpected pre-DP bid: fused=%d diff=%d", fused, diff)
		}
	})
}

func buildServerWSFrame(fin bool, opcode byte, payload []byte) []byte {
	var out bytes.Buffer
	b0 := opcode & 0x0F
	if fin {
		b0 |= 0x80
	}
	out.WriteByte(b0)
	n := len(payload)
	switch {
	case n < 126:
		out.WriteByte(byte(n))
	case n < 65536:
		out.WriteByte(126)
		var b [2]byte
		binary.BigEndian.PutUint16(b[:], uint16(n))
		out.Write(b[:])
	default:
		out.WriteByte(127)
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(n))
		out.Write(b[:])
	}
	out.Write(payload)
	return out.Bytes()
}

func TestWSReadServerMessageCumulativeLimit(t *testing.T) {
	t.Run("rejects_fragmented_response_exceeding_4MiB", func(t *testing.T) {
		var wire bytes.Buffer
		chunk := bytes.Repeat([]byte("a"), 1<<20) // 1 MiB per frame (under per-frame limit)
		wire.Write(buildServerWSFrame(false, 0x1, chunk))
		for i := 0; i < 4; i++ {
			wire.Write(buildServerWSFrame(i == 3, 0x0, chunk)) // 5 MiB total
		}
		var reply bytes.Buffer
		_, err := wsReadServerMessage(&reply, bufio.NewReader(&wire))
		if err == nil || !strings.Contains(err.Error(), "ws message too large") {
			t.Fatalf("expected cumulative ws message too large error, got: %v", err)
		}
	})

	t.Run("accepts_fragmented_response_at_exact_4MiB_with_interleaved_ping", func(t *testing.T) {
		var wire bytes.Buffer
		chunk := bytes.Repeat([]byte("b"), 1<<20)
		wire.Write(buildServerWSFrame(false, 0x1, chunk))
		wire.Write(buildServerWSFrame(true, 0x9, []byte("ping"))) // interleaved control frame
		wire.Write(buildServerWSFrame(false, 0x0, chunk))
		wire.Write(buildServerWSFrame(false, 0x0, chunk))
		wire.Write(buildServerWSFrame(true, 0x0, chunk)) // exact 4 MiB total

		var reply bytes.Buffer
		got, err := wsReadServerMessage(&reply, bufio.NewReader(&wire))
		if err != nil {
			t.Fatalf("exact 4 MiB fragmented message failed: %v", err)
		}
		if len(got) != maxWSMessageBytes {
			t.Fatalf("got %d bytes, want %d", len(got), maxWSMessageBytes)
		}
		if reply.Len() == 0 {
			t.Fatal("expected pong reply for interleaved ping frame")
		}
	})

	t.Run("rejects_oversized_control_frame", func(t *testing.T) {
		var wire bytes.Buffer
		wire.Write(buildServerWSFrame(true, 0x9, bytes.Repeat([]byte("p"), 126)))
		var reply bytes.Buffer
		if _, err := wsReadServerMessage(&reply, bufio.NewReader(&wire)); err == nil || !strings.Contains(err.Error(), "control frame too large") {
			t.Fatalf("expected control frame too large error, got: %v", err)
		}
	})
}

func TestValidateWSHandshakeResponse(t *testing.T) {
	const wsKey = "dGhlIHNhbXBsZSBub25jZQ=="
	validAccept := expectedWSAccept(wsKey)

	t.Run("accepts_valid_101_upgrade", func(t *testing.T) {
		raw := fmt.Sprintf("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", validAccept)
		if err := validateWSHandshakeResponse(bufio.NewReader(strings.NewReader(raw)), wsKey); err != nil {
			t.Fatalf("valid upgrade rejected: %v", err)
		}
	})

	t.Run("rejects_non_101_with_101_in_reason_phrase", func(t *testing.T) {
		raw := fmt.Sprintf("HTTP/1.1 200 OK 101\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", validAccept)
		if err := validateWSHandshakeResponse(bufio.NewReader(strings.NewReader(raw)), wsKey); err == nil {
			t.Fatal("expected rejection of non-101 status line containing '101' in reason phrase")
		}
	})

	t.Run("rejects_wrong_accept_or_missing_headers", func(t *testing.T) {
		cases := []string{
			"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: wrong\r\n\r\n",
			fmt.Sprintf("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", validAccept),
			fmt.Sprintf("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nSec-WebSocket-Accept: %s\r\n\r\n", validAccept),
		}
		for i, raw := range cases {
			if err := validateWSHandshakeResponse(bufio.NewReader(strings.NewReader(raw)), wsKey); err == nil {
				t.Fatalf("case %d: expected handshake error", i)
			}
		}
	})
}

func TestParseFlagsAndResolveTargetVariablesHardening(t *testing.T) {
	t.Run("rejects_unexpected_positional_args", func(t *testing.T) {
		if _, err := parseFlags([]string{"--wait", "false", "--chain-id", "73404"}); err == nil || !strings.Contains(err.Error(), "--wait=false") {
			t.Fatalf("expected unexpected positional args error mentioning --wait=false, got: %v", err)
		}
	})

	t.Run("rejects_explicit_zero_overrides", func(t *testing.T) {
		for _, flagName := range []string{"--max-base", "--fused-target", "--pow-target", "--max-pct", "--denom"} {
			opts, err := parseFlags([]string{"--profile", "stress", flagName, "0"})
			if err != nil {
				t.Fatalf("parseFlags(%s 0): %v", flagName, err)
			}
			if _, err := resolveTargetVariables(opts); err == nil {
				t.Fatalf("expected error for explicit %s 0", flagName)
			}
		}
		// Omitting flags keeps profile defaults.
		opts, err := parseFlags([]string{"--profile", "stress"})
		if err != nil {
			t.Fatalf("parseFlags(default): %v", err)
		}
		if _, err := resolveTargetVariables(opts); err != nil {
			t.Fatalf("resolveTargetVariables(omitted): %v", err)
		}
	})

	t.Run("rejects_index_overflowing_uint32", func(t *testing.T) {
		if ^uint(0) > uint(math.MaxUint32) {
			if _, err := parseFlags([]string{"--index", "4294967298"}); err == nil {
				t.Fatal("expected parseFlags to reject --index > MaxUint32")
			}
			overflowIndex := uint(math.MaxUint32)
			overflowIndex += 3
			if _, _, err := loadSporkKeyPair(cliOptions{
				mnemonicEnv:  "UNUSED",
				accountIndex: overflowIndex,
			}); err == nil {
				t.Fatal("expected loadSporkKeyPair to reject accountIndex > MaxUint32")
			}
		}
	})
}

func TestRPCClientValidationAndCredentialSanitization(t *testing.T) {
	t.Run("rejects_missing_or_mismatched_response_id_and_null_required_result", func(t *testing.T) {
		var mode atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				ID uint64 `json:"id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			switch mode.Load() {
			case 0: // missing id
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","result":{"MaxBasePlasmaInMomentum":4200000}}`))
			case 1: // mismatched id on result
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"MaxBasePlasmaInMomentum":4200000}}`, req.ID+99)
			case 2: // mismatched id on error
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"error":{"code":-32000,"message":"boom"}}`, req.ID+99)
			case 3: // null result
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":null}`, req.ID)
			}
		}))
		defer srv.Close()

		c, err := newRPCClient(srv.URL, 5*time.Second)
		if err != nil {
			t.Fatalf("newRPCClient: %v", err)
		}
		var v plasmaVariablesRPC

		mode.Store(0)
		if err := c.Call(context.Background(), "embedded.plasma.getVariables", nil, &v); err == nil || !strings.Contains(err.Error(), "missing JSON-RPC response id") {
			t.Fatalf("expected missing id error, got: %v", err)
		}
		mode.Store(1)
		if err := c.Call(context.Background(), "embedded.plasma.getVariables", nil, &v); err == nil || !strings.Contains(err.Error(), "id mismatch") {
			t.Fatalf("expected id mismatch error on result, got: %v", err)
		}
		mode.Store(2)
		if err := c.Call(context.Background(), "embedded.plasma.getVariables", nil, &v); err == nil || !strings.Contains(err.Error(), "id mismatch") {
			t.Fatalf("expected id mismatch error on error payload, got: %v", err)
		}
		mode.Store(3)
		if err := c.Call(context.Background(), "embedded.plasma.getVariables", nil, &v); err == nil || !strings.Contains(err.Error(), "null JSON-RPC result") {
			t.Fatalf("expected null result error on Call, got: %v", err)
		}
		var acct frontierAccountBlockResp
		if err := c.CallAllowNull(context.Background(), "ledger.getFrontierAccountBlock", nil, &acct); err != nil {
			t.Fatalf("CallAllowNull should accept null result, got: %v", err)
		}
	})

	t.Run("omits_url_credentials_from_output_and_errors", func(t *testing.T) {
		var sawAuth atomic.Bool
		var failHTTP atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if user, pass, ok := r.BasicAuth(); ok && user == "alice" && pass == "super-secret-pw" {
				sawAuth.Store(true)
			}
			if failHTTP.Load() {
				http.Error(w, "denied", http.StatusUnauthorized)
				return
			}
			var req struct {
				ID     uint64 `json:"id"`
				Method string `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			switch req.Method {
			case "ledger.getFrontierMomentum":
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"version":2,"chainIdentifier":73404,"hash":"%s","height":10,"nextFusionPrice":1000,"nextWorkPrice":1000}}`, req.ID, types.ZeroHash)
			case "embedded.plasma.getVariables":
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"MaxBasePlasmaInMomentum":4200000,"FusedPlasmaTarget":1050000,"PowPlasmaTarget":1050000,"MaxPriceChangePercent":10,"PriceChangeDenominator":20}}`, req.ID)
			}
		}))
		defer srv.Close()

		authURL := strings.Replace(srv.URL, "http://", "http://alice:super-secret-pw@", 1)
		var out bytes.Buffer
		err := run(context.Background(), cliOptions{
			rpcURL:  authURL,
			getOnly: true,
			timeout: 5 * time.Second,
		}, &out)
		if err != nil {
			t.Fatalf("run(--get) with basic auth failed: %v", err)
		}
		if !sawAuth.Load() {
			t.Fatal("expected HTTP Basic Auth credentials to be transmitted in request")
		}
		if strings.Contains(out.String(), "super-secret-pw") || strings.Contains(out.String(), "alice") {
			t.Fatalf("Connected output leaked URL credentials:\n%s", out.String())
		}

		failHTTP.Store(true)
		err = run(context.Background(), cliOptions{
			rpcURL:  authURL,
			getOnly: true,
			timeout: 5 * time.Second,
		}, &out)
		if err == nil {
			t.Fatal("expected HTTP 401 error")
		}
		if strings.Contains(err.Error(), "super-secret-pw") || strings.Contains(err.Error(), "alice") {
			t.Fatalf("HTTP error leaked URL credentials: %v", err)
		}
	})
}

func TestWaitConfirmRequiresSendConfirmationAndConsistentMomentumSnapshot(t *testing.T) {
	const mnemonic = "abstract affair idle position alien fluid board ordinary exist afraid chapter wood wood guide sun walnut crew perfect place firm poverty model side million"
	t.Setenv("TEST_SETVARS_MNEMONIC", mnemonic)

	var (
		fmCalls      atomic.Int32
		published    atomic.Bool
		confirmed    atomic.Bool
		publishedMaH atomic.Uint64
	)
	mHash1 := types.Hash{0x01}
	mHash2 := types.Hash{0x02}
	stress := Profiles["stress"]
	defVars := pow.DefaultPlasmaVariables()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     uint64            `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Method {
		case "ledger.getFrontierMomentum":
			n := fmCalls.Add(1)
			// Advance momentum between attempt 1's pre-quote (n==2) and post-quote (n==3)
			// reads so the CLI must retry and lock onto height 11 (mHash2).
			h := uint64(11)
			mh := mHash2
			if n <= 2 {
				h = 10
				mh = mHash1
			}
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"version":2,"chainIdentifier":73404,"hash":"%s","height":%d,"nextFusionPrice":1000,"nextWorkPrice":1000}}`, req.ID, mh, h)
		case "embedded.plasma.getVariables":
			v := defVars
			if published.Load() {
				// Return targetVars immediately after publish even BEFORE sendConfirmed!
				v = stress
			}
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"MaxBasePlasmaInMomentum":%d,"FusedPlasmaTarget":%d,"PowPlasmaTarget":%d,"MaxPriceChangePercent":%d,"PriceChangeDenominator":%d}}`,
				req.ID, v.MaxBasePlasmaInMomentum, v.FusedPlasmaTarget, v.PowPlasmaTarget, v.MaxPriceChangePercent, v.PriceChangeDenominator)
		case "ledger.getFrontierAccountBlock":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":null}`, req.ID)
		case "embedded.plasma.getRequiredPoWForAccountBlock":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"availablePlasma":1000000,"basePlasma":63380,"requiredDifficulty":0,"requiredFusedPlasma":63380}}`, req.ID)
		case "ledger.publishRawTransaction":
			var blk struct {
				MomentumAcknowledged struct {
					Height uint64 `json:"height"`
				} `json:"momentumAcknowledged"`
			}
			if len(req.Params) > 0 {
				_ = json.Unmarshal(req.Params[0], &blk)
			}
			publishedMaH.Store(blk.MomentumAcknowledged.Height)
			published.Store(true)
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":null}`, req.ID)
		case "ledger.getAccountBlockByHash":
			if confirmed.Load() {
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"hash":"%s","height":1,"confirmationDetail":{"numConfirmations":1}}}`, req.ID, types.Hash{0xaa})
			} else {
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"hash":"%s","height":1,"confirmationDetail":null}}`, req.ID, types.Hash{0xaa})
			}
		}
	}))
	defer srv.Close()

	// 1. Even though getVariables matches target immediately after publish,
	// --wait MUST time out with sendConfirmed=false when blk.Hash is unconfirmed.
	var out bytes.Buffer
	err := run(context.Background(), cliOptions{
		rpcURL:         srv.URL,
		profile:        "stress",
		expectedChain:  73404,
		mnemonicEnv:    "TEST_SETVARS_MNEMONIC",
		accountIndex:   2,
		plasmaHeadroom: 2,
		waitConfirm:    true,
		timeout:        250 * time.Millisecond,
		pollInterval:   25 * time.Millisecond,
	}, &out)
	if err == nil || !strings.Contains(err.Error(), "sendConfirmed=false") {
		t.Fatalf("expected timeout with sendConfirmed=false when send unconfirmed, got: %v", err)
	}
	if got := publishedMaH.Load(); got != 11 {
		t.Fatalf("expected retry to lock onto consistent momentum height 11, got %d", got)
	}

	// 2. Once blk.Hash is confirmed AND variables match, --wait succeeds.
	published.Store(false)
	confirmed.Store(true)
	out.Reset()
	if err := run(context.Background(), cliOptions{
		rpcURL:         srv.URL,
		profile:        "stress",
		expectedChain:  73404,
		mnemonicEnv:    "TEST_SETVARS_MNEMONIC",
		accountIndex:   2,
		plasmaHeadroom: 2,
		waitConfirm:    true,
		timeout:        2 * time.Second,
		pollInterval:   25 * time.Millisecond,
	}, &out); err != nil {
		t.Fatalf("expected success once send is confirmed, got: %v", err)
	}
}

func TestAlphanetPublishRequiresExplicitChainID1(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     uint64 `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Method {
		case "ledger.getFrontierMomentum":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"version":2,"chainIdentifier":1,"hash":"%s","height":10,"nextFusionPrice":1000,"nextWorkPrice":1000}}`, req.ID, types.ZeroHash)
		case "embedded.plasma.getVariables":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"MaxBasePlasmaInMomentum":4200000,"FusedPlasmaTarget":1050000,"PowPlasmaTarget":1050000,"MaxPriceChangePercent":10,"PriceChangeDenominator":20}}`, req.ID)
		}
	}))
	defer srv.Close()

	// --get on Alphanet (chainId=1) works without --chain-id 1.
	var out bytes.Buffer
	if err := run(context.Background(), cliOptions{
		rpcURL:  srv.URL,
		getOnly: true,
		timeout: 5 * time.Second,
	}, &out); err != nil {
		t.Fatalf("--get on chainId=1 failed: %v", err)
	}

	// Publishing on Alphanet (chainId=1) WITHOUT --chain-id 1 MUST fail closed.
	out.Reset()
	err := run(context.Background(), cliOptions{
		rpcURL:  srv.URL,
		profile: "flat",
		timeout: 5 * time.Second,
	}, &out)
	if err == nil || !strings.Contains(err.Error(), "Alphanet mainnet") {
		t.Fatalf("publish on chainId=1 without --chain-id 1 = %v, want Alphanet mainnet refusal", err)
	}
}

func TestPlasmaSetVarsEndToEndHTTPAndWS(t *testing.T) {
	const (
		chainID uint64 = 73404
		genTs   uint64 = 1_700_000_000
	)

	ks, err := wallet.NewKeyStoreFromMnemonic("abstract affair idle position alien fluid board ordinary exist afraid chapter wood wood guide sun walnut crew perfect place firm poverty model side million")
	if err != nil {
		t.Fatalf("NewKeyStoreFromMnemonic: %v", err)
	}
	defer ks.Zeroize()

	producerKP, err := ks.DeriveForIndex(0)
	if err != nil {
		t.Fatalf("DeriveForIndex(0): %v", err)
	}
	defer producerKP.Zeroize()

	sporkKP, err := ks.DeriveForIndex(2)
	if err != nil {
		t.Fatalf("DeriveForIndex(2): %v", err)
	}
	defer sporkKP.Zeroize()

	// Write an encrypted Zenon KeyFile + password file to test keyfile decryption end-to-end.
	dir := t.TempDir()
	const pw = "test-spork-pass"
	kf, err := ks.Encrypt(pw)
	if err != nil {
		t.Fatalf("Encrypt keyfile: %v", err)
	}
	keyFilePath := filepath.Join(dir, "spork-wallet.json")
	if err := kf.Write(keyFilePath); err != nil {
		t.Fatalf("Write keyfile: %v", err)
	}
	pwFilePath := filepath.Join(dir, "spork.pw")
	if err := os.WriteFile(pwFilePath, []byte(pw+"\n"), 0o600); err != nil {
		t.Fatalf("Write password file: %v", err)
	}

	params, err := common.AlphanetParams().With(func(c *common.ProtocolParamsConfig) {
		c.ChainIdentifier = chainID
		c.GenesisTimestampSec = int64(genTs)
		c.SporkAddress = sporkKP.Address
	})
	if err != nil {
		t.Fatalf("params.With: %v", err)
	}

	nomEng := storage.NewMemEngine()
	cacheEng := storage.NewMemEngine()
	defer func() {
		_ = cacheEng.Close()
		_ = nomEng.Close()
	}()
	nomStore, err := storage.NewVersionedStore(nomEng, storage.DefaultVersionedOptions())
	if err != nil {
		t.Fatalf("NewVersionedStore: %v", err)
	}
	cc, err := cache.NewChainCache(cacheEng)
	if err != nil {
		t.Fatalf("NewChainCache: %v", err)
	}
	ap := chain.NewAccountPool(nomStore)
	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{
		NomStore:    nomStore,
		ChainCache:  cc,
		AccountPool: ap,
		Params:      params,
	})
	if err != nil {
		t.Fatalf("NewMomentumPool: %v", err)
	}
	defer func() { _ = mp.Close() }()

	sup := supervisor.NewSupervisor(supervisor.SupervisorConfig{
		Registry:   supervisor.NewFullRegistry(params),
		Params:     params,
		ChainCache: cc,
	})
	mvm := supervisor.NewMomentumVM(sup)

	// Seed genesis with ZNN/QSR tokens, DynamicPlasmaSpork active, and fused QSR for sporkKP.
	genPatch := storage.NewPatch()
	putContractStorage := func(contract types.Address, subkey, val []byte) {
		pref := chain.AccountStorePrefix(contract)
		k := make([]byte, len(pref)+1+len(subkey))
		copy(k, pref[:])
		k[len(pref)] = chain.PrefixAccountContractStorage
		copy(k[len(pref)+1:], subkey)
		genPatch.Put(k, val)
	}
	znnRaw, _ := token.ABI().PackVariable("tokenInfo",
		types.TokenContract, "Zenon", "ZNN", "zenon.network",
		common.FromUint64(10_000_000_000), common.FromUint64(100_000_000_000),
		uint8(8), true, true, true,
	)
	zk := token.TokenInfoKey(types.ZnnTokenStandard)
	putContractStorage(types.TokenContract, zk[:], znnRaw)

	fusedRaw, _ := plasma.ABI().PackVariable("fusedAmount", common.FromUint64(500_000_000_000))
	fak := plasma.FusedAmountKey(sporkKP.Address)
	putContractStorage(types.PlasmaContract, fak[:], fusedRaw)

	sporkRaw, _ := chain.SporkRecord{
		ID:                types.DynamicPlasmaSpork,
		Name:              "DynamicPlasma",
		Description:       "Testnet DP",
		Activated:         true,
		EnforcementHeight: 0,
	}.EncodeABI()
	sk := chain.NomSporkKey(types.DynamicPlasmaSpork)
	genPatch.Put(sk[:], sporkRaw)

	genMom := &nom.Momentum{
		Version:         1,
		ChainIdentifier: chainID,
		Height:          1,
		TimestampUnix:   genTs,
		ChangesHash:     genPatch.PatchHash(),
		PublicKey:       append([]byte(nil), producerKP.Public...),
	}
	genMom.Hash = genMom.ComputeHash()
	sig, _ := producerKP.Sign(genMom.Hash[:])
	genMom.Signature = sig[:]
	if err := mp.AddMomentumTransaction(&chain.MomentumTransaction{
		Detailed: &nom.DetailedMomentum{Momentum: genMom},
		Changes:  genPatch,
	}); err != nil {
		t.Fatalf("commit genesis: %v", err)
	}

	clk := common.NewMockClock(time.Unix(int64(genTs)+100_000, 0).UTC())
	cs := pillar.NewContentSelector(pillar.ContentSelectorConfig{
		MomentumPool: mp,
		AccountPool:  ap,
		MomentumVM:   mvm,
		Params:       params,
	})
	autoRev, err := pillar.NewAutoReceiver(pillar.AutoReceiverConfig{
		MomentumPool: mp,
		AccountPool:  ap,
		Supervisor:   sup,
	})
	if err != nil {
		t.Fatalf("NewAutoReceiver: %v", err)
	}

	produceOne := func() {
		_, _ = autoRev.GenerateRoundRobin(context.Background(), 16)
		mp.AcquireInsert()
		prev, err := mp.Frontier()
		if err != nil || prev == nil {
			mp.ReleaseInsert()
			return
		}
		res, err := cs.SelectAndBuildMomentum(context.Background(), pillar.BuildRequest{
			SlotStartTime: time.Unix(int64(prev.TimestampUnix+10), 0).UTC(),
			ProducerKey:   producerKP,
			NowUnix:       uint64(clk.Now().Unix()),
		})
		if err != nil {
			mp.ReleaseInsert()
			return
		}
		ev, err := mp.AddMomentumTransactionDeferred(res.Tx)
		mp.ReleaseInsert()
		if err == nil {
			ev.Notify()
		}
	}
	// Commit heights 2 (v1; parent height==1) and 3 (first v2 Dynamic Plasma momentum).
	produceOne()
	produceOne()

	// Start background producer loop simulating 10s momentum slots accelerated to 40ms.
	prodCtx, stopProd := context.WithCancel(context.Background())
	prodDone := make(chan struct{})
	go func() {
		defer close(prodDone)
		tk := time.NewTicker(40 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-prodCtx.Done():
				return
			case <-tk.C:
				produceOne()
			}
		}
	}()
	defer func() {
		stopProd()
		<-prodDone
	}()

	cfg := rpc.DefaultConfig()
	cfg.EnableHTTP = true
	cfg.EnableWS = true
	cfg.HTTPHost = "127.0.0.1"
	cfg.HTTPPort = 0
	cfg.WSHost = "127.0.0.1"
	cfg.WSPort = 0

	srv := rpc.NewServer(cfg, rpc.Backend{
		MomentumPool: mp,
		AccountPool:  ap,
		ChainCache:   cc,
		Supervisor:   sup,
		Params:       params,
		Clock:        clk,
	})
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("rpc.Server.Start: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	httpURL := "http://" + srv.HTTPServer().Addr()
	wsURL := "ws://" + srv.WSServer().Addr()

	// 1. Wrong --chain-id must fail fast before signing.
	var out bytes.Buffer
	err = run(context.Background(), cliOptions{
		rpcURL:        httpURL,
		profile:       "stress",
		expectedChain: 1,
		getOnly:       true,
		timeout:       5 * time.Second,
	}, &out)
	if err == nil || !strings.Contains(err.Error(), "chainId mismatch") {
		t.Fatalf("expected chainId mismatch error, got: %v", err)
	}

	// 2. Submit stress profile over HTTP using encrypted keyfile + password file & verify on-chain.
	out.Reset()
	err = run(context.Background(), cliOptions{
		rpcURL:         httpURL,
		profile:        "stress",
		expectedChain:  chainID,
		keyFile:        keyFilePath,
		passwordFile:   pwFilePath,
		accountIndex:   2,
		plasmaHeadroom: 2,
		waitConfirm:    true,
		timeout:        10 * time.Second,
		pollInterval:   30 * time.Millisecond,
	}, &out)
	if err != nil {
		t.Fatalf("stress profile over HTTP failed: %v\noutput:\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "Verified Active On-Chain PlasmaVariables") ||
		!strings.Contains(out.String(), "MaxBasePlasmaInMomentum = 25200000") ||
		!strings.Contains(out.String(), "FusedPlasmaTarget       = 10500000") {
		t.Fatalf("unexpected HTTP stress output:\n%s", out.String())
	}

	// 3. Submit flat profile over WebSocket & verify on-chain!
	out.Reset()
	err = run(context.Background(), cliOptions{
		rpcURL:         wsURL,
		profile:        "flat",
		expectedChain:  chainID,
		keyFile:        keyFilePath,
		passwordFile:   pwFilePath,
		accountIndex:   2,
		plasmaHeadroom: 2,
		waitConfirm:    true,
		timeout:        10 * time.Second,
		pollInterval:   30 * time.Millisecond,
	}, &out)
	if err != nil {
		t.Fatalf("flat profile over WS failed: %v\noutput:\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "Verified Active On-Chain PlasmaVariables") ||
		!strings.Contains(out.String(), "FusedPlasmaTarget       = 21000000") {
		t.Fatalf("unexpected WS flat output:\n%s", out.String())
	}

	// 4. Read-only --get over WS reports the updated flat profile without requiring a key.
	out.Reset()
	err = run(context.Background(), cliOptions{
		rpcURL:        wsURL,
		expectedChain: chainID,
		getOnly:       true,
		timeout:       5 * time.Second,
	}, &out)
	if err != nil {
		t.Fatalf("--get over WS failed: %v", err)
	}
	if !strings.Contains(out.String(), "FusedPlasmaTarget       = 21000000") {
		t.Fatalf("--get did not report updated FusedPlasmaTarget:\n%s", out.String())
	}
}
