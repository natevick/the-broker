package main

import (
	"os"

	"broker/internal/daemon"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == policyCheckCommand {
		os.Exit(policyCheck(os.Args[2:], os.Stdout, os.Stderr))
	}
	os.Exit(daemon.Main(os.Stdout, os.Stderr))
}
