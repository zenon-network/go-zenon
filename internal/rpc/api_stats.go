package rpc

import (
	"context"
	"encoding/json"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/protocol"
)

const osMemStatsCacheTTL = time.Second

// readSystemMemory is overridable in package-internal tests to assert exact
// 1-second TTL caching behavior without leaking Go heap stats in production.
var readSystemMemory = defaultReadSystemMemory

type osHostInfo struct {
	OS              string
	Platform        string
	PlatformFamily  string
	PlatformVersion string
	KernelVersion   string
}

var (
	hostInfoOnce   sync.Once
	cachedHostInfo osHostInfo
)

func getOSHostInfo() osHostInfo {
	hostInfoOnce.Do(func() {
		cachedHostInfo = readOSHostInfo()
	})
	return cachedHostInfo
}

func readGoRuntimeMemory() (total, free uint64) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	total = ms.Sys
	if ms.Sys > ms.Alloc {
		free = ms.Sys - ms.Alloc
	}
	return total, free
}

func parseOSRelease(content string) (platform, family, version string) {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch k {
		case "ID":
			platform = v
		case "ID_LIKE":
			if fields := strings.Fields(v); len(fields) > 0 {
				family = fields[0]
			}
		case "VERSION_ID":
			version = v
		}
	}
	if family == "" {
		family = platform
	}
	return platform, family, version
}

func parseProcMeminfo(content string) (total, free uint64) {
	var memAvailable uint64
	var memFree uint64
	var hasAvailable bool
	for _, line := range strings.Split(content, "\n") {
		k, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		valKB, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			continue
		}
		switch strings.TrimSpace(k) {
		case "MemTotal":
			total = valKB * 1024
		case "MemAvailable":
			memAvailable = valKB * 1024
			hasAvailable = true
		case "MemFree":
			memFree = valKB * 1024
		}
	}
	if hasAvailable {
		free = memAvailable
	} else {
		free = memFree
	}
	return total, free
}

// parseDarwinVMStat parses macOS `vm_stat` output and returns available RAM
// bytes computed from (Pages free + Pages inactive + Pages speculative) * pageSize
// (P7-33). Pure stdlib, cross-platform testable.
func parseDarwinVMStat(content string, fallbackPageSize uint64) (uint64, bool) {
	pageSize := fallbackPageSize
	var (
		freePages        uint64
		inactivePages    uint64
		speculativePages uint64
		foundAny         bool
	)
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if idx := strings.Index(line, "page size of "); idx >= 0 {
			rest := line[idx+len("page size of "):]
			if fields := strings.Fields(rest); len(fields) > 0 {
				if ps, err := strconv.ParseUint(fields[0], 10, 64); err == nil && ps > 0 {
					pageSize = ps
				}
			}
			continue
		}
		k, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		valStr := strings.TrimSuffix(strings.TrimSpace(rest), ".")
		pages, err := strconv.ParseUint(valStr, 10, 64)
		if err != nil {
			continue
		}
		switch strings.TrimSpace(k) {
		case "Pages free":
			freePages = pages
			foundAny = true
		case "Pages inactive":
			inactivePages = pages
			foundAny = true
		case "Pages speculative":
			speculativePages = pages
			foundAny = true
		}
	}
	if !foundAny || pageSize == 0 {
		return 0, false
	}
	availPages := freePages + inactivePages + speculativePages
	return availPages * pageSize, true
}

// OSInfoResponse matches stats.osInfo (spec/08 §3.2).
type OSInfoResponse struct {
	OS              string `json:"os"`
	Platform        string `json:"platform"`
	PlatformFamily  string `json:"platformFamily"`
	PlatformVersion string `json:"platformVersion"`
	KernelVersion   string `json:"kernelVersion"`
	MemoryTotal     uint64 `json:"memoryTotal"`
	MemoryFree      uint64 `json:"memoryFree"`
	NumCPU          int    `json:"numCPU"`
	NumGoroutine    int    `json:"numGoroutine"`
}

// SyncInfoResponse matches stats.syncInfo (spec/08 §3.2):
// state: 1=Syncing, 2=SyncDone, 3=NotEnoughPeers.
type SyncInfoResponse struct {
	State         int    `json:"state"`
	CurrentHeight uint64 `json:"currentHeight"`
	TargetHeight  uint64 `json:"targetHeight"`
}

type statsAPI struct {
	b            *Backend
	memMu        sync.Mutex
	cachedTotal  uint64
	cachedFree   uint64
	cachedAt     time.Time
	hasCachedMem bool
}

func registerStatsAPI(d *Dispatcher, b *Backend) {
	d.RegisterModule("stats")
	api := &statsAPI{b: b}
	d.RegisterMethod("stats.osInfo", api.osInfo)
	d.RegisterMethod("stats.processInfo", api.processInfo)
	d.RegisterMethod("stats.networkInfo", api.networkInfo)
	d.RegisterMethod("stats.syncInfo", api.syncInfo)
}

func (api *statsAPI) osInfo(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeParams(raw, 0, 0); err != nil {
		return nil, err
	}
	now := api.b.clock().Now()
	api.memMu.Lock()
	if !api.hasCachedMem || now.Before(api.cachedAt) || now.Sub(api.cachedAt) >= osMemStatsCacheTTL {
		api.cachedTotal, api.cachedFree = readSystemMemory()
		api.cachedAt = now
		api.hasCachedMem = true
	}
	memTotal := api.cachedTotal
	memFree := api.cachedFree
	api.memMu.Unlock()

	host := getOSHostInfo()
	return OSInfoResponse{
		OS:              host.OS,
		Platform:        host.Platform,
		PlatformFamily:  host.PlatformFamily,
		PlatformVersion: host.PlatformVersion,
		KernelVersion:   host.KernelVersion,
		MemoryTotal:     memTotal,
		MemoryFree:      memFree,
		NumCPU:          runtime.NumCPU(),
		NumGoroutine:    runtime.NumGoroutine(),
	}, nil
}

func (api *statsAPI) processInfo(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeParams(raw, 0, 0); err != nil {
		return nil, err
	}
	info := api.b.Process
	if info.Version == "" {
		info.Version = "v1.0.0"
	}
	return info, nil
}

func (api *statsAPI) networkInfo(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeParams(raw, 0, 0); err != nil {
		return nil, err
	}
	if api.b.Network != nil {
		info := api.b.Network.NetworkInfo()
		if info.Peers == nil {
			info.Peers = []PeerNetworkInfo{}
		}
		return info, nil
	}
	return NetworkInfoResponse{
		NumPeers: 0,
		Peers:    []PeerNetworkInfo{},
		Self: PeerNetworkInfo{
			PublicKey: "",
			IP:        "127.0.0.1",
			Name:      "*self*",
		},
	}, nil
}

func (api *statsAPI) syncInfo(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeParams(raw, 0, 0); err != nil {
		return nil, err
	}
	if api.b.Sync != nil {
		si := api.b.Sync.SyncInfo()
		return SyncInfoResponse{
			State:         si.State,
			CurrentHeight: si.CurrentHeight,
			TargetHeight:  si.TargetHeight,
		}, nil
	}
	var curH uint64
	if api.b.MomentumPool != nil {
		curH = api.b.MomentumPool.Height()
	}
	return SyncInfoResponse{
		State:         protocol.SyncStateNotEnoughPeers,
		CurrentHeight: curH,
		TargetHeight:  curH,
	}, nil
}
