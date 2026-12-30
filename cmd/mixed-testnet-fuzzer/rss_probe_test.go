package main

import (
	"math"
	"math/rand"
	"strings"
	"sync"
	"testing"

	"github.com/zenon-network/go-zenon-v1/internal/types"
)

func TestAccountPoolLookupMissProbeWarmupAndDisjointMeasure(t *testing.T) {
	cfg := defaultAccountPoolRSSProbeConfig()
	rng := rand.New(rand.NewSource(1337))

	var (
		mu             sync.Mutex
		stage          int // 0=before cold, 1=warmup, 2=measure, 3=done
		warmupCalls    int
		measureCalls   int
		warmupAddrs    = make(map[types.Address]int)
		measureAddrs   = make(map[types.Address]int)
		rssSamples     = []uint64{45 * 1024, 105 * 1024, 106 * 1024}
		rssSampleCount int
	)

	res := runAccountPoolLookupMissProbe(rng, cfg, func(ad types.Address) {
		mu.Lock()
		defer mu.Unlock()
		switch stage {
		case 1:
			warmupCalls++
			warmupAddrs[ad]++
		case 2:
			measureCalls++
			measureAddrs[ad]++
		default:
			t.Errorf("unexpected probe call at stage %d", stage)
		}
	}, func() uint64 {
		mu.Lock()
		defer mu.Unlock()
		if rssSampleCount >= len(rssSamples) {
			t.Fatalf("unexpected extra RSS sample #%d", rssSampleCount+1)
		}
		v := rssSamples[rssSampleCount]
		rssSampleCount++
		stage = rssSampleCount
		return v
	})

	if rssSampleCount != 3 {
		t.Fatalf("RSS sample count = %d, want 3 (cold, warm, after)", rssSampleCount)
	}
	if warmupCalls != cfg.WarmupCalls {
		t.Fatalf("warmupCalls = %d, want %d", warmupCalls, cfg.WarmupCalls)
	}
	if len(warmupAddrs) != cfg.WarmupPoolSize {
		t.Fatalf("unique warmup addresses = %d, want %d", len(warmupAddrs), cfg.WarmupPoolSize)
	}
	if measureCalls != cfg.MeasureAddrs {
		t.Fatalf("measureCalls = %d, want %d", measureCalls, cfg.MeasureAddrs)
	}
	if len(measureAddrs) != cfg.MeasureAddrs {
		t.Fatalf("unique measured addresses = %d, want %d", len(measureAddrs), cfg.MeasureAddrs)
	}
	for ad := range warmupAddrs {
		if ad == types.ZeroAddress || types.IsEmbeddedAddress(ad) || !ad.IsUserAddress() {
			t.Fatalf("warmup address %s must be a non-zero user address", ad)
		}
	}
	for ad := range measureAddrs {
		if ad == types.ZeroAddress || types.IsEmbeddedAddress(ad) || !ad.IsUserAddress() {
			t.Fatalf("measured address %s must be a non-zero user address", ad)
		}
		if _, overlap := warmupAddrs[ad]; overlap {
			t.Fatalf("measured address %s overlapped warmup pool", ad)
		}
	}

	if res.ColdRSSKiB != 45*1024 || res.WarmRSSKiB != 105*1024 || res.AfterRSSKiB != 106*1024 {
		t.Fatalf("unexpected RSS result: %+v", res)
	}
	if math.Abs(res.MeasuredDeltaMB-1.0) > 1e-9 {
		t.Fatalf("MeasuredDeltaMB = %.6f, want 1.0 (cold warmup must not inflate delta)", res.MeasuredDeltaMB)
	}

	cluster := &MixedCluster{}
	evaluateAccountPoolLookupMissProbe(cluster, "Phase4-PR-Regressions-ABIFuzz-RPCFuzz", "v1_1", cfg, res)
	if len(cluster.Findings) != 0 {
		t.Fatalf("expected 0 findings after cold-warmup + 1.0 MiB steady-state delta, got %+v", cluster.Findings)
	}
}

