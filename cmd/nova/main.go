package main

import (
	"fmt"
	"os"
)

const usage = "Usage: nova [--help | --version]"

func main() {
	args := os.Args[1:]
	switch {
	case len(args) == 0, len(args) == 1 && (args[0] == "--help" || args[0] == "-h"):
		fmt.Println(usage)
	case len(args) == 1 && args[0] == "--version":
		fmt.Println("nova dev")
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
}
