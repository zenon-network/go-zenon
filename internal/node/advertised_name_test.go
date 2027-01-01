package node

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon/internal/common"
	"github.com/zenon-network/go-zenon/internal/p2p"
	"github.com/zenon-network/go-zenon/internal/p2p/switcher"
	"github.com/zenon-network/go-zenon/internal/wallet"
)

// TestAdvertisedNameReachesPeers connects a node to an observer over each P2P
// backend and checks the name the observer's stats.networkInfo reports for it:
// "<version> <Name>", while Config.Name and the startup log keep the configured
// name.
func TestAdvertisedNameReachesPeers(t *testing.T) {
	const genesisTs int64 = 1_700_000_000
	genCfg, err := BuildTestGenesis(778, genesisTs,
		[]*wallet.KeyPair{NewDeterministicKeyPair(0x01)}, NewDeterministicKeyPair(0x55), nil, nil)
	if err != nil {
		t.Fatalf("BuildTestGenesis: %v", err)
	}

	for _, backend := range []string{switcher.ModeLegacy, switcher.ModeLibp2p} {
		for _, tc := range []struct {
			name     string
			version  string // Options.Version, before ResolveBuildVersion
			nodeName string // "" keeps the config default
			want     string
			wantLog  string
		}{
			{"release", " v1.0.0-rc1 ", "", "v1.0.0-rc1 " + p2p.DefaultNodeName, `name=` + p2p.DefaultNodeName},
			{"custom name", "v1.0.0-rc1", "my pillar", "v1.0.0-rc1 my pillar", `name="my pillar"`},
			{"unstamped build", "", "", DefaultVersion + " " + p2p.DefaultNodeName, `name=` + p2p.DefaultNodeName},
		} {
			t.Run(backend+"/"+tc.name, func(t *testing.T) {
				if tc.version == "" && ResolveBuildVersion("") != DefaultVersion {
					t.Skip("the Go toolchain stamped a version into this test binary")
				}
				ctx := context.Background()
				clk := common.NewMockClock(time.Unix(genesisTs+10, 0).UTC())

				observer, err := NewMockNode(ctx, MockNodeOptions{
					Name:          "observer",
					DataPath:      filepath.Join(t.TempDir(), "observer"),
					GenesisConfig: genCfg,
					Clock:         clk,
					P2PBackend:    backend,
				})
				if err != nil {
					t.Fatalf("start observer: %v", err)
				}
				defer func() { _ = observer.Stop() }()

				dir := t.TempDir()
				emptyPeerstore := ""
				cfg := DefaultConfig()
				cfg.DataPath = dir
				cfg.WalletPath = filepath.Join(dir, "wallet")
				if tc.nodeName != "" {
					cfg.Name = tc.nodeName
				}
				wantConfigName := cfg.Name
				cfg.RPC.EnableHTTP = false
				cfg.RPC.EnableWS = false
				cfg.Net.ListenHost = "127.0.0.1"
				cfg.Net.ListenPort = 0
				cfg.Net.P2PBackend = backend
				cfg.Net.MinPeers = 0
				cfg.Net.MinConnectedPeers = 0
				cfg.Net.Seeders = nil
				cfg.Net.PeerstoreDir = &emptyPeerstore

				var logs lockedLogBuffer
				n, err := New(cfg, Options{
					GenesisConfig:       genCfg,
					Clock:               clk,
					SharedCacheBytes:    4 << 20,
					PebbleMemTableBytes: 2 << 20,
					DisableDiscovery:    true,
					DisableAutoSlotLoop: true,
					LogWriter:           &logs,
					Version:             tc.version,
				})
				if err != nil {
					t.Fatalf("New: %v", err)
				}
				if err := n.Start(ctx); err != nil {
					t.Fatalf("Start: %v", err)
				}
				defer func() { _ = n.Stop() }()

				if got := n.P2P().ActiveBackend(); got != backend {
					t.Fatalf("active backend = %q, want %q", got, backend)
				}
				if err := n.P2P().AddPeer(observer.SelfDialAddr()); err != nil {
					t.Fatalf("AddPeer: %v", err)
				}

				network := &nodeNetworkProvider{node: observer.Node}
				deadline := time.Now().Add(10 * time.Second)
				for network.NetworkInfo().NumPeers == 0 && time.Now().Before(deadline) {
					time.Sleep(25 * time.Millisecond)
				}
				peers := network.NetworkInfo().Peers
				if len(peers) != 1 {
					t.Fatalf("observer has %d peers, want 1", len(peers))
				}
				if got := peers[0].Name; got != tc.want {
					t.Errorf("observer sees name %q, want %q", got, tc.want)
				}

				if got := n.Config().Name; got != wantConfigName {
					t.Errorf("Config().Name = %q, want %q", got, wantConfigName)
				}
				// Stop flushes the node log.
				if err := n.Stop(); err != nil {
					t.Fatalf("Stop: %v", err)
				}
				var startLine string
				for _, line := range strings.Split(logs.String(), "\n") {
					if strings.Contains(line, "starting zenon node") {
						startLine = line
					}
				}
				if !strings.Contains(startLine, " "+tc.wantLog+" dataPath=") {
					t.Errorf("startup log = %q, want %s", startLine, tc.wantLog)
				}
			})
		}
	}
}
