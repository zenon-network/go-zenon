// Command znnd runs the Zenon Network of Momentum full node / Pillar daemon
// (spec/08 §4.2, spec/02 §6–§7, OWNERSHIP.tsv line 23).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	_ "net/http/pprof"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zenon-network/go-zenon/internal/common"
	"github.com/zenon-network/go-zenon/internal/node"
)

// Build metadata, stamped into release binaries with -ldflags "-X main.Version=...
// -X main.Commit=...". Other builds report what the Go toolchain recorded.
var (
	Version = node.DefaultVersion
	Commit  = node.DefaultCommit
)

const licenseText = `MIT License

Copyright (c) Zenon Network of Momentum Contributors

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
`

type cliOptions struct {
	showVersion     bool
	showHelp        bool
	configPath      string
	pprofEnable     bool
	pprofAddr       string
	pprofPort       int
	dataPath        string
	walletPath      string
	genesisFile     string
	name            string
	host            string
	port            int
	maxPeers        int
	maxPendingPeers int
	httpEnable      bool
	httpAddr        string
	httpPort        int
	wsEnable        bool
	wsAddr          string
	wsPort          int
	logLevel        string
	plasmaProfile   string
}

func bindFlags(fs *flag.FlagSet, opts *cliOptions) {
	fs.BoolVar(&opts.showVersion, "version", false, "print version and exit")
	fs.BoolVar(&opts.showVersion, "v", false, "print version and exit")
	fs.BoolVar(&opts.showHelp, "help", false, "show help and exit")
	fs.BoolVar(&opts.showHelp, "h", false, "show help and exit")
	fs.StringVar(&opts.configPath, "config", "", "path to config.json")
	fs.BoolVar(&opts.pprofEnable, "pprof", false, "enable HTTP pprof server")
	fs.StringVar(&opts.pprofAddr, "pprof.addr", "127.0.0.1", "pprof HTTP listen address")
	fs.IntVar(&opts.pprofPort, "pprof.port", 6060, "pprof HTTP listen port")
	fs.StringVar(&opts.dataPath, "data", "", "path to node data directory")
	fs.StringVar(&opts.walletPath, "wallet", "", "path to wallet keyfiles directory")
	fs.StringVar(&opts.genesisFile, "genesis", "", "path to genesis.json")
	fs.StringVar(&opts.name, "name", "", "node identity name")
	fs.StringVar(&opts.host, "host", "", "P2P listen host")
	fs.IntVar(&opts.port, "port", 0, "P2P listen port")
	fs.IntVar(&opts.maxPeers, "max-peers", 0, "maximum P2P peers")
	fs.IntVar(&opts.maxPendingPeers, "max-pending-peers", 0, "maximum pending P2P handshakes")
	fs.BoolVar(&opts.httpEnable, "http", true, "enable HTTP JSON-RPC server")
	fs.StringVar(&opts.httpAddr, "http-addr", "", "HTTP JSON-RPC listen host")
	fs.IntVar(&opts.httpPort, "http-port", 0, "HTTP JSON-RPC listen port")
	fs.BoolVar(&opts.wsEnable, "ws", true, "enable WebSocket JSON-RPC server")
	fs.StringVar(&opts.wsAddr, "ws-addr", "", "WebSocket JSON-RPC listen host")
	fs.IntVar(&opts.wsPort, "ws-port", 0, "WebSocket JSON-RPC listen port")
	fs.StringVar(&opts.logLevel, "loglevel", "", "log verbosity (crit, error, warn, info, debug, trace)")
	fs.StringVar(&opts.plasmaProfile, "plasma-profile", "", "fallback Dynamic Plasma profile for non-Alphanet testnets (default, flat, stress, high; refused on Alphanet)")
}

