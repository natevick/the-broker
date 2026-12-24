package daemon

import (
	"io"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"broker/internal/jscompat"
	"broker/internal/platform"
)

const rawPostScript = `import os, socket, sys
s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
s.settimeout(30)
s.connect(sys.argv[1])
body = b'{}'
s.sendall(b'POST /exec HTTP/1.1\r\nHost: localhost\r\nContent-Length: 2\r\nConnection: close\r\n\r\n' + body)
data = b''
while True:
    chunk = s.recv(4096)
    if not chunk:
        break
    data += chunk
print(os.getpid())
print(data.decode())
`

func TestAnHTTPRequestOnAUnixSocketCarriesTheClientsPidAndTheResponseIsReadable(t *testing.T) {
	path := filepath.Join(shortDir(t), "h")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ConnContext: connContext(platform.Current()), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		caller, _ := CallerFrom(r.Context())
		text, _ := jscompat.Marshal(object("pid", float64(caller.Peer.PID), "body", string(body)))
		_, _ = io.WriteString(w, text)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	out, err := exec.Command("python3", "-I", "-c", rawPostScript, path).Output()
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	first, response, _ := strings.Cut(string(out), "\n")
	pid, err := strconv.Atoi(first)
	if err != nil {
		t.Fatalf("client printed %q", out)
	}
	if !strings.Contains(response, `{"pid":`+strconv.Itoa(pid)+`,"body":"{}"}`) {
		t.Errorf("peercred on an HTTP unix socket still returns the client and the response is readable: client %d, response %q", pid, response)
	}
}