func TestAccountPoolLookupMissProbeDetectsRealLeaks(t *testing.T) {
	tests := []struct {
		name        string
		cacheCap    int // 0 = unbounded map leak
		kibPerEntry uint64
		wantMinMB   float64
	}{
		{
			name:        "unbounded_lookup_miss_leak",
			cacheCap:    0,
			kibPerEntry: 24, // 2,000 * 24 KiB = 46.875 MiB
			wantMinMB:   46.0,
		},
		{
			name:        "bounded_cache_leak_not_masked_by_small_warmup_pool",
			cacheCap:    1_000, // warmup only fills 50/1,000; measured fills remaining 950
			kibPerEntry: 48,    // 950 * 48 KiB = 44.53 MiB
			wantMinMB:   44.0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := defaultAccountPoolRSSProbeConfig()
			rng := rand.New(rand.NewSource(42))

			var (
				mu         sync.Mutex
				leaked     = make(map[types.Address]struct{})
				warmedHeap uint64
			)
			const baseRSSKiB = uint64(45 * 1024)

			res := runAccountPoolLookupMissProbe(rng, cfg, func(ad types.Address) {
				mu.Lock()
				defer mu.Unlock()
				// Model one-time 60 MiB Go heap/HTTP warmup on first burst.
				warmedHeap = 60 * 1024
				if _, ok := leaked[ad]; !ok && (tc.cacheCap == 0 || len(leaked) < tc.cacheCap) {
					leaked[ad] = struct{}{}
				}
			}, func() uint64 {
				mu.Lock()
				defer mu.Unlock()
				return baseRSSKiB + warmedHeap + uint64(len(leaked))*tc.kibPerEntry
			})

			if res.MeasuredDeltaMB < tc.wantMinMB {
				t.Fatalf("MeasuredDeltaMB = %.2f MiB, want >= %.2f MiB (%+v)", res.MeasuredDeltaMB, tc.wantMinMB, res)
			}

			cluster := &MixedCluster{}
			evaluateAccountPoolLookupMissProbe(cluster, "Phase4-PR-Regressions-ABIFuzz-RPCFuzz", "v1_1", cfg, res)
			if len(cluster.Findings) != 1 {
				t.Fatalf("expected 1 HIGH finding for %s, got %+v", tc.name, cluster.Findings)
			}
			f := cluster.Findings[0]
			if f.Severity != "HIGH" {
				t.Fatalf("finding severity = %q, want HIGH", f.Severity)
			}
			if !strings.Contains(f.Details, "post-warmup") || !strings.Contains(f.Details, "v1_1") {
				t.Fatalf("unexpected finding details: %q", f.Details)
			}
		})
	}
}

func TestAccountPoolLookupMissProbeClampsRSSDropToZero(t *testing.T) {
	cfg := accountPoolRSSProbeConfig{
		WarmupPoolSize: 5,
		WarmupCalls:    10,
		MeasureAddrs:   20,
		Concurrency:    0, // exercises <= 0 fallback to 1
		MaxDeltaMB:     30.0,
	}
	rng := rand.New(rand.NewSource(99))
	samples := []uint64{60 * 1024, 110 * 1024, 102 * 1024}
	idx := 0

	res := runAccountPoolLookupMissProbe(rng, cfg, func(types.Address) {}, func() uint64 {
		v := samples[idx]
		idx++
		return v
	})
	if res.MeasuredDeltaMB != 0.0 {
		t.Fatalf("MeasuredDeltaMB = %.6f, want 0.0 when RSS decreases", res.MeasuredDeltaMB)
	}

	cluster := &MixedCluster{}
	evaluateAccountPoolLookupMissProbe(cluster, "Phase4", "v1_1", cfg, res)
	if len(cluster.Findings) != 0 {
		t.Fatalf("expected 0 findings on RSS drop, got %+v", cluster.Findings)
	}
}
