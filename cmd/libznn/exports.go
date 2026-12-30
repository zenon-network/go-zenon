package main

import "C"

import "os"

var defaultController = &Controller{
	stdout: os.Stdout,
	stderr: os.Stderr,
}

// RunNode starts a Zenon full node using the platform default configuration
// without blocking the host process (spec/08 §4.2).
//
//export RunNode
func RunNode() {
	_ = defaultController.RunDefault()
}

// RunNodeWithConfig starts a Zenon full node configured with configJSON
// without blocking the host process (spec/08 §4.2).
// Returns 0 on non-blocking start, or 1 on NULL, empty, invalid JSON,
// already-running, or startup failure without exiting the host process.
//
//export RunNodeWithConfig
func RunNodeWithConfig(configJSON *C.char) C.int {
	if configJSON == nil {
		return 1
	}
	return C.int(defaultController.RunWithConfigJSON(C.GoString(configJSON)))
}

// StopNode stops the active Zenon full node if running, blocking until full
// teardown completes and printing "znnd successfully stopped\n".
// Safe idempotent no-op when already stopped (spec/08 §4.2).
//
//export StopNode
func StopNode() {
	defaultController.Stop()
}
