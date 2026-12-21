package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/lonegunmanb/erya/internal/cli"
)

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := cli.ExecuteContext(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	return cli.ExitCode(err)
}
