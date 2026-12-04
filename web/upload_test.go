package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type uploadCall struct {
	Rel  string
	Size int64
	Body []byte
}

type fakeUploadRunner struct {
	mu     sync.Mutex
	calls  []uploadCall
	script func(ctx context.Context, rel string, size int64, body io.Reader) (string, string, error)
}

func (f *fakeUploadRunner) Upload(ctx context.Context, rel string, size int64, body io.Reader) (string, string, error) {
	if f.script != nil {
		f.mu.Lock()
		f.calls = append(f.calls, uploadCall{Rel: rel, Size: size})
		f.mu.Unlock()
		return f.script(ctx, rel, size, body)
	}
	data, err := io.ReadAll(body)
	f.mu.Lock()
	f.calls = append(f.calls, uploadCall{Rel: rel, Size: size, Body: data})
	f.mu.Unlock()
	if err != nil {
		return "", "", err
	}
	return "/home/agent/" + rel + "\n", "", nil
}

func (f *fakeUploadRunner) seen() []uploadCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]uploadCall(nil), f.calls...)
}

func (cf *chatFixture) uploadTo(name, ctype string, body []byte, opts ...reqOpt) *httptest.ResponseRecorder {
	cf.t.Helper()
	target := "/api/chat/upload"
	if name != "" {
		target += "?name=" + url.QueryEscape(name)
	}
	return cf.post(target, body, append([]reqOpt{withHeader("Content-Type", ctype), cf.cookie}, opts...)...)
}

func withLength(n int64) reqOpt { return func(r *http.Request) { r.ContentLength = n } }

var uploadRelShape = regexp.MustCompile(`^web-uploads/20261018/[0-9a-f]{8}-[A-Za-z0-9._-]+$`)

func TestUploadStoresTheExactBytesAndAnswersWithTheAbsolutePath(t *testing.T) {
	cf := newChatFixture(t, answers())
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0, 1, 2, 255}, 1000)...)
	rec := cf.uploadTo("Screen Shot (1).png", "image/png", png)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	file := decodeBody(t, rec)["file"].(map[string]any)
	calls := cf.upload.seen()
	if len(calls) != 1 || !bytes.Equal(calls[0].Body, png) || calls[0].Size != int64(len(png)) {
		t.Fatalf("the runner did not receive exactly the bytes sent: %d calls", len(calls))
	}
	rel := calls[0].Rel
	if !uploadRelShape.MatchString(rel) || !strings.HasSuffix(rel, "-Screen_Shot__1_.png") {
		t.Fatalf("stored name %q", rel)
	}
	if file["path"] != "/home/agent/"+rel || file["name"] != "Screen Shot (1).png" || file["size"] != float64(len(png)) || file["type"] != "image/png" {
		t.Fatalf("%v", file)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatal(got)
	}
	logs := cf.logs.String()
	for _, want := range []string{"action=chat-upload", "credential=credTEST", "name=Screen_Shot__1_.png", "size=4008", "result=ok"} {
		if !strings.Contains(logs, want) {
			t.Errorf("log lacks %q:\n%s", want, logs)
		}
	}
}

