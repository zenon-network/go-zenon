package node

import "testing"

// #70 / LUP-209: the per-IP WebSocket limit stays off by default, as in
// upstream go-zenon, so a node behind a reverse proxy (every client arriving
// from the proxy's address) keeps working; an explicit value reaches the RPC
// server unchanged.
func TestRPCMaxWSConnectionsPerIPDefaultsOff(t *testing.T) {
	def := DefaultConfig()
	if got := def.RPC.MaxWSConnectionsPerIP; got != 0 {
		t.Fatalf("DefaultConfig().RPC.MaxWSConnectionsPerIP = %d, want 0 (off)", got)
	}
	if got := def.RPC.ToServerConfig().MaxWSConnectionsPerIP; got != 0 {
		t.Fatalf("default ToServerConfig().MaxWSConnectionsPerIP = %d, want 0", got)
	}

	unset := DefaultConfig()
	if err := OverlayConfigJSON(unset, []byte(`{"RPC":{"EnableWS":true}}`)); err != nil {
		t.Fatalf("OverlayConfigJSON without MaxWSConnectionsPerIP: %v", err)
	}
	if got := unset.RPC.ToServerConfig().MaxWSConnectionsPerIP; got != 0 {
		t.Fatalf("config without MaxWSConnectionsPerIP -> %d, want 0", got)
	}

	set := DefaultConfig()
	if err := OverlayConfigJSON(set, []byte(`{"RPC":{"MaxWSConnectionsPerIP":16}}`)); err != nil {
		t.Fatalf("OverlayConfigJSON with MaxWSConnectionsPerIP: %v", err)
	}
	if got := set.RPC.ToServerConfig().MaxWSConnectionsPerIP; got != 16 {
		t.Fatalf("config with MaxWSConnectionsPerIP=16 -> %d, want 16", got)
	}
}
