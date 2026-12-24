package main

import (
	"fmt"
	"os"
	"strconv"
	"syscall"
	"time"

	"broker/internal/jscompat"
)

const releaseWait = 60 * time.Second

func object(pairs ...any) *jscompat.Object {
	o := jscompat.NewObject()
	for i := 0; i < len(pairs); i += 2 {
		o.Set(pairs[i].(string), pairs[i+1])
	}
	return o
}

func strings(list []string) []any {
	out := make([]any, len(list))
	for i, s := range list {
		out[i] = s
	}
	return out
}

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: execchild <ready-file> <release-file> [args...]")
		os.Exit(2)
	}
	ready, release := os.Args[1], os.Args[2]
	cwd, _ := os.Getwd()
	var dot syscall.Stat_t
	if err := syscall.Stat(".", &dot); err != nil {
		fmt.Fprintln(os.Stderr, "execchild: cannot stat the working directory:", err)
		os.Exit(2)
	}
	mask := syscall.Umask(0)
	syscall.Umask(mask)
	report := object(
		"pid", float64(os.Getpid()),
		"uid", float64(os.Getuid()),
		"cwd", cwd,
		"cwdDev", float64(dot.Dev),
		"cwdIno", float64(dot.Ino),
		"umask", fmt.Sprintf("%04o", mask),
		"argv", strings(os.Args),
		"env", strings(os.Environ()),
	)
	text, err := jscompat.Marshal(report)
	if err != nil {
		os.Exit(2)
	}
	tmp := ready + ".tmp"
	if err := os.WriteFile(tmp, []byte(text), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "execchild: cannot write the ready file:", err)
		os.Exit(2)
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		os.Exit(2)
	}
	if err := os.Rename(tmp, ready); err != nil {
		os.Exit(2)
	}
	deadline := time.Now().Add(releaseWait)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(release); err == nil {
			fmt.Println("released pid " + strconv.Itoa(os.Getpid()))
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	fmt.Fprintln(os.Stderr, "execchild: never released")
	os.Exit(3)
}
