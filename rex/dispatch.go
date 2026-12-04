package main

import (
	"context"
	"strings"
	"time"
)

type commandSpec struct {
	remote bool
	budget func(args []string) time.Duration
	caller time.Duration
	run    func(ctx context.Context, args []string, io streams) error
}

func fixedBudget(d time.Duration) func([]string) time.Duration {
	return func([]string) time.Duration { return d }
}

var commands = map[string]commandSpec{}

func register(name string, spec commandSpec) { commands[name] = spec }

func splitMachine(args []string) (machine string, rest []string, err error) {
	if len(args) == 0 || !strings.HasPrefix(args[0], "--machine") {
		return "", args, nil
	}
	if v, ok := strings.CutPrefix(args[0], "--machine="); ok {
		return checkMachineArg(v, args[1:])
	}
	if args[0] != "--machine" || len(args) < 2 {
		return "", nil, usagef("--machine needs a machine label")
	}
	return checkMachineArg(args[1], args[2:])
}

func checkMachineArg(m string, rest []string) (string, []string, error) {
	if !validMachine(m) {
		return "", nil, usagef("invalid machine label")
	}
	return m, rest, nil
}

func commandKey(args []string) (key string, rest []string) {
	for n := min(3, len(args)); n >= 1; n-- {
		candidate := strings.Join(args[:n], " ")
		if _, ok := commands[candidate]; ok {
			return candidate, args[n:]
		}
	}
	return "", args
}

func dispatch(ctx context.Context, args []string, io streams) error {
	machine, args, err := splitMachine(args)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return usagef("no command given; broker-rex implements the herdr CLI subset the broker uses")
	}
	if args[0] == "--version" && len(args) == 1 && machine == "" {
		return runVersion(ctx, io)
	}
	if args[0] == "rpc-stdin" && len(args) == 1 && machine == "" {
		return runRPCStdin(ctx, io)
	}
	key, rest := commandKey(args)
	if key == "" {
		return usagef("unknown command %q", cleanText(strings.Join(args[:min(2, len(args))], " ")))
	}
	spec := commands[key]
	if machine != "" {
		if !spec.remote {
			return usagef("--machine is not supported for %q", key)
		}
		return runRemote(ctx, machine, args, spec, io)
	}
	if spec.budget != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, spec.budget(rest))
		defer cancel()
	}
	return spec.run(ctx, rest, io)
}
