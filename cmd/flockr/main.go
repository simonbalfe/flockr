package main

import (
	"fmt"
	"os"

	"github.com/simonbalfe/flockr/internal/skillfork"
)

func main() {
	if len(os.Args) < 3 || os.Args[1] != "skills" {
		fmt.Fprintln(os.Stderr, "usage: flockr skills fork|status|check|push|mark|hide")
		os.Exit(2)
	}
	cwd, err := os.Getwd()
	if err == nil {
		err = skillfork.Run(cwd, os.Args[2:], os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
