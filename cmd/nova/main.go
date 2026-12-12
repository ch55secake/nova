package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/ch55secake/nova/internal/cli"
)

var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := cli.New(version).ExecuteContext(ctx)
	if ctx.Err() != nil {
		os.Exit(130)
	}
	stop()
	if err != nil {
		var exit cli.ExitCode
		if errors.As(err, &exit) {
			os.Exit(int(exit))
		}
		fmt.Fprintln(os.Stderr, "nova:", err)
		os.Exit(1)
	}
}