// applyExplicitFlags overlays ONLY flags explicitly passed on the command line
// onto cfg (spec/08 §4.2 IsSet discipline).
func applyExplicitFlags(cfg *node.Config, opts *cliOptions, isSet map[string]bool) {
	prevDataPath := cfg.DataPath
	if isSet["data"] {
		cfg.DataPath = opts.dataPath
		if !isSet["wallet"] && cfg.WalletPath == filepath.Join(prevDataPath, "wallet") {
			cfg.WalletPath = ""
		}
	}
	if isSet["wallet"] {
		cfg.WalletPath = opts.walletPath
	}
	if isSet["genesis"] {
		cfg.GenesisFile = opts.genesisFile
	}
	if isSet["name"] {
		cfg.Name = opts.name
	}
	if isSet["host"] {
		cfg.Net.ListenHost = opts.host
	}
	if isSet["port"] {
		cfg.Net.ListenPort = opts.port
	}
	if isSet["max-peers"] {
		cfg.Net.MaxPeers = opts.maxPeers
	}
	if isSet["max-pending-peers"] {
		cfg.Net.MaxPendingPeers = opts.maxPendingPeers
	}
	if isSet["http"] {
		cfg.RPC.EnableHTTP = opts.httpEnable
	}
	if isSet["http-addr"] {
		cfg.RPC.HTTPHost = opts.httpAddr
	}
	if isSet["http-port"] {
		cfg.RPC.HTTPPort = opts.httpPort
	}
	if isSet["ws"] {
		cfg.RPC.EnableWS = opts.wsEnable
	}
	if isSet["ws-addr"] {
		cfg.RPC.WSHost = opts.wsAddr
	}
	if isSet["ws-port"] {
		cfg.RPC.WSPort = opts.wsPort
	}
	if isSet["loglevel"] {
		cfg.LogLevel = opts.logLevel
	}
	if isSet["plasma-profile"] {
		cfg.PlasmaProfile = opts.plasmaProfile
	}
	cfg.Normalize()
}

func printUsage(w io.Writer, fs *flag.FlagSet) {
	_, _ = fmt.Fprintln(w, "Usage: znnd [global options] [command]")
	_, _ = fmt.Fprintln(w, "")
	_, _ = fmt.Fprintln(w, "Commands:")
	_, _ = fmt.Fprintln(w, "  rollback  Roll back local canonical chain (nom) offline to an earlier height")
	_, _ = fmt.Fprintln(w, "  version   Print version and commit information")
	_, _ = fmt.Fprintln(w, "  license   Print MIT license text")
	_, _ = fmt.Fprintln(w, "  help      Show this help message")
	_, _ = fmt.Fprintln(w, "")
	_, _ = fmt.Fprintln(w, "Global Options:")
	fs.SetOutput(w)
	fs.PrintDefaults()
}

type rollbackCLIOptions struct {
	showHelp     bool
	configPath   string
	dataPath     string
	targetHeight uint64
	blocks       uint64
	chunkSize    uint64
	dryRun       bool
	rebuildCache bool
	compact      bool
}

func bindRollbackFlags(fs *flag.FlagSet, opts *rollbackCLIOptions) {
	fs.BoolVar(&opts.showHelp, "help", false, "show help for rollback and exit")
	fs.BoolVar(&opts.showHelp, "h", false, "show help for rollback and exit")
	fs.Uint64Var(&opts.targetHeight, "height", 0, "target canonical momentum height to roll back to (>= 1; mutually exclusive with --blocks)")
	fs.Uint64Var(&opts.blocks, "blocks", 0, "number of momentums to roll back from current frontier (> 0; mutually exclusive with --height)")
	fs.StringVar(&opts.dataPath, "data", "", "path to node data directory (overrides config.json DataPath)")
	fs.StringVar(&opts.configPath, "config", "", "path to config.json")
	fs.Uint64Var(&opts.chunkSize, "chunk-size", node.DefaultRollbackChunkSize, "momentums rolled back per atomic Pebble batch")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "validate rollback range and print plan without modifying database contents")
	fs.BoolVar(&opts.rebuildCache, "rebuild-cache", false, "backfill a behind cache or rebuild an absent/non-poppable cache (including rollbacks beyond 100 blocks)")
	fs.BoolVar(&opts.compact, "compact", false, "compact Pebble databases after rollback to reclaim disk space (uninterruptible once started)")
}

