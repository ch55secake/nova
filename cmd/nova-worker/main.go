package main

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"

	"github.com/ch55secake/nova/internal/worker"
)

func main() {
	hello := worker.Hello{
		Protocol: worker.Protocol,
		Platform: runtime.GOOS + "/" + runtime.GOARCH,
	}
	if err := json.NewEncoder(os.Stdout).Encode(hello); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
