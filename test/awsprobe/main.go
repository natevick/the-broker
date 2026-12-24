package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"broker/internal/aws"
	"broker/internal/config"
	"broker/internal/hostexec"
	"broker/internal/jscompat"
	"broker/internal/op"
)

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "awsprobe: "+format+"\n", a...)
	os.Exit(2)
}

func object(pairs ...any) *jscompat.Object {
	out := jscompat.NewObject()
	for i := 0; i < len(pairs); i += 2 {
		out.Set(pairs[i].(string), pairs[i+1])
	}
	return out
}

func encode(o *jscompat.Object) string {
	text, err := jscompat.Marshal(o)
	if err != nil {
		fail("%v", err)
	}
	return text
}

func emit(pairs ...any) {
	fmt.Println(encode(object(pairs...)))
}

func loadConfig() *config.Config {
	cwd, err := os.Getwd()
	if err != nil {
		fail("%v", err)
	}
	cfg, err := config.Load(os.LookupEnv, cwd, os.Getenv("HOME"))
	if err != nil {
		fail("%v", err)
	}
	return cfg
}

func manager(cfg *config.Config) *aws.Manager {
	opts := aws.Options{
		ConfigFile:     cfg.AwsConfigFile,
		SSOCacheDir:    cfg.AwsSSOCacheDir,
		Bin:            cfg.AwsBin,
		TimeoutMs:      cfg.AwsTimeoutMs,
		LoginTimeoutMs: cfg.AwsLoginTimeout,
		Stderr:         os.Stderr,
	}
	if base := os.Getenv("AWSPROBE_OIDC_URL"); base != "" {
		opts.OIDCURL = func(string) (string, bool) { return base, true }
	}
	if base := os.Getenv("AWSPROBE_PORTAL_URL"); base != "" {
		opts.PortalURL = func(string) (string, bool) { return base, true }
	}
	return aws.New(opts)
}

func serveOIDC(dir string) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		fail("%v", err)
	}
	var mu sync.Mutex
	valid := "refresh-1"
	issued := 1
	logFile, err := os.OpenFile(dir+"/requests.jsonl", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		fail("%v", err)
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req := jscompat.NewObject()
		if parsed, err := jscompat.Parse(string(body)); err == nil {
			if o, ok := parsed.(*jscompat.Object); ok {
				req = o
			}
		}
		get := func(key string) any {
			v, _ := req.Get(key)
			return v
		}
		time.Sleep(300 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		presented, _ := get("refreshToken").(string)
		accepted := presented == valid
		line := encode(object("method", r.Method, "path", r.URL.Path, "contentType", r.Header.Get("Content-Type"), "refreshToken", presented, "accepted", accepted, "grantType", get("grantType"), "clientId", get("clientId")))
		_, _ = io.WriteString(logFile, line+"\n")
		w.Header().Set("Content-Type", "application/json")
		if !accepted {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		issued++
		valid = "refresh-" + strconv.Itoa(issued)
		_, _ = io.WriteString(w, encode(object("accessToken", "access-"+strconv.Itoa(issued), "expiresIn", float64(3600), "refreshToken", valid)))
	})
	if err := os.WriteFile(dir+"/port", []byte(strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)), 0o600); err != nil {
		fail("%v", err)
	}
	go func() {
		for {
			if _, err := os.Stat(dir + "/stop"); err == nil {
				os.Exit(0)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	_ = http.Serve(listener, handler)
}

func serveSSOPortal(dir string) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		fail("%v", err)
	}
	logFile, err := os.OpenFile(dir+"/portal-requests.jsonl", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		fail("%v", err)
	}
	var mu sync.Mutex
	read := func(name string) string {
		data, _ := os.ReadFile(dir + "/" + name)
		return strings.TrimSpace(string(data))
	}
	exists := func(name string) bool {
		_, err := os.Stat(dir + "/" + name)
		return err == nil
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get("x-amz-sso_bearer_token")
		want := read("expect-token")
		tokenOK := token != "" && (want == "" || token == want)
		mu.Lock()
		line := encode(object(
			"method", r.Method, "path", r.URL.Path, "role", r.URL.Query().Get("role_name"), "account", r.URL.Query().Get("account_id"),
			"tokenOK", tokenOK, "tokenInURL", token != "" && strings.Contains(r.URL.String(), token),
		))
		_, _ = io.WriteString(logFile, line+"\n")
		mu.Unlock()
		if exists("portal-hold") {
			_ = os.WriteFile(dir+"/portal-entered", nil, 0o600)
			for waited := 0; !exists("portal-release") && waited < 400; waited++ {
				time.Sleep(50 * time.Millisecond)
			}
		}
		if !tokenOK {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, encode(object("message", "The security token included in the request is invalid")))
			return
		}
		switch read("portal-mode") {
		case "403":
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, encode(object("message", "The bearer token "+token+" is not valid")))
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, "Internal error for "+token)
		default:
			creds, _ := os.ReadFile(dir + "/creds.json")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(creds)
		}
	})
	if err := os.WriteFile(dir+"/portal-port", []byte(strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)), 0o600); err != nil {
		fail("%v", err)
	}
	go func() {
		for {
			if exists("portal-stop") {
				os.Exit(0)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	_ = http.Serve(listener, handler)
}

func concurrently(n int, f func(i int)) {
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f(i)
		}()
	}
	wg.Wait()
}

