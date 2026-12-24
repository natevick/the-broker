package main

import (
	"fmt"
	"os"
	"strings"

	"broker/internal/config"
	"broker/internal/hostexec"
	"broker/internal/jscompat"
	"broker/internal/op"
)

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "execprobe: "+format+"\n", a...)
	os.Exit(2)
}

func main() {
	args := os.Args[1:]
	refs := jscompat.NewObject()
	for len(args) >= 2 && args[0] == "--ref" {
		key, ref, ok := strings.Cut(args[1], "=")
		if !ok {
			fail("--ref wants KEY=REF")
		}
		refs.Set(key, ref)
		args = args[2:]
	}
	if len(args) < 2 || args[0] != "--" {
		fail("usage: execprobe [--ref KEY=REF]... -- command [args...]")
	}
	cwd, err := os.Getwd()
	if err != nil {
		fail("%v", err)
	}
	cfg, err := config.Load(os.LookupEnv, cwd, os.Getenv("HOME"))
	if err != nil {
		fail("%v", err)
	}
	if err := hostexec.EnsureEmptyCwd(cfg.PinnedCwd); err != nil {
		fail("%v", err)
	}
	host := hostexec.New(cfg, op.New(cfg, os.Environ(), os.Stderr), cfg.PinnedCwd)
	res, err := host.Exec(args[1:], hostexec.Options{Refs: refs, OpToken: os.Getenv("EXECPROBE_TOKEN"), OpAccount: os.Getenv("EXECPROBE_ACCOUNT")})
	if err != nil {
		fail("%v", err)
	}
	out := jscompat.NewObject()
	out.Set("exitCode", float64(res.ExitCode))
	out.Set("stdout", res.Stdout)
	out.Set("stderr", res.Stderr)
	text, err := jscompat.Marshal(out)
	if err != nil {
		fail("%v", err)
	}
	fmt.Println(text)
}