func printRollbackUsage(w io.Writer) {
	var opts rollbackCLIOptions
	fs := flag.NewFlagSet("rollback", flag.ContinueOnError)
	fs.SetOutput(w)
	bindRollbackFlags(fs, &opts)
	_, _ = fmt.Fprintln(w, "Usage: znnd [--config FILE] [--data DIR] rollback [options]")
	_, _ = fmt.Fprintln(w, "")
	_, _ = fmt.Fprintln(w, "Roll back the local canonical chain (nom) offline to an earlier momentum height.")
	_, _ = fmt.Fprintln(w, "Stop any running znnd daemon for the target data directory first.")
	_, _ = fmt.Fprintln(w, "If interrupted, resume with --height <target> (avoid --blocks, which counts from the intermediate frontier).")
	_, _ = fmt.Fprintln(w, "")
	_, _ = fmt.Fprintln(w, "Options:")
	fs.PrintDefaults()
}

func printSubcommandHelp(w io.Writer, fs *flag.FlagSet, subcmd string) {
	switch subcmd {
	case "rollback":
		printRollbackUsage(w)
	case "version":
		_, _ = fmt.Fprintln(w, "Usage: znnd version")
		_, _ = fmt.Fprintln(w, "Print version and commit information.")
	case "license":
		_, _ = fmt.Fprintln(w, "Usage: znnd license")
		_, _ = fmt.Fprintln(w, "Print MIT license text.")
	default:
		printUsage(w, fs)
	}
}

type rollbackCLIRequest struct {
	cfg  *node.Config
	opts node.RollbackOptions
}

func parseRollbackArgs(
	globalOpts cliOptions,
	globalSet map[string]bool,
	subArgs []string,
	stderr io.Writer,
) (*rollbackCLIRequest, bool, error) {
	var subOpts rollbackCLIOptions
	subFS := flag.NewFlagSet("rollback", flag.ContinueOnError)
	subFS.SetOutput(io.Discard)
	subFS.Usage = func() {}
	bindRollbackFlags(subFS, &subOpts)

	if err := subFS.Parse(subArgs); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, true, nil
		}
		return nil, false, err
	}

	if subOpts.showHelp {
		if subFS.NArg() > 0 {
			return nil, false, fmt.Errorf("unexpected argument %q after --help", subFS.Arg(0))
		}
		return nil, true, nil
	}

	if subFS.NArg() > 0 {
		return nil, false, fmt.Errorf("unexpected positional argument %q", subFS.Arg(0))
	}

	for name := range globalSet {
		if name != "config" && name != "data" {
			return nil, false, fmt.Errorf("global flag --%s is not applicable to rollback", name)
		}
	}

	subSet := make(map[string]bool)
	subFS.Visit(func(f *flag.Flag) {
		subSet[f.Name] = true
	})

	if globalSet["config"] && subSet["config"] {
		return nil, false, fmt.Errorf("--config specified both before and after rollback")
	}
	if globalSet["data"] && subSet["data"] {
		return nil, false, fmt.Errorf("--data specified both before and after rollback")
	}

	hasHeight := subSet["height"]
	hasBlocks := subSet["blocks"]
	if !hasHeight && !hasBlocks {
		return nil, false, fmt.Errorf("either --height or --blocks is required")
	}
	if hasHeight && hasBlocks {
		return nil, false, fmt.Errorf("--height and --blocks are mutually exclusive")
	}
	if hasHeight && subOpts.targetHeight == 0 {
		return nil, false, fmt.Errorf("--height must be >= 1 (height 1 is genesis)")
	}
	if hasBlocks && subOpts.blocks == 0 {
		return nil, false, fmt.Errorf("--blocks must be > 0")
	}
	if subSet["chunk-size"] && subOpts.chunkSize == 0 {
		return nil, false, fmt.Errorf("--chunk-size must be > 0")
	}
	if subOpts.chunkSize > node.MaxRollbackChunkSize {
		return nil, false, fmt.Errorf("--chunk-size %d exceeds maximum %d", subOpts.chunkSize, node.MaxRollbackChunkSize)
	}

	configPath := ""
	if globalSet["config"] {
		if strings.TrimSpace(globalOpts.configPath) == "" {
			return nil, false, fmt.Errorf("--config must not be empty")
		}
		configPath = globalOpts.configPath
	} else if subSet["config"] {
		if strings.TrimSpace(subOpts.configPath) == "" {
			return nil, false, fmt.Errorf("--config must not be empty")
		}
		configPath = subOpts.configPath
	}
	dataOverride := ""
	hasData := false
	if globalSet["data"] {
		if strings.TrimSpace(globalOpts.dataPath) == "" {
			return nil, false, fmt.Errorf("--data must not be empty")
		}
		dataOverride = globalOpts.dataPath
		hasData = true
	} else if subSet["data"] {
		if strings.TrimSpace(subOpts.dataPath) == "" {
			return nil, false, fmt.Errorf("--data must not be empty")
		}
		dataOverride = subOpts.dataPath
		hasData = true
	}

	cfg, err := node.LoadConfig(configPath, dataOverride)
	if err != nil {
		return nil, false, err
	}
	if hasData {
		cfg.DataPath = dataOverride
		cfg.Normalize()
	}

	return &rollbackCLIRequest{
		cfg: cfg,
		opts: node.RollbackOptions{
			TargetHeight: subOpts.targetHeight,
			Blocks:       subOpts.blocks,
			ChunkSize:    subOpts.chunkSize,
			DryRun:       subOpts.dryRun,
			RebuildCache: subOpts.rebuildCache,
			Compact:      subOpts.compact,
			LogWriter:    stderr,
		},
	}, false, nil
}

