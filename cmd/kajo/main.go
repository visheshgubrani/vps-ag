// Command kajo is the kajo CLI and daemon.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/visheshgubrani/kajo/internal/cli"
	"github.com/visheshgubrani/kajo/internal/daemon"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Run(ctx, os.Args[1:], cli.SystemEnv(), daemon.Main)
	stop()
	os.Exit(code)
}
