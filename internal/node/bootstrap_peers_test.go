package node

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/zenon-network/go-zenon/internal/common"
	"github.com/zenon-network/go-zenon/internal/p2p"
)

func TestBootstrapPeersDefaultOverrideAndChain(t *testing.T) {
	custom := "/ip4/203.0.113.10/tcp/35995/p2p/16Uiu2HAmSQcqAqeZE2i3yhJ9DbEk3gi32U2skWFS6Pc2JQz5Hih1"
	builtin := slices.Clone(p2p.DefaultBootstrapPeers)
	mainnet := common.AlphanetParams()
	devnet, err := mainnet.With(func(c *common.ProtocolParamsConfig) { c.ChainIdentifier = 69 })
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, net string
		params    *common.ProtocolParams
		want      []string
	}{
		{"mainnet unset", `{}`, mainnet, builtin},
		{"mainnet custom", `{"BootstrapPeers": ["` + custom + `"]}`, mainnet, []string{custom}},
		{"mainnet empty", `{"BootstrapPeers": []}`, mainnet, nil},
		{"devnet unset", `{}`, devnet, nil},
		{"devnet custom", `{"BootstrapPeers": ["` + custom + `"]}`, devnet, []string{custom}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(`{"Net": `+tc.net+`}`), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadConfig(path, "")
			if err != nil {
				t.Fatal(err)
			}
			n := &Node{cfg: cfg, params: tc.params}
			if got := n.libp2pBootstrapPeers(); !slices.Equal(got, tc.want) {
				t.Fatalf("libp2pBootstrapPeers() = %v, want %v", got, tc.want)
			}
		})
	}
	// Decoding a config must never write into the package-level default list.
	if !slices.Equal(p2p.DefaultBootstrapPeers, builtin) {
		t.Fatalf("DefaultBootstrapPeers was modified: %v", p2p.DefaultBootstrapPeers)
	}
}
