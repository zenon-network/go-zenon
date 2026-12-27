package genesis

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/pow"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// TestPhase2_P203_FusionCanonicalJSONAliases verifies that FusionGenesisInfo
// parses canonical JSON keys "withdrawHeight" and "beneficiaryAddress" (as well
// as struct-field aliases "ExpirationHeight" and "Beneficiary") and that
// MarshalGenesisJSON emits the canonical object form for GenesisBlocks and
// canonical fusion keys that round-trip with an identical GenesisHash.
func TestPhase2_P203_FusionCanonicalJSONAliases(t *testing.T) {
	znn := types.ZnnTokenStandard.String()
	qsr := types.QsrTokenStandard.String()
	tokAddr := types.TokenContract.String()
	plasmaAddr := types.PlasmaContract.String()
	alice := testUserAddr(0xA1)
	bob := testUserAddr(0xB2)
	fID1 := testHash(0x91)
	fID2 := testHash(0x92)

	rawJSON := `{
		"ChainIdentifier": 1,
		"ExtraData": "fusion-alias-test",
		"GenesisTimestampSec": 1700000000,
		"SporkAddress": "` + types.DefaultSporkAddress.String() + `",
		"TokenConfig": {
			"Tokens": [
				{"Owner":"` + tokAddr + `","TokenName":"ZNN","TokenSymbol":"ZNN","TokenDomain":"zenon.network","TotalSupply":"0","MaxSupply":"1000","Decimals":8,"IsMintable":true,"IsBurnable":true,"IsUtility":true,"TokenStandard":"` + znn + `"},
				{"Owner":"` + tokAddr + `","TokenName":"QSR","TokenSymbol":"QSR","TokenDomain":"zenon.network","TotalSupply":"3000000000","MaxSupply":"3000000000","Decimals":8,"IsMintable":true,"IsBurnable":true,"IsUtility":true,"TokenStandard":"` + qsr + `"}
			]
		},
		"PlasmaConfig": {
			"Fusions": [
				{
					"Owner": "` + alice.String() + `",
					"Id": "` + fID1.String() + `",
					"Amount": "1000000000",
					"withdrawHeight": 3601,
					"beneficiaryAddress": "` + bob.String() + `"
				},
				{
					"owner": "` + bob.String() + `",
					"id": "` + fID2.String() + `",
					"amount": "2000000000",
					"WithdrawHeight": 7202,
					"BeneficiaryAddress": "` + alice.String() + `"
				}
			]
		},
		"PillarConfig": {
			"Pillars": [],
			"LegacyEntries": [
				{"PillarCount": 1, "KeyIdHash": "` + testHash(0x77).String() + `"}
			]
		},
		"SwapConfig": {"Entries": []},
		"GenesisBlocks": {
			"Blocks": [
				{"Address":"` + plasmaAddr + `","BalanceList":{"` + qsr + `":"3000000000"}}
			]
		}
	}`

	cfg, err := ParseGenesisJSON([]byte(rawJSON))
	if err != nil {
		t.Fatalf("ParseGenesisJSON: %v", err)
	}
	if cfg.PlasmaConfig == nil || len(cfg.PlasmaConfig.Fusions) != 2 {
		t.Fatalf("parsed fusions = %+v, want 2 entries", cfg.PlasmaConfig)
	}
	f0 := cfg.PlasmaConfig.Fusions[0]
	if f0.Owner != alice || f0.Beneficiary != bob || f0.ExpirationHeight != 3601 ||
		f0.Amount != common.FromUint64(10*pow.CostPerFusionUnit) {
		t.Fatalf("fusion[0] mismatch: %+v", f0)
	}
	f1 := cfg.PlasmaConfig.Fusions[1]
	if f1.Owner != bob || f1.Beneficiary != alice || f1.ExpirationHeight != 7202 ||
		f1.Amount != common.FromUint64(20*pow.CostPerFusionUnit) {
		t.Fatalf("fusion[1] mismatch: %+v", f1)
	}

	res1, err := BuildGenesis(cfg)
	if err != nil {
		t.Fatalf("BuildGenesis(canonical fusion aliases): %v", err)
	}

	marshaled, err := MarshalGenesisJSON(cfg)
	if err != nil {
		t.Fatalf("MarshalGenesisJSON: %v", err)
	}
	// Verify canonical JSON structure: GenesisBlocks is {"Blocks":[...]} and fusions use withdrawHeight/beneficiaryAddress.
	var rawObj map[string]json.RawMessage
	if err := json.Unmarshal(marshaled, &rawObj); err != nil {
		t.Fatalf("unmarshal marshaled JSON: %v", err)
	}
	if trimmed := bytes.TrimSpace(rawObj["GenesisBlocks"]); len(trimmed) == 0 || trimmed[0] != '{' {
		t.Fatalf("MarshalGenesisJSON GenesisBlocks must be canonical object form, got %s", string(trimmed))
	}
	if !bytes.Contains(marshaled, []byte(`"withdrawHeight"`)) || !bytes.Contains(marshaled, []byte(`"beneficiaryAddress"`)) {
		t.Fatalf("MarshalGenesisJSON did not emit canonical withdrawHeight/beneficiaryAddress keys")
	}
	// P2-03 Iter 3: amounts MUST be emitted as unquoted JSON numbers (not quoted strings),
	// and LegacyPillars MUST use canonical keys "LegacyEntries" and "pillarCount" (never "NumPillars").
	if !bytes.Contains(marshaled, []byte(`"Amount": 1000000000`)) || bytes.Contains(marshaled, []byte(`"Amount": "1000000000"`)) {
		t.Fatalf("MarshalGenesisJSON must emit unquoted numeric Amount, got:\n%s", string(marshaled))
	}
	if !bytes.Contains(marshaled, []byte(`"TotalSupply": 3000000000`)) || bytes.Contains(marshaled, []byte(`"TotalSupply": "3000000000"`)) {
		t.Fatalf("MarshalGenesisJSON must emit unquoted numeric TotalSupply, got:\n%s", string(marshaled))
	}
	if !bytes.Contains(marshaled, []byte(`"LegacyEntries"`)) || !bytes.Contains(marshaled, []byte(`"pillarCount"`)) {
		t.Fatalf("MarshalGenesisJSON must emit canonical LegacyEntries/pillarCount keys, got:\n%s", string(marshaled))
	}
	if bytes.Contains(marshaled, []byte(`"LegacyPillars"`)) || bytes.Contains(marshaled, []byte(`"NumPillars"`)) {
		t.Fatalf("MarshalGenesisJSON must NOT emit non-canonical LegacyPillars/NumPillars keys, got:\n%s", string(marshaled))
	}

	roundTripped, err := ParseGenesisJSON(marshaled)
	if err != nil {
		t.Fatalf("ParseGenesisJSON(roundTripped): %v", err)
	}
	res2, err := BuildGenesis(roundTripped)
	if err != nil {
		t.Fatalf("BuildGenesis(roundTripped): %v", err)
	}
	if res1.GenesisHash != res2.GenesisHash {
		t.Fatalf("round-trip GenesisHash mismatch: %s vs %s", res1.GenesisHash, res2.GenesisHash)
	}
}

