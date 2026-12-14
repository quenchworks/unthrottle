// Command unthrottle finds Kubernetes containers throttled by their CPU limits; see internal/cli for the
// commands (agent, operator, version).
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/quenchworks/unthrottle/src/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Execute(ctx)
	stop()
	os.Exit(code)
}
