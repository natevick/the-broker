package daemon

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"broker/internal/jscompat"
)

type timeouts struct{ header, body, idle time.Duration }

var nodeTimeouts = timeouts{header: 60 * time.Second, body: 300 * time.Second, idle: 5 * time.Second}

const (
	headerBytes    = 12 << 10
	acceptRetryMin = 5 * time.Millisecond
	acceptRetryMax = time.Second
)

func execHTTPServer(handler http.Handler, limit timeouts) *http.Server {
	return &http.Server{
		Handler:                      bodyDeadline(handler, limit),
		ReadHeaderTimeout:            limit.header,
		IdleTimeout:                  limit.idle,
		MaxHeaderBytes:               headerBytes,
		DisableGeneralOptionsHandler: true,
	}
}

func bodyDeadline(next http.Handler, limit timeouts) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Body == http.NoBody {
			next.ServeHTTP(w, req)
			return
		}
		conn := http.NewResponseController(w)
		_ = conn.SetReadDeadline(time.Now().Add(limit.body))
		next.ServeHTTP(w, req)
		_ = conn.SetReadDeadline(time.Now().Add(limit.idle))
	})
}

func readBody(w http.ResponseWriter, req *http.Request, limit int64) ([]byte, error) {
	return io.ReadAll(http.MaxBytesReader(w, req.Body, limit))
}

func sendError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		sendTooLarge(w, tooLargeText(tooLarge.Limit))
		return
	}
	status := http.StatusInternalServerError
	if errors.Is(err, os.ErrDeadlineExceeded) {
		status = http.StatusRequestTimeout
	}
	sendJSON(w, status, object("error", err.Error()))
}

func parseBody(raw []byte) (any, error) { return jscompat.Parse(jscompat.DecodeUTF8(raw)) }

func acceptAll(ln net.Listener, stderr io.Writer, handle func(net.Conn)) {
	wait := time.Duration(0)
	for {
		conn, err := ln.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			wait = min(max(2*wait, acceptRetryMin), acceptRetryMax)
			fmt.Fprintf(stderr, "[pane] accept failed, trying again in %v: %v\n", wait, err)
			time.Sleep(wait)
			continue
		}
		wait = 0
		go handle(conn)
	}
}
