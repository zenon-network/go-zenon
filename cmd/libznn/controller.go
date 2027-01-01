// Command libznn builds the C-ABI shared library (-buildmode=c-shared)
// exporting RunNode, RunNodeWithConfig, and StopNode (spec/08 §4.2).
package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/zenon-network/go-zenon/internal/common"
	"github.com/zenon-network/go-zenon/internal/node"
)

// Build metadata, stamped into release libraries with -ldflags "-X
// main.Version=... -X main.Commit=..." and reported by stats.processInfo; the
// version is also announced to P2P peers. Other builds report what the Go
// toolchain recorded.
var (
	Version = node.DefaultVersion
	Commit  = node.DefaultCommit
)

// StoppedBanner is printed verbatim to stdout when StopNode finishes teardown
// of a running node (spec/08 §4.2).
const StoppedBanner = "znnd successfully stopped\n"

// Controller manages the singleton embedded Node lifecycle for libznn FFI
// callers without ever invoking os.Exit or crashing the host process.
type Controller struct {
	mu      sync.Mutex
	active  *node.Node
	cancel  context.CancelFunc
	watchTG *common.TaskGroup
	stdout  io.Writer
	stderr  io.Writer
}

func newController(stdout, stderr io.Writer) *Controller {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	return &Controller{stdout: stdout, stderr: stderr}
}

// RunDefault starts the node using the platform default configuration.
// Returns 0 on non-blocking start, 1 on already-running or failure.
func (c *Controller) RunDefault() (rc int) {
	defer func() {
		if r := recover(); r != nil {
			_, _ = fmt.Fprintf(c.stderr, "libznn: recovered panic in RunNode: %v\n", r)
			rc = 1
		}
	}()

	cfg, err := node.LoadConfig("", "")
	if err != nil {
		_, _ = fmt.Fprintf(c.stderr, "libznn: load default config: %v\n", err)
		return 1
	}
	return c.startWithConfig(cfg)
}

// RunWithConfigJSON overlays configJSON onto node.DefaultConfig() and starts
// the embedded node non-blockingly.
// Returns 0 on success, 1 on empty/bad JSON, already-running, or startup error
// without ever exiting the host process.
func (c *Controller) RunWithConfigJSON(configJSON string) (rc int) {
	defer func() {
		if r := recover(); r != nil {
			_, _ = fmt.Fprintf(c.stderr, "libznn: recovered panic in RunNodeWithConfig: %v\n", r)
			rc = 1
		}
	}()

	if strings.TrimSpace(configJSON) == "" {
		return 1
	}

	cfg := node.DefaultConfig()
	if err := node.OverlayConfigJSON(cfg, []byte(configJSON)); err != nil {
		_, _ = fmt.Fprintf(c.stderr, "libznn: invalid config JSON: %v\n", err)
		return 1
	}
	return c.startWithConfig(cfg)
}

func (c *Controller) startWithConfig(cfg *node.Config) int {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.active != nil {
		return 1
	}

	ctx, cancel := context.WithCancel(context.Background())
	n, err := node.New(cfg, node.Options{
		LogWriter: c.stderr,
		Version:   Version,
		Commit:    Commit,
	})
	if err != nil {
		cancel()
		_, _ = fmt.Fprintf(c.stderr, "libznn: node init failed: %v\n", err)
		return 1
	}
	if err := n.Start(ctx); err != nil {
		cancel()
		_, _ = fmt.Fprintf(c.stderr, "libznn: node start failed: %v\n", err)
		return 1
	}

	// Watch n.FatalDone() in a structured TaskGroup so any fail-stop runtime error
	// (ErrCanonicalStateUncertain / ErrUnknownActiveSpork) cleanly stops serving
	// instead of continuing to serve uncertain state (P7-21).
	watchTG := common.NewTaskGroup(ctx)
	watchTG.Go(func(watchCtx context.Context) {
		select {
		case <-watchCtx.Done():
			return
		case <-n.FatalDone():
			c.stopOnFatal(n)
		}
	})

	c.active = n
	c.cancel = cancel
	c.watchTG = watchTG
	return 0
}

func (c *Controller) stopOnFatal(target *node.Node) {
	defer func() {
		if r := recover(); r != nil {
			_, _ = fmt.Fprintf(c.stderr, "libznn: recovered panic in fatal watcher: %v\n", r)
		}
	}()

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.active != target {
		return
	}
	cancel := c.cancel
	defer func() {
		c.active = nil
		c.cancel = nil
		c.watchTG = nil
	}()
	_, _ = fmt.Fprintf(c.stderr, "libznn: fatal runtime node error; stopping node: %v\n", target.FatalError())
	if cancel != nil {
		cancel()
	}
	if err := target.Stop(); err != nil {
		_, _ = fmt.Fprintf(c.stderr, "libznn: node stop error after fatal error: %v\n", err)
	}
}

// Stop blocks until full reverse-topological teardown completes and prints
// "znnd successfully stopped\n". Idempotent safe no-op if already stopped.
// Holds c.mu across n.Stop() so concurrent StopNode() calls wait for full
// teardown and concurrent RunNodeWithConfig() calls cannot race against the
// closing flock/listeners (spec/08 §4.2).
func (c *Controller) Stop() {
	var watchTG *common.TaskGroup
	defer func() {
		if r := recover(); r != nil {
			_, _ = fmt.Fprintf(c.stderr, "libznn: recovered panic in StopNode: %v\n", r)
		}
		// Join the fatal-watcher TaskGroup strictly outside c.mu so a concurrent
		// stopOnFatal(n) racing with Stop() can never deadlock, even after a
		// recovered panic inside stopLocked (P7-24).
		if watchTG != nil {
			watchTG.Stop()
		}
	}()

	c.stopLocked(&watchTG)
}

func (c *Controller) stopLocked(watchTGOut **common.TaskGroup) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.active == nil {
		return
	}
	n := c.active
	cancel := c.cancel
	*watchTGOut = c.watchTG
	defer func() {
		c.active = nil
		c.cancel = nil
		c.watchTG = nil
	}()

	if cancel != nil {
		cancel()
	}
	if err := n.Stop(); err != nil {
		_, _ = fmt.Fprintf(c.stderr, "libznn: node stop error: %v\n", err)
	}
	_, _ = fmt.Fprint(c.stdout, StoppedBanner)
}

// IsRunning reports whether an embedded node instance is currently running.
func (c *Controller) IsRunning() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active != nil
}

func (c *Controller) activeNode() *node.Node {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active
}

func main() {}