func mintMany(cfg *config.Config, name string, n int) {
	mgr := manager(cfg)
	profile := mgr.ResolveProfile(name)
	if profile == nil {
		fail("no such profile %q", name)
	}
	var mu sync.Mutex
	ok, failed := 0, []any{}
	concurrently(n, func(int) {
		creds, err := mgr.MintFor(profile)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			failed = append(failed, err.Error())
			return
		}
		if creds != nil {
			ok++
		}
	})
	emit("ok", float64(ok), "failed", failed)
}

func runWithCredentials(cfg *config.Config, name string, command []string) {
	mgr := manager(cfg)
	profile := mgr.ResolveProfile(name)
	if profile == nil {
		fail("no such profile %q", name)
	}
	creds, err := mgr.MintFor(profile)
	if err != nil {
		fail("%v", err)
	}
	if err := hostexec.EnsureEmptyCwd(cfg.PinnedCwd); err != nil {
		fail("%v", err)
	}
	host := hostexec.New(cfg, op.New(cfg, os.Environ(), os.Stderr), cfg.PinnedCwd)
	res, err := host.Exec(command, hostexec.Options{Env: creds})
	if err != nil {
		fail("%v", err)
	}
	emit("exitCode", float64(res.ExitCode), "stdout", res.Stdout, "stderr", res.Stderr)
}

func loginMany(cfg *config.Config, name string, n int, delivered string) {
	mgr := manager(cfg)
	session := mgr.ResolveSSOSession(name)
	if session == nil {
		fail("no such session %q", name)
	}
	var mu sync.Mutex
	var results []any
	concurrently(n, func(int) {
		res := mgr.SSOLogin(session, func(code aws.DeviceCode) error {
			line := encode(object("verificationUrl", code.VerificationURL, "userCode", code.UserCode))
			f, err := os.OpenFile(delivered, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = io.WriteString(f, line+"\n")
			return err
		})
		var expires any
		if res.ExpiresAt != nil {
			expires = *res.ExpiresAt
		}
		mu.Lock()
		results = append(results, object("refreshed", res.Refreshed, "exitCode", float64(res.ExitCode), "message", res.Message, "expiresAt", expires))
		mu.Unlock()
	})
	emit("results", results)
}

func count(args []string, at int) int {
	if len(args) <= at {
		return 1
	}
	n, err := strconv.Atoi(args[at])
	if err != nil || n < 1 {
		fail("bad count %q", args[at])
	}
	return n
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		fail("usage: awsprobe oidc <dir> | portal <dir> | mint <profile> [n] | run <profile> -- cmd... | login <session> <n> <delivered-file>")
	}
	switch args[0] {
	case "oidc":
		if len(args) != 2 {
			fail("usage: awsprobe oidc <dir>")
		}
		serveOIDC(args[1])
	case "portal":
		if len(args) != 2 {
			fail("usage: awsprobe portal <dir>")
		}
		serveSSOPortal(args[1])
	case "mint":
		if len(args) < 2 {
			fail("usage: awsprobe mint <profile> [n]")
		}
		mintMany(loadConfig(), args[1], count(args, 2))
	case "run":
		if len(args) < 4 || args[2] != "--" {
			fail("usage: awsprobe run <profile> -- command [args...]")
		}
		runWithCredentials(loadConfig(), args[1], args[3:])
	case "login":
		if len(args) != 4 {
			fail("usage: awsprobe login <session> <n> <delivered-file>")
		}
		loginMany(loadConfig(), args[1], count(args, 2), args[3])
	default:
		fail("unknown subcommand %q", strings.TrimSpace(args[0]))
	}
}
