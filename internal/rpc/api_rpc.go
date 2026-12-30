package rpc

import (
	"context"
	"encoding/json"
)

// AllNamespaces returns the exact 15 standard Zenon JSON-RPC 2.0 namespaces
// (spec/08 §3.2 rpc.modules).
func AllNamespaces() []string {
	return []string{
		"rpc",
		"ledger",
		"stats",
		"embedded.token",
		"embedded.sentinel",
		"embedded.pillar",
		"embedded.plasma",
		"embedded.stake",
		"embedded.swap",
		"embedded.spork",
		"embedded.accelerator",
		"embedded.htlc",
		"embedded.ptlc",
		"embedded.bridge",
		"embedded.liquidity",
	}
}

func registerAllAPIs(d *Dispatcher, b *Backend, subs *SubscriptionManager, enabled map[string]bool, ledgerOpts ledgerAPIOptions) {
	registerRPCAPI(d)
	if enabled["ledger"] {
		registerLedgerAPI(d, b, subs, ledgerOpts)
	}
	if enabled["stats"] {
		registerStatsAPI(d, b)
	}
	registerEmbeddedCoreAPIs(d, b, enabled)
	registerEmbeddedExtAPIs(d, b, enabled)
}

type rpcAPI struct {
	d *Dispatcher
}

func registerRPCAPI(d *Dispatcher) {
	d.RegisterModule("rpc")
	api := &rpcAPI{d: d}
	d.RegisterMethod("rpc.modules", api.modules)
}

func (api *rpcAPI) modules(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeParams(raw, 0, 0); err != nil {
		return nil, err
	}
	return api.d.Modules(), nil
}
