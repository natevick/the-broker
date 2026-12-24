package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"broker/internal/jscompat"
	"broker/internal/platform"
	"broker/internal/session"
)

const (
	socketMode   = 0o666
	ioLimit      = 15 * time.Second
	goByte       = 'g'
	fakeClaude   = "claude"
	socketName   = "s.sock"
	claimName    = "claim.json"
	leafName     = "sessionprobe"
	leafArgument = "leaf"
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
		fail("cannot encode: %v", err)
	}
	fmt.Println(text)
}

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "sessionprobe: "+format+"\n", a...)
	os.Exit(2)
}

func main() {
	if filepath.Base(os.Args[0]) == fakeClaude {
		claude()
		return
	}
	if len(os.Args) < 3 {
		fail("usage: sessionprobe serve <socket> <uid> <count> | sessionprobe leaf <socket> <claim-file>")
	}
	switch os.Args[1] {
	case "serve":
		if len(os.Args) != 5 {
			fail("usage: sessionprobe serve <socket> <uid> <count>")
		}
		uid, err := strconv.ParseUint(os.Args[3], 10, 32)
		if err != nil {
			fail("uid: %v", err)
		}
		count, err := strconv.Atoi(os.Args[4])
		if err != nil {
			fail("count: %v", err)
		}
		serve(os.Args[2], uid, count)
	case leafArgument:
		if len(os.Args) != 4 {
			fail("usage: sessionprobe leaf <socket> <claim-file>")
		}
		leaf(os.Args[2], os.Args[3])
	default:
		fail("unknown mode %q", os.Args[1])
	}
}

func claude() {
	dir := filepath.Dir(os.Args[0])
	cmd := exec.Command(filepath.Join(dir, leafName), leafArgument, filepath.Join(dir, socketName), filepath.Join(dir, claimName))
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		fail("leaf: %v", err)
	}
}

func claimOf(line []byte) session.Claim {
	parsed, err := jscompat.Parse(jscompat.DecodeUTF8(line))
	if err != nil {
		return session.Claim{}
	}
	o, ok := parsed.(*jscompat.Object)
	if !ok {
		return session.Claim{}
	}
	claim := session.Claim{}
	claim.Session, _ = o.Get("session")
	claim.HerdrPane, _ = o.Get("herdrPane")
	return claim
}

func serve(path string, uid uint64, count int) {
	sys := platform.Current()
	ln, err := net.Listen("unix", path)
	if err != nil {
		fail("listen: %v", err)
	}
	if err := os.Chmod(path, socketMode); err != nil {
		fail("chmod: %v", err)
	}
	tracker := session.NewTracker(session.Options{ExpectedUIDs: []uint64{uid}})
	boot, bootErr := sys.BootID()
	emit(object("event", "ready"))
	for i := 0; i < count; i++ {
		conn, err := ln.Accept()
		if err != nil {
			fail("accept: %v", err)
		}
		peer, peerErr := sys.PeerCred(conn)
		arrival, arriveErr := sys.Arrive()
		if arriveErr != nil {
			fail("arrive: %v", arriveErr)
		}
		_ = conn.SetReadDeadline(time.Now().Add(ioLimit))
		line, err := bufio.NewReader(conn).ReadBytes('\n')
		if err != nil {
			fail("claim: %v", err)
		}
		resolved := tracker.Observe(peer, peerErr, claimOf(line), arrival)
		result := object(
			"event", "resolved",
			"peerPid", float64(peer.PID),
			"peerUid", float64(peer.UID),
			"status", string(resolved.Match.Status),
			"id", resolved.Label.ID,
			"claims", resolved.Label.Claims,
			"bootOK", bootErr == nil,
		)
		if id := resolved.Match.Identity; id != nil {
			result.Set("identityPid", float64(id.Pid))
			result.Set("bootMatches", id.BootID == boot)
		}
		emit(result)
		if _, err := conn.Write([]byte{goByte}); err != nil {
			fail("signal leaf: %v", err)
		}
		_ = conn.Close()
	}
	_ = ln.Close()
	_ = os.Remove(path)
	emit(object("event", "done"))
}

func leaf(path, claimFile string) {
	claim, err := os.ReadFile(claimFile)
	if err != nil {
		fail("claim file: %v", err)
	}
	conn, err := net.DialTimeout("unix", path, ioLimit)
	if err != nil {
		fail("dial: %v", err)
	}
	if _, err := conn.Write(append(claim, '\n')); err != nil {
		fail("send claim: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(ioLimit))
	one := make([]byte, 1)
	if _, err := io.ReadFull(conn, one); err != nil {
		fail("waiting for the server: %v", err)
	}
	_ = conn.Close()
	emit(object("pid", float64(os.Getpid()), "ppid", float64(os.Getppid()), "uid", float64(os.Getuid())))
}
