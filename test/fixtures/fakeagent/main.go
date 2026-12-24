//go:build ignore

package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

const (
	pasteStart = "\x1b[200~"
	pasteEnd   = "\x1b[201~"
)

var mouseOn bool

func winsize() (rows, cols uint16) {
	var ws [4]uint16
	syscall.Syscall(syscall.SYS_IOCTL, 0, syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws)))
	return ws[0], ws[1]
}

func osc(body string) { fmt.Printf("\x1b]7501;%s\x1b\\", body) }

func stateOSC(state string) string {
	if state == "blocked" {
		msg := base64.StdEncoding.EncodeToString([]byte("Do you trust the files in this folder?"))
		return "state=blocked:kind=permission:app=claude-code:msg=" + msg
	}
	return "state=" + state + ":app=claude-code"
}

func termiosRequests() (get, set uintptr) {
	if runtime.GOOS == "darwin" {
		return 0x40487413, 0x80487414
	}
	return 0x5401, 0x5402
}

func raw() func() {
	get, set := termiosRequests()
	var t syscall.Termios
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, 0, get, uintptr(unsafe.Pointer(&t))); e != 0 {
		return func() {}
	}
	saved := t
	t.Lflag &^= syscall.ECHO | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	t.Iflag &^= syscall.ICRNL | syscall.IXON | syscall.INLCR
	t.Oflag &^= syscall.OPOST
	t.Cc[syscall.VMIN], t.Cc[syscall.VTIME] = 1, 0
	syscall.Syscall(syscall.SYS_IOCTL, 0, set, uintptr(unsafe.Pointer(&t)))
	return func() { syscall.Syscall(syscall.SYS_IOCTL, 0, set, uintptr(unsafe.Pointer(&saved))) }
}

// awaitEnter appends every byte it receives to REXFAKE_KEYLOG, when that is
// set, so a test can prove that nothing was typed at a waiting question.
func awaitEnter() {
	buf := make([]byte, 1)
	for {
		_, err := os.Stdin.Read(buf)
		if path := os.Getenv("REXFAKE_KEYLOG"); err == nil && path != "" {
			if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
				f.Write(buf)
				f.Close()
			}
		}
		if err != nil || buf[0] == '\r' {
			return
		}
	}
}

// trustDialog imitates Claude Code's folder-trust question: "No, exit" is
// selected first, the arrow keys move the selection and Enter confirms it.
// A deaf dialog ignores the arrow keys, so "No, exit" stays selected.
func trustDialog(deaf bool) (trusted bool) {
	draw := func() {
		marks := [2]string{"❯", " "}
		if trusted {
			marks = [2]string{" ", "❯"}
		}
		fmt.Printf(" Quick safety check: Is this a project you created or one you trust?\r\n %s No, exit\r\n %s Yes, I trust this folder\r\n Enter to confirm · Esc to cancel\r\n", marks[0], marks[1])
	}
	draw()
	var seq []byte
	buf := make([]byte, 1)
	for {
		if _, err := os.Stdin.Read(buf); err != nil {
			return false
		}
		if buf[0] == '\r' {
			return trusted
		}
		seq = append(seq, buf[0])
		if deaf {
			continue
		}
		switch {
		case bytes.HasSuffix(seq, []byte("\x1b[B")):
			trusted, seq = true, nil
			draw()
		case bytes.HasSuffix(seq, []byte("\x1b[A")):
			trusted, seq = false, nil
			draw()
		}
	}
}

func logLine(line []byte) {
	path := os.Getenv("REXFAKE_LOG")
	if path == "" {
		return
	}
	if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		fmt.Fprintf(f, "%s\n", base64.StdEncoding.EncodeToString(line))
		f.Close()
	}
}

func main() {
	defer raw()()
	mode := os.Getenv("REXFAKE_MODE")
	if title := os.Getenv("REXFAKE_TITLE"); title != "" {
		fmt.Printf("\x1b]0;%s\x07", title)
	}
	fmt.Print("\x1b[?2004h")
	switch mode {
	case "crash":
		os.Exit(1)
	case "blocked":
		osc(stateOSC("blocked"))
		fmt.Print("Trust this folder? press Enter\r\n")
		awaitEnter()
		osc(stateOSC("idle"))
	case "trust", "trustdeaf", "trustexit":
		osc(stateOSC("blocked"))
		if !trustDialog(mode == "trustdeaf") {
			osc("state=clear")
			return
		}
		if mode == "trustexit" {
			fmt.Print("No conversation found with that session ID\r\n")
			osc("state=clear")
			return
		}
		osc(stateOSC("idle"))
	case "slow":
		ms, _ := strconv.Atoi(os.Getenv("REXFAKE_DELAY_MS"))
		time.Sleep(time.Duration(ms) * time.Millisecond)
		osc(stateOSC("idle"))
	case "silent":
	default:
		osc(stateOSC("idle"))
	}
	fmt.Print("fake agent ready\r\n")
	loop(mode)
}

func loop(mode string) {
	var buf []byte
	chunk := make([]byte, 4096)
	for {
		n, err := os.Stdin.Read(chunk)
		if err != nil {
			return
		}
		if mouseOn && bytes.HasPrefix(chunk[:n], []byte("\x1b[<")) {
			fmt.Printf("mouse:%x\r\n", chunk[:n])
			continue
		}
		for _, b := range chunk[:n] {
			buf = append(buf, b)
			inPaste := bytes.LastIndex(buf, []byte(pasteStart)) > bytes.LastIndex(buf, []byte(pasteEnd))
			if b != '\r' || inPaste {
				continue
			}
			line := bytes.ReplaceAll(bytes.ReplaceAll(buf[:len(buf)-1], []byte(pasteStart), nil), []byte(pasteEnd), nil)
			buf = nil
			logLine(line)
			if exit := submit(mode, string(line)); exit {
				return
			}
		}
	}
}

func submit(mode, line string) (exit bool) {
	switch {
	case line == "/exit":
		osc("state=clear")
		return true
	case line == "/size":
		rows, cols := winsize()
		fmt.Printf("size:%d %d\r\n", rows, cols)
		return false
	case line == "/mouse":
		mouseOn = true
		fmt.Print("\x1b[?1000h\x1b[?1006hmouse:on\r\n")
		return false
	case len(line) > 7 && line[:7] == "/state ":
		osc(stateOSC(line[7:]))
		fmt.Printf("state:%s\r\n", line[7:])
		return false
	}
	if mode != "silent" {
		osc(stateOSC("working"))
	}
	fmt.Printf("got:%d bytes\r\n", len(line))
	if mode != "silent" {
		osc(stateOSC("idle"))
	}
	return false
}
