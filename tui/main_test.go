package main

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	spawnFocus = func(func()) {}
	for _, name := range []string{"REX_BLOCK", "BROKER_REX_BIN"} {
		os.Unsetenv(name)
	}
	os.Exit(m.Run())
}
