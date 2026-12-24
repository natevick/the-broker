package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	"broker/internal/jscompat"
	"broker/internal/platform"
)

const (
	socketMode   = 0o666
	connectLimit = 10 * time.Second
	goByte       = 'g'
)

func object(pairs ...any) *jscompat.Object {
	o := jscompat.NewObject()
	for i := 0; i < len(pairs); i += 2 {
		o.Set(pairs[i].(string), pairs[i+1])
	}
	return o
}

func emit(o *jscompat.Object) {
	text, err := jscompat.Marshal(o)
	if err != nil {
		fmt.Fprintln(os.Stderr, "peerprobe: cannot encode:", err)
		os.Exit(2)
	}
	fmt.Println(text)
}

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "peerprobe: "+format+"\n", a...)
	os.Exit(2)
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func numbers[T ~int | ~uint32](values []T) []any {
	out := []any{}
	for _, v := range values {
		out = append(out, float64(v))
	}
	return out
}

func stringList(values []string) []any {
	out := []any{}
	for _, v := range values {
		out = append(out, v)
	}
	return out
}

func main() {
	if len(os.Args) < 3 {
		fail("usage: peerprobe serve <socket> | peerprobe connect <socket> [args...]")
	}
	switch os.Args[1] {
	case "serve":
		serve(os.Args[2])
	case "connect":
		connect(os.Args[2])
	default:
		fail("unknown mode %q", os.Args[1])
	}
}

func peerObject(peer platform.Peer, err error) *jscompat.Object {
	return object("err", errText(err), "pid", float64(peer.PID), "uid", float64(peer.UID), "gid", float64(peer.GID), "groups", numbers(peer.Groups))
}

func serve(path string) {
	sys := platform.Current()
	ln, err := net.Listen("unix", path)
	if err != nil {
		fail("listen: %v", err)
	}
	if err := os.Chmod(path, socketMode); err != nil {
		fail("chmod: %v", err)
	}
	before, err := sys.Arrive()
	if err != nil {
		fail("arrive: %v", err)
	}
	emit(object("event", "ready"))
	conn, err := ln.Accept()
	if err != nil {
		fail("accept: %v", err)
	}
	peer, peerErr := sys.PeerCred(conn)
	snap, snapErr := sys.Snapshot(peer.PID)
	after, afterErr := sys.Arrive()
	boot, bootErr := sys.BootID()
	accepted := object(
		"peer", peerObject(peer, peerErr),
		"boot", object("err", errText(bootErr), "id", boot),
		"arrive", object("err", errText(afterErr)),
	)
	if snapErr == nil && afterErr == nil {
		accepted.Set("snapshot", object(
			"err", "",
			"pid", float64(snap.PID),
			"comm", snap.Comm,
			"ppid", float64(snap.PPID),
			"exe", snap.Exe,
			"argv", stringList(snap.Argv),
			"argvExact", snap.ArgvExact,
			"coversBefore", before.Covers(snap.StartTime),
			"coversAfter", after.Covers(snap.StartTime),
		))
	} else {
		accepted.Set("snapshot", object("err", errText(snapErr)))
	}
	if _, err := conn.Write([]byte{goByte}); err != nil {
		fail("signal client: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(connectLimit))
	if _, err := io.Copy(io.Discard, conn); err != nil {
		fail("waiting for the client to close: %v", err)
	}
	latePeer, lateErr := sys.PeerCred(conn)
	emit(object("event", "done", "accepted", accepted, "late", peerObject(latePeer, lateErr)))
	_ = conn.Close()
	_ = ln.Close()
	_ = os.Remove(path)
}

func connect(path string) {
	conn, err := net.DialTimeout("unix", path, connectLimit)
	if err != nil {
		fail("dial: %v", err)
	}
	exe, _ := os.Executable()
	exe, _ = filepath.EvalSymlinks(exe)
	groups, _ := os.Getgroups()
	boot, bootErr := platform.Current().BootID()
	emit(object(
		"pid", float64(os.Getpid()),
		"ppid", float64(os.Getppid()),
		"uid", float64(os.Getuid()),
		"gid", float64(os.Getegid()),
		"groups", numbers(groups),
		"exe", exe,
		"argv", stringList(os.Args),
		"boot", boot,
		"bootErr", errText(bootErr),
	))
	_ = conn.SetReadDeadline(time.Now().Add(connectLimit))
	one := make([]byte, 1)
	if _, err := io.ReadFull(conn, one); err != nil {
		fail("waiting for the server: %v", err)
	}
	_ = conn.Close()
}
