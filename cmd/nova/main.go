package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/ch55secake/nova/internal/agent"
	"github.com/ch55secake/nova/internal/cli"
)

var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	args, err := agent.Dispatch(ctx, os.Args)
	if err == nil {
		cmd := cli.New(version)
		cmd.SetArgs(args)
		err = cmd.ExecuteContext(ctx)
	}
	code, err := cli.ExitStatus(ctx, err)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "nova:", err)
	}
	os.Exit(code)
}
