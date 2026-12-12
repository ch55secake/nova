package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/ch55secake/nova/internal/worker"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "nova-worker:", err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) == 2 && os.Args[1] == "run" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGPIPE)
		defer stop()
		return worker.Serve(ctx, os.Stdin, os.Stdout)
	}
	hello := worker.Hello{
		Protocol: worker.Protocol,
		Platform: runtime.GOOS + "/" + runtime.GOARCH,
		Capacity: worker.Measure(),
	}
	return json.NewEncoder(os.Stdout).Encode(hello)
}
