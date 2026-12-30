package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/genesis"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func validGenesisJSON(t *testing.T) string {
	t.Helper()
	return `{
		"ChainIdentifier": 321,
		"ExtraData": "zenon-devnet",
		"GenesisTimestampSec": 1700000000,
		"SporkAddress": "z1qpxswrfnlll355wrx868xh58j7e2gu2n2u5czv",
		"PillarConfig": {
			"Pillars": [
				{
					"Name": "pillar1",
					"BlockProducingAddress": "z1qr9vtwsfr2n0nsxl2nfh6l5esqjh2wfj85cfq9",
					"RewardWithdrawAddress": "z1qqvwzz2xq7q5gwk6uhcddgrpxlfcyzc8rsu82s",
					"StakeAddress": "z1qpxswrfnlll355wrx868xh58j7e2gu2n2u5czv",
					"Amount": "1500000000000",
					"RegistrationTime": 1700000000,
					"RevokeTime": 0,
					"GiveBlockRewardPercentage": 0,
					"GiveDelegateRewardPercentage": 100,
					"PillarType": 1
				}
			]
		},
		"TokenConfig": {
			"Tokens": [
				{
					"Owner": "` + types.TokenContract.String() + `",
					"TokenName": "ZNN",
					"TokenSymbol": "ZNN",
					"TokenDomain": "zenon.network",
					"TotalSupply": "1500000000000",
					"MaxSupply": "1500000000000",
					"Decimals": 8,
					"IsMintable": true,
					"IsBurnable": true,
					"IsUtility": true,
					"TokenStandard": "` + types.ZnnTokenStandard.String() + `"
				},
				{
					"Owner": "` + types.TokenContract.String() + `",
					"TokenName": "QSR",
					"TokenSymbol": "QSR",
					"TokenDomain": "zenon.network",
					"TotalSupply": "1000000000",
					"MaxSupply": "1000000000",
					"Decimals": 8,
					"IsMintable": true,
					"IsBurnable": true,
					"IsUtility": true,
					"TokenStandard": "` + types.QsrTokenStandard.String() + `"
				}
			]
		},
		"PlasmaConfig": {
			"Fusions": [
				{
					"Owner": "z1qpxswrfnlll355wrx868xh58j7e2gu2n2u5czv",
					"Id": "0000000000000000000000000000000000000000000000000000000000000001",
					"Amount": "1000000000",
					"ExpirationHeight": 3600,
					"Beneficiary": "z1qr9vtwsfr2n0nsxl2nfh6l5esqjh2wfj85cfq9"
				}
			]
		},
		"SwapConfig": {"Entries": []},
		"GenesisBlocks": [
			{
				"Address": "` + types.PillarContract.String() + `",
				"BalanceList": {"` + types.ZnnTokenStandard.String() + `": "1500000000000"}
			},
			{
				"Address": "` + types.PlasmaContract.String() + `",
				"BalanceList": {"` + types.QsrTokenStandard.String() + `": "1000000000"}
			}
		]
	}`
}

func TestRunExitCodes(t *testing.T) {
	dir := t.TempDir()

	// Exit 2: missing arg or too many args.
	for _, args := range [][]string{nil, {"a.json", "b.json"}} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Fatalf("run(%v) exit = %d, want 2", args, code)
		}
		if stdout.Len() != 0 || !strings.Contains(stderr.String(), "usage:") {
			t.Fatalf("run(%v) unexpected stdout=%q stderr=%q", args, stdout.String(), stderr.String())
		}
	}

	// Exit 1: missing file.
	{
		var stdout, stderr bytes.Buffer
		if code := run([]string{filepath.Join(dir, "does-not-exist.json")}, &stdout, &stderr); code != 1 {
			t.Fatalf("missing file exit = %d, want 1", code)
		}
		if stdout.Len() != 0 || stderr.Len() == 0 {
			t.Fatalf("missing file unexpected stdout=%q stderr=%q", stdout.String(), stderr.String())
		}
	}

	// Exit 1: malformed JSON.
	badJSONPath := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badJSONPath, []byte("{not-json"), 0o600); err != nil {
		t.Fatalf("WriteFile bad.json: %v", err)
	}
	{
		var stdout, stderr bytes.Buffer
		if code := run([]string{badJSONPath}, &stdout, &stderr); code != 1 {
			t.Fatalf("bad JSON exit = %d, want 1", code)
		}
		if stdout.Len() != 0 || stderr.Len() == 0 {
			t.Fatalf("bad JSON unexpected stdout=%q stderr=%q", stdout.String(), stderr.String())
		}
	}

	// Exit 1: valid JSON failing CheckGenesis (ChainIdentifier == 0).
	badGenesisPath := filepath.Join(dir, "invalid_genesis.json")
	if err := os.WriteFile(badGenesisPath, []byte(`{"ChainIdentifier": 0}`), 0o600); err != nil {
		t.Fatalf("WriteFile invalid_genesis.json: %v", err)
	}
	{
		var stdout, stderr bytes.Buffer
		if code := run([]string{badGenesisPath}, &stdout, &stderr); code != 1 {
			t.Fatalf("invalid genesis exit = %d, want 1", code)
		}
		if stdout.Len() != 0 || stderr.Len() == 0 {
			t.Fatalf("invalid genesis unexpected stdout=%q stderr=%q", stdout.String(), stderr.String())
		}
	}

	// Exit 0: valid genesis JSON prints exact 64-char lowercase hex hash + newline.
	validPath := filepath.Join(dir, "genesis.json")
	raw := validGenesisJSON(t)
	if err := os.WriteFile(validPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("WriteFile genesis.json: %v", err)
	}
	cfg, err := genesis.ParseGenesisJSON([]byte(raw))
	if err != nil {
		t.Fatalf("ParseGenesisJSON: %v", err)
	}
	wantRes, err := genesis.BuildGenesis(cfg)
	if err != nil {
		t.Fatalf("BuildGenesis: %v", err)
	}

	var stdout, stderr bytes.Buffer
	if code := run([]string{validPath}, &stdout, &stderr); code != 0 {
		t.Fatalf("valid genesis exit = %d, want 0 (stderr=%q)", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("valid genesis unexpected stderr = %q", stderr.String())
	}
	gotLine := stdout.String()
	wantLine := wantRes.GenesisHash.String() + "\n"
	if gotLine != wantLine {
		t.Fatalf("stdout = %q, want %q", gotLine, wantLine)
	}
	if len(strings.TrimSuffix(gotLine, "\n")) != 64 {
		t.Fatalf("hash length = %d, want 64", len(strings.TrimSuffix(gotLine, "\n")))
	}
}
