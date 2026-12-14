package main

import (
	"context"
	"os"

	"github.com/infimium-ai/infimium-agent/rdt"
	"github.com/infimium-ai/infimium-agent/rdt/internal/cli"
)

func main() {
	code := cli.Run(context.Background(), os.Args[1:], rdt.DistFS(), os.Stdin, os.Stdout, os.Stderr)
	os.Exit(code)
}