func TestUploadNeedsAnUnlockedSessionAndTheForgeryHeadersAndChatToBeOn(t *testing.T) {
	cf := newChatFixture(t, answers())
	body := []byte("data")
	if rec := cf.post("/api/chat/upload", body, withHeader("Content-Type", "text/plain")); rec.Code != http.StatusUnauthorized {
		t.Errorf("locked: %d", rec.Code)
	}
	for name, opt := range map[string]reqOpt{
		"no request header": withoutHeader("X-Broker-Web"),
		"wrong origin":      withHeader("Origin", "https://evil.example"),
		"cross site":        withHeader("Sec-Fetch-Site", "cross-site"),
		"same site":         withHeader("Sec-Fetch-Site", "same-site"),
		"no fetch site":     withoutHeader("Sec-Fetch-Site"),
	} {
		if rec := cf.uploadTo("a.txt", "text/plain", body, opt); rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	if rec := cf.get("/api/chat/upload", cf.cookie); rec.Code == http.StatusOK {
		t.Errorf("GET: %d", rec.Code)
	}
	if n := len(cf.upload.seen()); n != 0 {
		t.Fatalf("a refused request reached the runner %d times", n)
	}
	off := newFixture(t)
	if rec := off.post("/api/chat/upload", body, withHeader("Content-Type", "text/plain"), off.phoneCookie()); rec.Code != http.StatusNotFound {
		t.Errorf("chat off: %d", rec.Code)
	}
	noUploads := newFixtureWith(t, func(fx *fixture, d *AppDeps) {
		store, err := openChatStore(filepath.Join(shortTempDir(t), "chat"), fx.clock.Now)
		if err != nil {
			t.Fatal(err)
		}
		d.Chat = newChat(store, &fakeChatRunner{script: answers()}, fx.clock.Now, d.Log)
	})
	t.Cleanup(noUploads.app.Close)
	if rec := noUploads.post("/api/chat/upload", body, withHeader("Content-Type", "text/plain"), noUploads.phoneCookie()); rec.Code != http.StatusNotFound {
		t.Errorf("no upload runner: %d", rec.Code)
	}
}

func TestUploadRefusesEmptyOversizeAndUnsizedBodiesBeforeAnythingRuns(t *testing.T) {
	cf := newChatFixture(t, answers())
	for name, tc := range map[string]struct {
		body []byte
		opt  reqOpt
		want int
	}{
		"empty":                 {nil, nil, http.StatusBadRequest},
		"unsized":               {[]byte("x"), withLength(-1), http.StatusLengthRequired},
		"declared over 25 MB":   {[]byte("x"), withLength(uploadMax + 1), http.StatusRequestEntityTooLarge},
		"declared far over":     {[]byte("x"), withLength(1 << 40), http.StatusRequestEntityTooLarge},
		"declared negative big": {[]byte("x"), withLength(-5), http.StatusLengthRequired},
	} {
		opts := []reqOpt{}
		if tc.opt != nil {
			opts = append(opts, tc.opt)
		}
		rec := cf.uploadTo("a.bin", "application/octet-stream", tc.body, opts...)
		if rec.Code != tc.want {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
		if msg, _ := decodeBody(t, rec)["error"].(string); msg == "" {
			t.Errorf("%s: no message", name)
		}
	}
	if n := len(cf.upload.seen()); n != 0 {
		t.Fatalf("%d refused uploads reached the runner", n)
	}
}

func TestUploadAcceptsExactlyTheLimitAndAMoreThanDeclaredBodyIsCutAt25MB(t *testing.T) {
	cf := newChatFixture(t, answers())
	exact := make([]byte, uploadMax)
	if rec := cf.uploadTo("big.bin", "application/octet-stream", exact); rec.Code != http.StatusOK {
		t.Fatalf("exactly 25 MB: %d %s", rec.Code, rec.Body)
	}
	over := make([]byte, uploadMax+10)
	rec := cf.uploadTo("big.bin", "application/octet-stream", over, withLength(uploadMax))
	if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "25 MB") {
		t.Fatalf("a body past 25 MB: %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(cf.logs.String(), "result=error") {
		t.Error("the refused upload was not audited as an error")
	}
}

func TestUploadNameSanitisingTable(t *testing.T) {
	at := time.Date(2026, 11, 9, 14, 5, 9, 0, time.UTC)
	long := strings.Repeat("a", 200)
	for _, tc := range []struct{ hint, typ, want string }{
		{"shot.png", "image/png", "shot.png"},
		{"My Shot (2).PNG", "image/png", "My_Shot__2_.PNG"},
		{"../../etc/passwd", "text/plain", "passwd"},
		{`..\..\windows\system32\evil.dll`, "", "evil.dll"},
		{"/abs/path/to/file.txt", "text/plain", "file.txt"},
		{".bashrc", "", "bashrc"},
		{"...hidden.txt", "", "hidden.txt"},
		{"a b;c|d$e`f'g\"h.txt", "", "a_b_c_d_e_f_g_h.txt"},
		{"naïve résumé.pdf", "application/pdf", "na_ve_r_sum_.pdf"},
		{"日本語.png", "image/png", "___.png"},
		{"new\nline\t.txt", "", "new_line_.txt"},
		{"-rf", "", "-rf"},
		{long + ".png", "", strings.Repeat("a", 76) + ".png"},
		{long, "", strings.Repeat("a", 80)},
		{"x." + strings.Repeat("e", 100), "", "x." + strings.Repeat("e", 78)},
		{"", "image/png", "paste-140509.png"},
		{"", "image/jpeg", "paste-140509.jpg"},
		{"", "image/gif", "paste-140509.gif"},
		{"", "image/webp", "paste-140509.webp"},
		{"", "application/pdf", "paste-140509.pdf"},
		{"", "text/plain", "paste-140509.txt"},
		{"", "application/zip", "paste-140509.bin"},
		{"", "", "paste-140509.bin"},
		{".", "image/png", "paste-140509.png"},
		{"..", "image/png", "paste-140509.png"},
		{"...", "text/plain", "paste-140509.txt"},
		{"dir/", "image/png", "paste-140509.png"},
	} {
		got := sanitizeUploadName(tc.hint, tc.typ, at)
		if got != tc.want {
			t.Errorf("%q (%q): got %q, want %q", tc.hint, tc.typ, got, tc.want)
		}
		if len(got) > uploadNameMax || !regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*$`).MatchString(got) {
			t.Errorf("%q: %q is not a safe stored name", tc.hint, got)
		}
		if rel := uploadRel(at, "0123abcd", got); !validUploadRel(rel) {
			t.Errorf("%q: %q is not a valid relative path", tc.hint, rel)
		}
	}
}

func TestUploadMediaTypeIsReducedToABareTypeOrTheGenericOne(t *testing.T) {
	for in, want := range map[string]string{
		"image/png":                     "image/png",
		"IMAGE/PNG":                     "image/png",
		"text/plain; charset=utf-8":     "text/plain",
		"":                              uploadDefaultTyp,
		"garbage":                       uploadDefaultTyp,
		"text/plain\r\nX-Evil: 1":       uploadDefaultTyp,
		"a/" + strings.Repeat("b", 200): uploadDefaultTyp,
	} {
		if got := uploadMediaType(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestUploadPathShapeTable(t *testing.T) {
	const good = "/home/agent/web-uploads/20261109/ab12cd34-shot.png"
	for p, want := range map[string]bool{
		good:                               true,
		"/web-uploads/20261109/ab12cd34-x": true,
		"/home/agent/web-uploads/20261109/ab12cd34-a.b_c-d.tar.gz":             true,
		"/srv/a.b/c-d/web-uploads/20261109/00000000-x":                        true,
		"web-uploads/20261109/ab12cd34-shot.png":                              false,
		"/home/agent/web-uploads/2026110/ab12cd34-shot.png":                    false,
		"/home/agent/web-uploads/202611099/ab12cd34-shot.png":                  false,
		"/home/agent/web-uploads/2026110a/ab12cd34-shot.png":                   false,
		"/home/agent/web-uploads/20261109/AB12CD34-shot.png":                   false,
		"/home/agent/web-uploads/20261109/ab12cd3-shot.png":                    false,
		"/home/agent/web-uploads/20261109/ab12cd34-":                           false,
		"/home/agent/web-uploads/20261109/ab12cd34-sp ace.png":                 false,
		"/home/agent/web-uploads/20261109/ab12cd34-a;b":                        false,
		"/home/agent/web-uploads/20261109/ab12cd34-$(id)":                      false,
		"/home/agent/web-uploads/20261109/ab12cd34-`id`":                       false,
		"/home/agent/web-uploads/20261109/ab12cd34-x\n":                        false,
		"/home/agent/web-uploads/20261109/ab12cd34-x/y":                        false,
		"/home/agent/web-uploads/20261109/sub/ab12cd34-x":                      false,
		"/home/agent/../web-uploads/20261109/ab12cd34-x":                       false,
		"/home/agent/./web-uploads/20261109/ab12cd34-x":                        false,
		"//home/agent/web-uploads/20261109/ab12cd34-x":                         false,
		"/home/agent/web-uploads//20261109/ab12cd34-x":                         false,
		"/home/my agent/web-uploads/20261109/ab12cd34-x":                       false,
		"/home/agent/web-uploads/20261109/ab12cd34-" + strings.Repeat("a", 81): false,
		"/home/agent/web-uploads/20261109/ab12cd34-" + strings.Repeat("a", 80): true,
		"/home/agent/other/20261109/ab12cd34-x":                                false,
		"/home/agent/web-uploads/20261109/ab12cd34-x.part ":                    false,
		"":  false,
		"/": false,
		"/home/agent/web-uploads/20261109/ab12cd34-é":                        false,
		"/" + strings.Repeat("a/", 300) + "web-uploads/20261109/ab12cd34-x": false,
	} {
		if got := validUploadPath(p); got != want {
			t.Errorf("validUploadPath(%q) = %v, want %v", p, got, want)
		}
	}
	for rel, want := range map[string]bool{
		"web-uploads/20261109/ab12cd34-shot.png":  true,
		"/web-uploads/20261109/ab12cd34-shot.png": false,
		"web-uploads/20261109/ab12cd34-a b":       false,
		"web-uploads/20261109/ab12cd34-a'b":       false,
		"web-uploads/20261109/ab12cd34-$HOME":     false,
		"web-uploads/20261109/../ab12cd34-x":      false,
		"web-uploads/20261109/ab12cd34-x\n":       false,
		"other/20261109/ab12cd34-x":               false,
	} {
		if got := validUploadRel(rel); got != want {
			t.Errorf("validUploadRel(%q) = %v, want %v", rel, got, want)
		}
	}
	rel := "web-uploads/20261109/ab12cd34-shot.png"
	for stdout, want := range map[string]string{
		good + "\n":                         good,
		"Last login: today\n" + good + "\n": good,
		"  " + good + "  \n":                good,
		"":                                  "",
		"\n":                                "",
		good + "\nextra\n":                  "",
		"relative/" + rel + "\n":            "",
		"/home/agent/web-uploads/20261109/ab12cd34-other.png\n":   "",
		"/home/agent/web-uploads/20261109/ab12cd34-shot.png;id\n": "",
		"/home/agent/../etc/" + rel + "\n":                        "",
	} {
		got, ok := parseUploadedPath(stdout, rel)
		if got != want || ok != (want != "") {
			t.Errorf("parseUploadedPath(%q) = %q, %v; want %q", stdout, got, ok, want)
		}
	}
}

func TestUploadNameHintsAreOnlyHintsAndAnEmptyOneUsesTheClockAndTheContentType(t *testing.T) {
	cf := newChatFixture(t, answers())
	for _, tc := range []struct{ name, ctype, wantSuffix, wantShown string }{
		{"../../../etc/cron.d/evil", "text/plain", "-evil", "evil"},
		{"", "image/png", "-paste-120000.png", "paste-120000.png"},
		{"", "", "-paste-120000.bin", "paste-120000.bin"},
		{"a\u202eb.txt", "text/plain", "-a_b.txt", "ab.txt"},
	} {
		rec := cf.uploadTo(tc.name, tc.ctype, []byte("x"))
		if rec.Code != http.StatusOK {
			t.Fatalf("%q: %d %s", tc.name, rec.Code, rec.Body)
		}
		calls := cf.upload.seen()
		rel := calls[len(calls)-1].Rel
		file := decodeBody(t, rec)["file"].(map[string]any)
		if !uploadRelShape.MatchString(rel) || !strings.HasSuffix(rel, tc.wantSuffix) || file["name"] != tc.wantShown {
			t.Errorf("%q: rel %q shown %v", tc.name, rel, file["name"])
		}
	}
	first := cf.upload.seen()[1].Rel
	cf.uploadTo("", "image/png", []byte("x"))
	if second := cf.upload.seen()[4].Rel; second == first {
		t.Error("two uploads got the same stored name")
	}
}

func TestAtMostTwoUploadsRunAtOnceAndASlotFreesWhenOneEnds(t *testing.T) {
	cf := newChatFixture(t, answers())
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	cf.upload.script = func(ctx context.Context, rel string, size int64, body io.Reader) (string, string, error) {
		io.Copy(io.Discard, body)
		started <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
			return "", "", ctx.Err()
		}
		return "/home/agent/" + rel + "\n", "", nil
	}
	results := make(chan int, 2)
	for range 2 {
		go func() { results <- cf.uploadTo("a.txt", "text/plain", []byte("data")).Code }()
	}
	for range 2 {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("uploads did not start")
		}
	}
	rec := cf.uploadTo("c.txt", "text/plain", []byte("data"))
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "two uploads") {
		t.Fatalf("third upload: %d %s", rec.Code, rec.Body)
	}
	if n := len(cf.upload.seen()); n != 2 {
		t.Fatalf("the refused upload reached the runner: %d calls", n)
	}
	close(release)
	for range 2 {
		if code := <-results; code != http.StatusOK {
			t.Errorf("running upload: %d", code)
		}
	}
	if rec := cf.uploadTo("d.txt", "text/plain", []byte("data")); rec.Code != http.StatusOK {
		t.Fatalf("after the slots freed: %d %s", rec.Code, rec.Body)
	}
}

func TestAFailedOrRefusedUploadFreesItsSlot(t *testing.T) {
	cf := newChatFixture(t, answers())
	cf.upload.script = func(ctx context.Context, rel string, size int64, body io.Reader) (string, string, error) {
		return "", "boom", errors.New("exit status 1")
	}
	for range 5 {
		if rec := cf.uploadTo("a.txt", "text/plain", []byte("data")); rec.Code != http.StatusBadGateway {
			t.Fatalf("%d", rec.Code)
		}
	}
}

func TestARemoteFailureAnswersWithACleanedStderrTailAndIsAudited(t *testing.T) {
	cf := newChatFixture(t, answers())
	noise := strings.Repeat("noise ", 100)
	cf.upload.script = func(ctx context.Context, rel string, size int64, body io.Reader) (string, string, error) {
		return "", noise + "\x1b[31mcat: write error:\x1b[0m No space left on device\n\u202e", errors.New("exit status 1")
	}
	rec := cf.uploadTo("a.txt", "text/plain", []byte("data"))
	msg, _ := decodeBody(t, rec)["error"].(string)
	if rec.Code != http.StatusBadGateway || !strings.HasSuffix(msg, "No space left on device") || strings.ContainsAny(msg, "\x1b\u202e\n") || len([]rune(msg)) > uploadErrorMax+1 {
		t.Fatalf("%d %q", rec.Code, msg)
	}
	if !strings.Contains(cf.logs.String(), "result=error") || !strings.Contains(cf.logs.String(), "status=502") {
		t.Fatalf("not audited:\n%s", cf.logs.String())
	}
	cf.upload.script = func(ctx context.Context, rel string, size int64, body io.Reader) (string, string, error) {
		return "", "", errors.New("exit status 255")
	}
	rec = cf.uploadTo("a.txt", "text/plain", []byte("data"))
	if msg, _ := decodeBody(t, rec)["error"].(string); rec.Code != http.StatusBadGateway || !strings.Contains(msg, "exit status 255") {
		t.Fatalf("%d %q", rec.Code, msg)
	}
}

func TestARemoteThatPrintsAnUnexpectedPathIsAnErrorNotAnAttachment(t *testing.T) {
	cf := newChatFixture(t, answers())
	for _, out := range []string{"", "/etc/passwd\n", "relative/path\n", "/home/agent/web-uploads/20261018/ffffffff-other\n"} {
		cf.upload.script = func(ctx context.Context, rel string, size int64, body io.Reader) (string, string, error) {
			return out, "", nil
		}
		if rec := cf.uploadTo("a.txt", "text/plain", []byte("data")); rec.Code != http.StatusBadGateway {
			t.Errorf("stdout %q: %d %s", out, rec.Code, rec.Body)
		}
	}
}

func TestAnUploadThatRunsPastItsTimeoutIsCutOffWithAClearError(t *testing.T) {
	cf := newChatFixture(t, answers())
	cf.app.upload.timeout = 50 * time.Millisecond
	cf.upload.script = func(ctx context.Context, rel string, size int64, body io.Reader) (string, string, error) {
		<-ctx.Done()
		return "", "", ctx.Err()
	}
	rec := cf.uploadTo("a.txt", "text/plain", []byte("data"))
	if rec.Code != http.StatusGatewayTimeout || !strings.Contains(rec.Body.String(), "2 minutes") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if uploadTimeout != 2*time.Minute {
		t.Fatal("the production timeout is not about two minutes")
	}
}

func TestAClientThatDropsMidUploadIsNotAnOversizeOrARemoteError(t *testing.T) {
	cf := newChatFixture(t, answers())
	cf.upload.script = func(ctx context.Context, rel string, size int64, body io.Reader) (string, string, error) {
		_, err := io.Copy(io.Discard, body)
		return "", "", err
	}
	broken := io.MultiReader(strings.NewReader("part"), errReader{io.ErrUnexpectedEOF})
	rec := cf.post("/api/chat/upload?name=a.txt", broken, withHeader("Content-Type", "text/plain"), cf.cookie, withLength(1000))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "interrupted") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func TestUploadSurvivesAnInvalidUTF8NameHint(t *testing.T) {
	cf := newChatFixture(t, answers())
	rec := cf.post("/api/chat/upload?name=%ff%fe.txt", []byte("x"), withHeader("Content-Type", "text/plain"), cf.cookie)
	if rec.Code != http.StatusOK || !strings.Contains(cf.upload.seen()[0].Rel, "paste-") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

const (
	exampleRel     = "web-uploads/20261109/ab12cd34-shot.png"
	exampleCommand = `umask 077 && mkdir -p "$HOME/web-uploads/20261109" && cat > "$HOME/web-uploads/20261109/ab12cd34-shot.png.part" && [ "$(wc -c < "$HOME/web-uploads/20261109/ab12cd34-shot.png.part")" -eq 412345 ] && mv "$HOME/web-uploads/20261109/ab12cd34-shot.png.part" "$HOME/web-uploads/20261109/ab12cd34-shot.png" || { rm -f "$HOME/web-uploads/20261109/ab12cd34-shot.png.part"; exit 1; }; find "$HOME/web-uploads" -type f -mtime +30 -delete; printf '%s\n' "$HOME/web-uploads/20261109/ab12cd34-shot.png"`
)

func TestUploadArgvIsTheHardenedChatSSHOptionsTheTargetAndOneFixedCommand(t *testing.T) {
	r := newSSHUploadRunner("agent-local")
	want := append(slices.Clone(hardenedSSH), "agent-local", "--", exampleCommand)
	got := r.argv(exampleRel, 412345)
	if !slices.Equal(got, want) {
		t.Fatalf("argv\n got %q\nwant %q", got, want)
	}
	if !slices.Equal(got[:len(hardenedSSH)], chatSSHOptions) {
		t.Fatal("the upload does not use the chat's ssh options")
	}
	other := r.argv("web-uploads/20260101/00000000-a.txt", 7)
	if len(other) != len(got) || !slices.Equal(other[:len(other)-1], got[:len(got)-1]) {
		t.Fatal("more than the command varies")
	}
	if strings.ContainsAny(strings.ReplaceAll(strings.Join(other[len(other)-1:], ""), "a.txt", ""), "\x00") {
		t.Fatal("NUL in command")
	}
}

func TestTheUploadRunnerRefusesAnUnvalidatedTargetPathOrSize(t *testing.T) {
	for _, tc := range []struct {
		target, rel string
		size        int64
	}{
		{"-oProxyCommand=x", exampleRel, 5},
		{"agent-local", "web-uploads/20261109/ab12cd34-a b", 5},
		{"agent-local", `web-uploads/20261109/ab12cd34-$(id)`, 5},
		{"agent-local", "web-uploads/20261109/ab12cd34-x\"; id; \"", 5},
		{"agent-local", "../etc/passwd", 5},
		{"agent-local", exampleRel, 0},
		{"agent-local", exampleRel, -1},
		{"agent-local", exampleRel, uploadMax + 1},
	} {
		r := &sshUploadRunner{bin: "/nonexistent", target: tc.target}
		if _, _, err := r.Upload(context.Background(), tc.rel, tc.size, strings.NewReader("x")); err == nil || !strings.Contains(err.Error(), "misconfigured") {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

func fakeSSHRunner(t *testing.T, home, body string) *sshUploadRunner {
	t.Helper()
	dir := shortTempDir(t)
	script := filepath.Join(dir, "fakessh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+strings.ReplaceAll(body, "$DIR", dir)+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	return &sshUploadRunner{bin: script, target: "agent-local"}
}

func TestTheSSHUploadRunnerStreamsTheBodyToStdinWithAFilteredEnvAndReturnsStdoutAndStderr(t *testing.T) {
	t.Setenv("BW_CHAT_SECRET_TOKEN", "hunter2")
	r := fakeSSHRunner(t, t.TempDir(), `printf '%s\n' "$@" > $DIR/argv
cat > $DIR/stdin
env > $DIR/env
echo /home/agent/`+exampleRel+`
echo 'warn' >&2`)
	dir := filepath.Dir(r.bin)
	payload := bytes.Repeat([]byte("\x00\xff'\"$(touch pwned)\n"), 100000)
	stdout, stderr, err := r.Upload(context.Background(), exampleRel, int64(len(payload)), bytes.NewReader(payload))
	if err != nil || strings.TrimSpace(stdout) != "/home/agent/"+exampleRel || strings.TrimSpace(stderr) != "warn" {
		t.Fatalf("%q %q %v", stdout, stderr, err)
	}
	argv, _ := os.ReadFile(filepath.Join(dir, "argv"))
	if want := strings.Join(r.argv(exampleRel, int64(len(payload))), "\n") + "\n"; string(argv) != want {
		t.Fatalf("argv\n%s\nwant\n%s", argv, want)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "stdin")); !bytes.Equal(got, payload) {
		t.Fatalf("stdin held %d bytes, want %d", len(got), len(payload))
	}
	if env, _ := os.ReadFile(filepath.Join(dir, "env")); strings.Contains(string(env), "BW_CHAT_SECRET_TOKEN") {
		t.Fatal("the child inherited the whole environment")
	}
	if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
		t.Fatal("the body reached a shell")
	}
}

func TestTheSSHUploadRunnerIsKilledWhenItsContextIsCancelled(t *testing.T) {
	r := fakeSSHRunner(t, t.TempDir(), "exec sleep 60")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, _, err := r.Upload(ctx, exampleRel, 1, strings.NewReader("x")); err == nil || time.Since(started) > 5*time.Second {
		t.Fatalf("a hung upload was not cut off: %v after %v", err, time.Since(started))
	}
}

// runRemote plays the part of ssh and the far side's login shell: it hands
// the one remote argument to a shell with HOME set to a scratch directory, the
// way ssh would, so the fixed command's own behaviour can be checked without
// any network. Nothing here leaves the test's temp directory.
func runRemote(t *testing.T, shell, home, rel string, payload []byte, declared int64) (string, string, error) {
	t.Helper()
	bin := filepath.Join(shortTempDir(t), "fakessh")
	script := "#!/bin/sh\nwhile [ \"$1\" != \"--\" ]; do shift; done\nshift\nexec " + shell + " -c \"$*\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	r := &sshUploadRunner{bin: bin, target: "agent-local"}
	return r.Upload(context.Background(), rel, declared, bytes.NewReader(payload))
}

func TestTheRemoteCommandWritesPrivatelyPrunesOldFilesAndPrintsThePathInSh(t *testing.T) {
	remoteCommandBehaviour(t, "/bin/sh")
}

func TestTheRemoteCommandBehavesTheSameInZshAgentasLoginShell(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh is not installed here")
	}
	remoteCommandBehaviour(t, zsh)
}

func remoteCommandBehaviour(t *testing.T, shell string) {
	home := t.TempDir()
	old := filepath.Join(home, "web-uploads", "20260101", "deadbeef-old.txt")
	fresh := filepath.Join(home, "web-uploads", "20261108", "cafebabe-fresh.txt")
	for _, f := range []string{old, fresh} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	long := time.Now().AddDate(0, 0, -40)
	if err := os.Chtimes(old, long, long); err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("\x00\xff'\"$(id)`x`\n"), 5000)
	stdout, stderr, err := runRemote(t, shell, home, exampleRel, payload, int64(len(payload)))
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	want := filepath.Join(home, exampleRel)
	if got, ok := parseUploadedPath(stdout, exampleRel); !ok || got != want {
		t.Fatalf("printed %q, want %q", stdout, want)
	}
	if got, _ := os.ReadFile(want); !bytes.Equal(got, payload) {
		t.Fatalf("stored %d bytes, want %d", len(got), len(payload))
	}
	info, _ := os.Stat(want)
	dir, _ := os.Stat(filepath.Dir(want))
	if info.Mode().Perm() != 0o600 || dir.Mode().Perm() != 0o700 {
		t.Fatalf("modes file %v dir %v", info.Mode().Perm(), dir.Mode().Perm())
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("a 40 day old file was not pruned")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("a recent file was pruned")
	}
	if _, err := os.Stat(want + ".part"); err == nil {
		t.Error("the .part file was left behind")
	}
	if matches, _ := filepath.Glob(filepath.Join(home, "*")); len(matches) != 1 {
		t.Errorf("the command wrote outside web-uploads: %v", matches)
	}

	short := payload[:len(payload)/2]
	rel2 := "web-uploads/20261109/11111111-short.bin"
	stdout, _, err = runRemote(t, shell, home, rel2, short, int64(len(payload)))
	if err == nil || strings.TrimSpace(stdout) != "" {
		t.Fatalf("a body shorter than declared was accepted: %q %v", stdout, err)
	}
	for _, left := range []string{filepath.Join(home, rel2), filepath.Join(home, rel2+".part")} {
		if _, err := os.Stat(left); err == nil {
			t.Errorf("%s was left behind by a failed upload", left)
		}
	}
	rel3 := "web-uploads/20261109/22222222-long.bin"
	if _, _, err = runRemote(t, shell, home, rel3, payload, int64(len(payload)-1)); err == nil {
		t.Fatal("a body longer than declared was accepted")
	}
	if _, err := os.Stat(filepath.Join(home, rel3)); err == nil {
		t.Error("a too-long upload was kept")
	}
	if got, _ := os.ReadFile(want); !bytes.Equal(got, payload) {
		t.Error("a later failed upload touched an earlier file")
	}
}