func formatRollbackCacheSummary(res *node.RollbackResult) string {
	switch res.CacheAction {
	case node.CacheActionPopped:
		return fmt.Sprintf("popped (%d -> %d)", res.CacheFromHeight, res.CacheToHeight)
	case node.CacheActionReset:
		return fmt.Sprintf("reset (%d -> 0; will rebuild automatically on next znnd start)", res.CacheFromHeight)
	case node.CacheActionRebuilt:
		return fmt.Sprintf("rebuilt (%d -> %d)", res.CacheFromHeight, res.CacheToHeight)
	case node.CacheActionKeptPrefix:
		return fmt.Sprintf("kept-prefix (height %d; will backfill on next znnd start)", res.CacheFromHeight)
	case node.CacheActionAlreadyAligned:
		return fmt.Sprintf("already-aligned (height %d)", res.CacheFromHeight)
	default:
		return string(res.CacheAction)
	}
}

func runRollback(ctx context.Context, req *rollbackCLIRequest, stdout, stderr io.Writer) int {
	var lastProgress time.Time
	req.opts.OnProgress = func(p node.RollbackProgress) {
		if stderr == nil || p.TotalToRollback <= req.opts.ChunkSize {
			return
		}
		now := time.Now()
		if p.CurrentHeight != p.TargetHeight && !lastProgress.IsZero() && now.Sub(lastProgress) < 2*time.Second {
			return
		}
		lastProgress = now
		pct := float64(p.RolledBack) * 100 / float64(p.TotalToRollback)
		_, _ = fmt.Fprintf(stderr, "rollback progress: height %d (rolled back %d/%d momentums, %.1f%%)\n",
			p.CurrentHeight, p.RolledBack, p.TotalToRollback, pct)
	}

	res, err := node.Rollback(ctx, req.cfg, req.opts)
	if err != nil {
		if node.IsFatalStateError(err) {
			_, _ = fmt.Fprintf(stderr, "error: canonical state is uncertain: %v\n", err)
			return exitCodeForError(err)
		}
		if res != nil && !res.DryRun && !res.NoOp {
			if res.RolledBack > 0 && res.CurrentHeight > res.TargetHeight {
				_, _ = fmt.Fprintf(stderr,
					"error: rollback stopped at height %d (%s; rolled back %d/%d momentums); re-run with --height %d to resume: %v\n",
					res.CurrentHeight, res.CurrentHash, res.RolledBack, res.FromHeight-res.TargetHeight, res.TargetHeight, err)
				return exitCodeForError(err)
			}
			if res.CurrentHeight == res.TargetHeight {
				_, _ = fmt.Fprintf(stderr,
					"error: nom reached height %d (%s), but post-rollback step failed; re-run with --height %d to complete reconciliation: %v\n",
					res.CurrentHeight, res.CurrentHash, res.TargetHeight, err)
				return exitCodeForError(err)
			}
		}
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return exitCodeForError(err)
	}

	if res.NoOp {
		_, _ = fmt.Fprintf(stdout, "already at height %d (%s); nothing to roll back\n", res.FromHeight, res.FromHash)
		return 0
	}

	if res.DryRun {
		_, _ = fmt.Fprintln(stdout, "dry-run: no databases were modified")
		_, _ = fmt.Fprintf(stdout, "  data:      %s\n", res.DataPath)
		_, _ = fmt.Fprintf(stdout, "  from:      height %d (%s)\n", res.FromHeight, res.FromHash)
		_, _ = fmt.Fprintf(stdout, "  target:    height %d (%s)\n", res.TargetHeight, res.TargetHash)
		_, _ = fmt.Fprintf(stdout, "  rollback:  %d momentum(s)\n", res.FromHeight-res.TargetHeight)
		_, _ = fmt.Fprintf(stdout, "  cache:     %s\n", formatRollbackCacheSummary(res))
		_, _ = fmt.Fprintf(stdout, "  consensus: %s\n", res.ConsensusAction)
		if len(res.CompactTargets) > 0 {
			if res.FromHeight > res.TargetHeight {
				_, _ = fmt.Fprintf(stdout, "  compact:   %s (planned synchronous compaction; auxiliary DBs compacted only if reconciled)\n",
					strings.Join(res.CompactTargets, ", "))
			} else {
				_, _ = fmt.Fprintf(stdout, "  compact:   %s (planned synchronous compaction)\n",
					strings.Join(res.CompactTargets, ", "))
			}
		}
		return 0
	}

	_, _ = fmt.Fprintln(stdout, "rollback complete")
	_, _ = fmt.Fprintf(stdout, "  data:      %s\n", res.DataPath)
	_, _ = fmt.Fprintf(stdout, "  from:      height %d (%s)\n", res.FromHeight, res.FromHash)
	_, _ = fmt.Fprintf(stdout, "  to:        height %d (%s)\n", res.CurrentHeight, res.CurrentHash)
	_, _ = fmt.Fprintf(stdout, "  removed:   %d momentum(s) in %d batch(es)\n", res.RolledBack, res.ChunksCompleted)
	_, _ = fmt.Fprintf(stdout, "  cache:     %s\n", formatRollbackCacheSummary(res))
	_, _ = fmt.Fprintf(stdout, "  consensus: %s\n", res.ConsensusAction)
	if res.Compacted {
		if len(res.CompactTargets) > 0 {
			_, _ = fmt.Fprintf(stdout, "  compacted: true (%s)\n", strings.Join(res.CompactTargets, ", "))
		} else {
			_, _ = fmt.Fprintln(stdout, "  compacted: true")
		}
	}
	return 0
}