// TestPhase2_P208_EmbeddedAlphanetGenesisExactHashAndBlockCount verifies P2-08:
// LoadEmbeddedAlphanetGenesis + BuildGenesis MUST reproduce the exact live
// Zenon Alphanet height-1 genesis momentum hash, changesHash, and 14,094 blocks.
func TestPhase2_P208_EmbeddedAlphanetGenesisExactHashAndBlockCount(t *testing.T) {
	const (
		wantGenesisHash = "9e204601d1b7b1427fe12bc82622e610d8a6ad43c40abf020eb66e538bb8eeb0"
		wantChangesHash = "fe37ddbea9fc05b16cd91e8b50d6aa74c1754f00f3339c3512717fe92fdb3d78"
		wantBlockCount  = 14094
	)

	cfg, err := LoadEmbeddedAlphanetGenesis()
	if err != nil {
		t.Fatalf("LoadEmbeddedAlphanetGenesis: %v", err)
	}
	if err := CheckGenesis(cfg); err != nil {
		t.Fatalf("CheckGenesis(alphanet): %v", err)
	}
	res, err := BuildGenesis(cfg)
	if err != nil {
		t.Fatalf("BuildGenesis(alphanet): %v", err)
	}

	if got := res.GenesisHash.String(); got != wantGenesisHash {
		t.Fatalf("Alphanet genesis hash = %s, want %s", got, wantGenesisHash)
	}
	if got := res.Detailed.Momentum.ChangesHash.String(); got != wantChangesHash {
		t.Fatalf("Alphanet genesis changesHash = %s, want %s", got, wantChangesHash)
	}
	if got := len(res.Detailed.AccountBlocks); got != wantBlockCount {
		t.Fatalf("Alphanet genesis AccountBlocks = %d, want %d", got, wantBlockCount)
	}
	if got := len(res.Detailed.Momentum.Content); got != wantBlockCount {
		t.Fatalf("Alphanet genesis Momentum.Content = %d, want %d", got, wantBlockCount)
	}
}
