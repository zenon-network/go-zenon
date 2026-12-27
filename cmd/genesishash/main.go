package main

import (
	"fmt"
	"io"
	"os"

	"github.com/zenon-network/go-zenon-v1/internal/genesis"
)

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		_, _ = fmt.Fprintln(stderr, "usage: genesishash <genesis.json>")
		return 2
	}

	cfg, err := genesis.LoadGenesisFile(args[0])
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}

	res, err := genesis.BuildGenesis(cfg)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}

	_, _ = fmt.Fprintf(stdout, "%s\n", res.GenesisHash.String())
	return 0
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