func isAllowedPprofHost(hostHeader string) bool {
	if hostHeader == "" {
		return true
	}
	host := hostHeader
	if h, _, err := net.SplitHostPort(hostHeader); err == nil {
		host = h
	}
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	return net.ParseIP(host) != nil
}

func pprofHostGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isAllowedPprofHost(r.Host) {
			http.Error(w, "invalid host header", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func startPprofServer(ctx context.Context, addr string, port int) (stopFn func(), boundAddr string, err error) {
	ln, err := net.Listen("tcp", net.JoinHostPort(addr, strconv.Itoa(port)))
	if err != nil {
		return nil, "", fmt.Errorf("pprof listen: %w", err)
	}
	srv := &http.Server{
		Handler:           pprofHostGuard(http.DefaultServeMux),
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	tg := common.NewTaskGroup(ctx)
	tg.Go(func(_ context.Context) {
		_ = srv.Serve(ln)
	})
	return func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(shutCtx)
		cancel()
		tg.Stop()
	}, ln.Addr().String(), nil
}

// buildConfigFromArgs parses CLI flags, loads base config.json, and applies
// only explicitly set CLI flags.
func buildConfigFromArgs(args []string, stderr io.Writer) (*node.Config, *cliOptions, string, error) {
	var opts cliOptions
	fs := flag.NewFlagSet("znnd", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	bindFlags(fs, &opts)

	if err := fs.Parse(args); err != nil {
		return nil, nil, "", err
	}

	if opts.showHelp {
		if fs.NArg() > 0 {
			return nil, nil, "", fmt.Errorf("unexpected argument %q after --help", fs.Arg(0))
		}
		return nil, &opts, "help", nil
	}
	if opts.showVersion {
		return nil, &opts, "version", nil
	}

	subcmd := ""
	if fs.NArg() > 0 {
		subcmd = fs.Arg(0)
	}
	if subcmd == "rollback" {
		globalSet := make(map[string]bool)
		fs.Visit(func(f *flag.Flag) {
			globalSet[f.Name] = true
		})
		req, showHelp, err := parseRollbackArgs(opts, globalSet, fs.Args()[1:], stderr)
		if err != nil {
			return nil, nil, "", err
		}
		if showHelp {
			return nil, &opts, "rollback", nil
		}
		return req.cfg, &opts, "rollback", nil
	}
	if subcmd == "version" || subcmd == "license" || subcmd == "help" || subcmd == "h" {
		subFS := flag.NewFlagSet(subcmd, flag.ContinueOnError)
		subFS.SetOutput(stderr)
		subFS.Usage = func() {}
		if err := subFS.Parse(fs.Args()[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
			return nil, nil, "", err
		}
		if (subcmd == "help" || subcmd == "h") && subFS.NArg() > 0 {
			switch subFS.Arg(0) {
			case "rollback", "version", "license", "help", "h":
			default:
				return nil, nil, "", fmt.Errorf("unknown help topic %q", subFS.Arg(0))
			}
		}
		if subcmd == "h" {
			subcmd = "help"
		}
		return nil, &opts, subcmd, nil
	}
	if subcmd != "" {
		return nil, nil, "", fmt.Errorf("unknown subcommand %q (supported: rollback, version, license, help)", subcmd)
	}

	isSet := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) {
		isSet[f.Name] = true
	})

	dataOverride := ""
	if isSet["data"] {
		dataOverride = opts.dataPath
	}
	cfg, err := node.LoadConfig(opts.configPath, dataOverride)
	if err != nil {
		return nil, nil, "", err
	}
	applyExplicitFlags(cfg, &opts, isSet)
	if err := cfg.Validate(); err != nil {
		return nil, nil, "", err
	}
	return cfg, &opts, "", nil
}

func exitCodeForError(err error) int {
	if err == nil {
		return 0
	}
	if node.IsFatalStateError(err) {
		return 2
	}
	return 1
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var opts cliOptions
	fs := flag.NewFlagSet("znnd", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	bindFlags(fs, &opts)

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUsage(stdout, fs)
			return 0
		}
		printUsage(stderr, fs)
		return 1
	}

	if opts.showHelp {
		if fs.NArg() > 0 {
			_, _ = fmt.Fprintf(stderr, "error: unexpected argument %q after --help\n", fs.Arg(0))
			printUsage(stderr, fs)
			return 1
		}
		printUsage(stdout, fs)
		return 0
	}

	if opts.showVersion {
		_, _ = fmt.Fprintf(stdout, "znnd version %s (commit %s)\n", node.ResolveBuildVersion(Version), node.ResolveBuildCommit(Commit))
		return 0
	}

	if fs.NArg() > 0 {
		subcmd := fs.Arg(0)
		switch subcmd {
		case "rollback":
			globalSet := make(map[string]bool)
			fs.Visit(func(f *flag.Flag) {
				globalSet[f.Name] = true
			})
			req, showHelp, err := parseRollbackArgs(opts, globalSet, fs.Args()[1:], stderr)
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
				printRollbackUsage(stderr)
				return 1
			}
			if showHelp {
				printRollbackUsage(stdout)
				return 0
			}
			return runRollback(ctx, req, stdout, stderr)
		case "version", "license", "help", "h":
			subFS := flag.NewFlagSet(subcmd, flag.ContinueOnError)
			subFS.SetOutput(stderr)
			subFS.Usage = func() {}
			if err := subFS.Parse(fs.Args()[1:]); err != nil {
				if errors.Is(err, flag.ErrHelp) {
					printSubcommandHelp(stdout, fs, subcmd)
					return 0
				}
				printUsage(stderr, fs)
				return 1
			}
			switch subcmd {
			case "version":
				_, _ = fmt.Fprintf(stdout, "znnd version %s (commit %s)\n", node.ResolveBuildVersion(Version), node.ResolveBuildCommit(Commit))
			case "license":
				_, _ = fmt.Fprint(stdout, licenseText)
			case "help", "h":
				if subFS.NArg() > 0 {
					topic := subFS.Arg(0)
					switch topic {
					case "rollback", "version", "license", "help", "h":
						printSubcommandHelp(stdout, fs, topic)
						return 0
					default:
						_, _ = fmt.Fprintf(stderr, "No help topic for '%s'\n", topic)
						return 3
					}
				}
				printUsage(stdout, fs)
			}
			return 0
		default:
			_, _ = fmt.Fprintf(stderr, "error: unknown subcommand %q\n", subcmd)
			printUsage(stderr, fs)
			return 1
		}
	}

	cfg, parsedOpts, _, err := buildConfigFromArgs(args, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return exitCodeForError(err)
	}

	if cfg.Producer != nil && cfg.Producer.Password != "" {
		cfgFile := parsedOpts.configPath
		if cfgFile == "" {
			cfgFile = filepath.Join(cfg.DataPath, node.DefaultConfigFilename)
		} else {
			cfgFile = node.ExpandPath(cfgFile)
		}
		if fi, statErr := os.Stat(cfgFile); statErr == nil && fi.Mode().Perm()&0o077 != 0 {
			_, _ = fmt.Fprintf(stderr, "warning: config file %q containing Producer.Password has permissive mode %#o (recommend 0600)\n", cfgFile, fi.Mode().Perm())
		}
	}

	var stopPprof func()
	if parsedOpts.pprofEnable {
		var bound string
		stopPprof, bound, err = startPprofServer(ctx, parsedOpts.pprofAddr, parsedOpts.pprofPort)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		_, _ = fmt.Fprintf(stderr, "pprof listening on http://%s/debug/pprof/\n", bound)
		defer stopPprof()
	}

	n, err := node.New(cfg, node.Options{
		LogWriter: stderr,
		Version:   Version,
		Commit:    Commit,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return exitCodeForError(err)
	}
	if err := n.Start(ctx); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return exitCodeForError(err)
	}

	var fatalErr error
	select {
	case <-ctx.Done():
	case <-n.FatalDone():
		fatalErr = n.FatalError()
	}

	stopErr := n.Stop()
	if fatalErr != nil {
		_, _ = fmt.Fprintf(stderr, "fatal runtime error: %v\n", fatalErr)
		return exitCodeForError(fatalErr)
	}
	if stopErr != nil {
		_, _ = fmt.Fprintf(stderr, "shutdown error: %v\n", stopErr)
		return exitCodeForError(stopErr)
	}
	return 0
}

// setupSignalHandler wires the first SIGINT/SIGTERM into graceful context
// cancellation and a second signal received during graceful shutdown into an
// immediate forceExit(1) call (P7-21).
func setupSignalHandler(
	parent context.Context,
	sigCh <-chan os.Signal,
	stderr io.Writer,
	forceExit func(int),
) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	var once sync.Once
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		select {
		case <-done:
			return
		case sig := <-sigCh:
			if stderr != nil {
				_, _ = fmt.Fprintf(stderr, "received signal %v; shutting down gracefully (send again to force quit)\n", sig)
			}
			cancel()
		}
		select {
		case <-done:
			return
		case sig := <-sigCh:
			if stderr != nil {
				_, _ = fmt.Fprintf(stderr, "received second signal %v; forcing immediate exit\n", sig)
			}
			if forceExit != nil {
				forceExit(1)
			}
		}
	}()

	cleanup := func() {
		once.Do(func() {
			close(done)
			cancel()
			wg.Wait()
		})
	}
	return ctx, cleanup
}

func main() {
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	ctx, cleanupSignals := setupSignalHandler(context.Background(), sigCh, os.Stderr, os.Exit)
	rc := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	signal.Stop(sigCh)
	cleanupSignals()
	os.Exit(rc)
}
