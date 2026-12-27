package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/node"
	"github.com/zenon-network/go-zenon-v1/internal/rpc"
)

// fakeNodeProcessEnv makes this test binary exit at once when SpawnColdSyncNode
// starts it in place of a real node binary.
const fakeNodeProcessEnv = "MIXED_TESTNET_FUZZER_FAKE_NODE"

func TestMain(m *testing.M) {
	if isFakeNodeProcess(os.Getenv(fakeNodeProcessEnv), os.Args[1:]) {
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// isFakeNodeProcess reports whether this test binary was started in place of a
// node binary. Both the opt-in env value and the exact node launch shape
// "--data <dir> --config <dir>/config.json" are required, so an inherited
// MIXED_TESTNET_FUZZER_FAKE_NODE=1 on its own never makes `go test` exit 0
// without running the suite.
func isFakeNodeProcess(env string, args []string) bool {
	return env == "1" &&
		len(args) == 4 &&
		args[0] == "--data" && args[1] != "" &&
		args[2] == "--config" && args[3] == filepath.Join(args[1], "config.json")
}

func TestIsFakeNodeProcess(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "cold")
	launch := []string{"--data", dataDir, "--config", filepath.Join(dataDir, "config.json")}
	for _, tc := range []struct {
		name string
		env  string
		args []string
		want bool
	}{
		{"node launch", "1", launch, true},
		{"node launch without env", "", launch, false},
		{"node launch with other env value", "true", launch, false},
		{"go test flags", "1", []string{"-test.v", "-test.run=^TestX$"}, false},
		{"no args", "1", nil, false},
		{"empty data dir", "1", []string{"--data", "", "--config", "config.json"}, false},
		{"config outside data dir", "1", []string{"--data", dataDir, "--config", "/elsewhere/config.json"}, false},
		{"extra arg", "1", append(slices.Clone(launch), "-test.v"), false},
		{"swapped flags", "1", []string{"--config", filepath.Join(dataDir, "config.json"), "--data", dataDir}, false},
	} {
		if got := isFakeNodeProcess(tc.env, tc.args); got != tc.want {
			t.Errorf("%s: isFakeNodeProcess(%q, %q) = %v, want %v", tc.name, tc.env, tc.args, got, tc.want)
		}
	}
}

// TestInheritedFakeNodeEnvStillRunsSuite re-runs this test binary the way
// `go test` does, but with the fake-node env var inherited. TestMain must
// still run the selected test rather than exit 0 silently.
func TestInheritedFakeNodeEnvStillRunsSuite(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	cmd := exec.Command(exe, "-test.run=^TestIsFakeNodeProcess$", "-test.v", "-test.count=1")
	cmd.Env = append(os.Environ(), fakeNodeProcessEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child test binary: %v\n%s", err, out)
	}
	if !bytes.Contains(out, []byte("--- PASS: TestIsFakeNodeProcess")) {
		t.Fatalf("with %s=1 inherited, the child skipped the suite:\n%s", fakeNodeProcessEnv, out)
	}
}

// wantLocalOnlyRPCAccess is the exact JSON every generated config must carry for
// the browser-facing RPC access lists (LUP-132, #5).
var wantLocalOnlyRPCAccess = map[string]string{
	"HTTPCors":         `[]`,
	"HTTPVirtualHosts": `["localhost"]`,
	"WSOrigins":        `[]`,
}

var allNodeImpls = []NodeImpl{ImplRef, ImplV1, ImplRS}

func newTestValidatorNode(t *testing.T, kind NodeImpl) *ValidatorNode {
	t.Helper()
	dataDir := t.TempDir()
	return &ValidatorNode{
		Name:                "node-" + string(kind),
		Kind:                kind,
		DataDir:             dataDir,
		P2PPort:             39201,
		HTTPPort:            39202,
		WSPort:              39203,
		ProducerKeyfileName: "producer.json",
	}
}

// assertLocalOnlyRPCAccess checks a generated config.json: the three access
// lists are present with exactly the restrictive values, the listeners stay on
// loopback, and no "*" appears anywhere in the file. An absent key would
// inherit go-zenon master's ["*"] default. A null value is rejected too,
// because explicit [] is the fuzzer's output contract for these lists.
func assertLocalOnlyRPCAccess(t *testing.T, cfgPath string, wantEnableWS bool) {
	t.Helper()
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read %s: %v", cfgPath, err)
	}
	if bytes.Contains(raw, []byte(`"*"`)) {
		t.Fatalf("%s contains a \"*\" wildcard:\n%s", cfgPath, raw)
	}
	var doc struct {
		RPC map[string]json.RawMessage `json:"RPC"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode %s: %v", cfgPath, err)
	}
	if doc.RPC == nil {
		t.Fatalf("%s has no RPC section", cfgPath)
	}
	for key, want := range wantLocalOnlyRPCAccess {
		got, ok := doc.RPC[key]
		if !ok {
			t.Errorf("RPC.%s is absent; it must be written explicitly as %s", key, want)
			continue
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, got); err != nil {
			t.Errorf("RPC.%s is not valid JSON: %v", key, err)
			continue
		}
		if compact.String() != want {
			t.Errorf("RPC.%s = %s, want %s", key, compact.String(), want)
		}
	}
	for key, want := range map[string]string{
		"HTTPHost": `"127.0.0.1"`,
		"WSHost":   `"127.0.0.1"`,
		"EnableWS": strconv.FormatBool(wantEnableWS),
	} {
		if got := string(doc.RPC[key]); got != want {
			t.Errorf("RPC.%s = %s, want %s", key, got, want)
		}
	}
}

func TestValidatorWriteConfigRestrictsBrowserRPCAccess(t *testing.T) {
	for _, kind := range allNodeImpls {
		for _, backend := range []string{"", "libp2p"} {
			t.Run(fmt.Sprintf("%s/backend=%q", kind, backend), func(t *testing.T) {
				n := newTestValidatorNode(t, kind)
				if err := n.WriteConfig("genesis.json", []string{"enode://seed"}, []string{"/ip4/127.0.0.1/tcp/1"}, 1, backend); err != nil {
					t.Fatalf("WriteConfig: %v", err)
				}
				assertLocalOnlyRPCAccess(t, filepath.Join(n.DataDir, "config.json"), true)
			})
		}
	}
}

func TestSpawnColdSyncNodeRestrictsBrowserRPCAccess(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	t.Setenv(fakeNodeProcessEnv, "1")

	c := &MixedCluster{
		WorkDir:     t.TempDir(),
		GenesisPath: "genesis.json",
		RefBin:      exe,
		V1Bin:       exe,
		RSBin:       exe,
		Nodes: []*ValidatorNode{{
			Enode:     "enode://target@127.0.0.1:39201",
			Multiaddr: "/ip4/127.0.0.1/tcp/39201",
		}},
	}
	t.Cleanup(c.StopColdNodes)

	for i, kind := range allNodeImpls {
		t.Run(string(kind), func(t *testing.T) {
			name := "cold-" + string(kind)
			client, err := c.SpawnColdSyncNode(name, kind, 0, uint16(39300+3*i), uint16(39301+3*i), uint16(39302+3*i))
			if err != nil {
				t.Fatalf("SpawnColdSyncNode: %v", err)
			}
			assertLocalOnlyRPCAccess(t, filepath.Join(c.WorkDir, name, "config.json"), false)
			// The vhost list relies on the client addressing the node by IP literal.
			if !strings.HasPrefix(client.HTTPURL, "http://127.0.0.1:") || !strings.HasPrefix(client.WSAddr, "127.0.0.1:") {
				t.Fatalf("cold-sync client targets %q / %q, want 127.0.0.1", client.HTTPURL, client.WSAddr)
			}
		})
	}
}

// TestGeneratedRPCConfigOverridesWildcardDefaults loads the generated configs
// the way each Go implementation does. Upstream go-zenon master unmarshals
// config.json over defaults that hold HTTPCors and WSOrigins ["*"], so the
// written values must replace those defaults rather than fall back to them.
func TestGeneratedRPCConfigOverridesWildcardDefaults(t *testing.T) {
	validator := newTestValidatorNode(t, ImplRef)
	if err := validator.WriteConfig("genesis.json", nil, nil, 1, ""); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	configs := map[string]string{"validator": filepath.Join(validator.DataDir, "config.json")}

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	t.Setenv(fakeNodeProcessEnv, "1")
	c := &MixedCluster{WorkDir: t.TempDir(), GenesisPath: "genesis.json", RefBin: exe, Nodes: []*ValidatorNode{{}}}
	t.Cleanup(c.StopColdNodes)
	if _, err := c.SpawnColdSyncNode("cold", ImplRef, 0, 39310, 39311, 39312); err != nil {
		t.Fatalf("SpawnColdSyncNode: %v", err)
	}
	configs["cold-sync"] = filepath.Join(c.WorkDir, "cold", "config.json")

	for label, cfgPath := range configs {
		t.Run(label, func(t *testing.T) {
			raw, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatalf("read: %v", err)
			}

			t.Run("go-zenon master defaults", func(t *testing.T) {
				// Mirrors go-zenon master app.MakeConfig: cfg := node.DefaultNodeConfig, then
				// json.Unmarshal(config.json, &cfg). Its defaults are node/defaults.go:31-32.
				var cfg struct {
					RPC struct {
						HTTPVirtualHosts []string
						HTTPCors         []string
						WSOrigins        []string
					}
				}
				cfg.RPC.HTTPCors = []string{"*"}
				cfg.RPC.WSOrigins = []string{"*"}
				if err := json.Unmarshal(raw, &cfg); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				if len(cfg.RPC.HTTPCors) != 0 {
					t.Errorf("effective HTTPCors = %q, want []", cfg.RPC.HTTPCors)
				}
				if len(cfg.RPC.WSOrigins) != 0 {
					t.Errorf("effective WSOrigins = %q, want []", cfg.RPC.WSOrigins)
				}
				if !slices.Equal(cfg.RPC.HTTPVirtualHosts, []string{"localhost"}) {
					t.Errorf("effective HTTPVirtualHosts = %q, want [localhost]", cfg.RPC.HTTPVirtualHosts)
				}
			})

			t.Run("go-zenon-v1 LoadConfig", func(t *testing.T) {
				cfg, err := node.LoadConfig(cfgPath, "")
				if err != nil {
					t.Fatalf("LoadConfig: %v", err)
				}
				srv := cfg.RPC.ToServerConfig()
				if len(srv.HTTPCors) != 0 {
					t.Errorf("effective HTTPCors = %q, want []", srv.HTTPCors)
				}
				if len(srv.WSOrigins) != 0 {
					t.Errorf("effective WSOrigins = %q, want []", srv.WSOrigins)
				}
				if !slices.Equal(srv.HTTPVirtualHosts, []string{"localhost"}) {
					t.Errorf("effective HTTPVirtualHosts = %q, want [localhost]", srv.HTTPVirtualHosts)
				}
			})
		})
	}
}

// TestGeneratedRPCConfigAdmitsFuzzerClientButNotBrowsers serves a generated
// validator config with go-zenon-v1's RPC servers. The fuzzer's own HTTP and
// WebSocket clients must keep working, while a cross-origin page gets no CORS
// grant, a DNS-rebinding Host is refused, and a cross-origin WebSocket upgrade
// is refused.
func TestGeneratedRPCConfigAdmitsFuzzerClientButNotBrowsers(t *testing.T) {
	n := newTestValidatorNode(t, ImplV1)
	if err := n.WriteConfig("genesis.json", nil, nil, 1, ""); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	cfg, err := node.LoadConfig(filepath.Join(n.DataDir, "config.json"), "")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	srvCfg := cfg.RPC.ToServerConfig()
	srvCfg.HTTPPort, srvCfg.WSPort = 0, 0 // ephemeral ports; everything else as generated

	disp := rpc.NewDispatcher(rpc.MaxBatchCalls, rpc.MaxBatchResponseBytes)
	disp.RegisterMethod("stats.ping", func(context.Context, json.RawMessage) (any, error) { return "pong", nil })

	httpSrv := rpc.NewHTTPServer(srvCfg, disp)
	if err := httpSrv.Start(context.Background()); err != nil {
		t.Fatalf("HTTP Start: %v", err)
	}
	t.Cleanup(func() { _ = httpSrv.Stop() })
	wsSrv := rpc.NewWSServer(srvCfg, disp, rpc.NewSubscriptionManager(64, 4096))
	if err := wsSrv.Start(context.Background()); err != nil {
		t.Fatalf("WS Start: %v", err)
	}
	t.Cleanup(func() { _ = wsSrv.Stop() })

	client := NewRPCClient("v1", portOf(t, httpSrv.Addr()), portOf(t, wsSrv.Addr()))
	t.Cleanup(client.http.CloseIdleConnections)

	t.Run("fuzzer HTTP client", func(t *testing.T) {
		// Record the headers of every request the client hands to its transport.
		// http.Transport itself never adds an Origin header.
		var sent []http.Header
		base := client.http.Transport
		client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			sent = append(sent, r.Header.Clone())
			return base.RoundTrip(r)
		})
		defer func() { client.http.Transport = base }()

		res, rpcErr, err := client.CallRaw("stats.ping", nil)
		if err != nil || rpcErr != nil {
			t.Fatalf("CallRaw: err=%v rpcErr=%v", err, rpcErr)
		}
		if string(res) != `"pong"` {
			t.Fatalf("result = %s, want \"pong\"", res)
		}
		if len(sent) != 1 {
			t.Fatalf("captured %d requests, want 1", len(sent))
		}
		for key, vals := range sent[0] {
			if strings.EqualFold(key, "Origin") {
				t.Fatalf("fuzzer HTTP client sends an Origin header: %s: %q", key, vals)
			}
		}
	})

	post := func(t *testing.T, method, host, origin string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, client.HTTPURL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"stats.ping","params":[]}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if host != "" {
			req.Host = host
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
			req.Header.Set("Access-Control-Request-Method", http.MethodPost)
		}
		resp, err := client.http.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		_ = resp.Body.Close()
		return resp
	}
	port := strconv.Itoa(int(portOf(t, httpSrv.Addr())))

	t.Run("cross-origin page gets no CORS grant", func(t *testing.T) {
		for _, method := range []string{http.MethodOptions, http.MethodPost} {
			resp := post(t, method, "", "https://evil.example")
			if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
				t.Errorf("%s Access-Control-Allow-Origin = %q, want none", method, got)
			}
		}
	})

	t.Run("DNS-rebinding host is refused", func(t *testing.T) {
		if resp := post(t, http.MethodPost, "rebind.example:"+port, ""); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", resp.StatusCode)
		}
		if resp := post(t, http.MethodPost, "localhost:"+port, ""); resp.StatusCode != http.StatusOK {
			t.Fatalf("localhost host status = %d, want 200", resp.StatusCode)
		}
	})

	upgrade := func(t *testing.T, request string) int {
		t.Helper()
		conn, err := net.DialTimeout("tcp", client.WSAddr, 5*time.Second)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := conn.Write([]byte(request)); err != nil {
			t.Fatalf("write: %v", err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("read upgrade response: %v", err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	fuzzerHandshake := wsUpgradeRequest(client.WSAddr, "dGhlIHNhbXBsZSBub25jZQ==")

	t.Run("fuzzer WebSocket handshake", func(t *testing.T) {
		if strings.Contains(strings.ToLower(fuzzerHandshake), "\r\norigin:") {
			t.Fatalf("fuzzer handshake sends an Origin header:\n%s", fuzzerHandshake)
		}
		if code := upgrade(t, fuzzerHandshake); code != http.StatusSwitchingProtocols {
			t.Fatalf("status = %d, want 101", code)
		}
	})

	t.Run("cross-origin WebSocket upgrade is refused", func(t *testing.T) {
		withOrigin := strings.TrimSuffix(fuzzerHandshake, "\r\n") + "Origin: https://evil.example\r\n\r\n"
		if code := upgrade(t, withOrigin); code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", code)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func portOf(t *testing.T, addr string) uint16 {
	t.Helper()
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("split %q: %v", addr, err)
	}
	v, err := strconv.ParseUint(p, 10, 16)
	if err != nil {
		t.Fatalf("parse port %q: %v", p, err)
	}
	return uint16(v)
}
