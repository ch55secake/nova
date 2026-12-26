package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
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
	if len(os.Args) == 2 && os.Args[1] == "storage" {
		var req worker.StorageRequest
		if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
			return err
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		report, err := worker.Storage(context.Background(), filepath.Join(home, ".nova"), req)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(report)
	}
	if len(os.Args) == 2 && (os.Args[1] == "run" || os.Args[1] == "batch" || os.Args[1] == "connect") {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGPIPE)
		defer stop()
		if os.Args[1] == "batch" {
			return worker.ServeBatch(ctx, os.Stdin, os.Stdout)
		}
		if os.Args[1] == "connect" {
			if err := greet(); err != nil {
				return err
			}
		}
		return worker.Serve(ctx, os.Stdin, os.Stdout)
	}
	return greet()
}

func greet() error {
	hello := worker.Hello{
		Protocol: worker.Protocol,
		Platform: runtime.GOOS + "/" + runtime.GOARCH,
		Capacity: worker.Measure(),
	}
	return json.NewEncoder(os.Stdout).Encode(hello)
}
