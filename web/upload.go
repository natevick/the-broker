package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os/exec"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	uploadMax        = 25 << 20
	uploadSlots      = 2
	uploadTimeout    = 2 * time.Minute
	uploadNameMax    = 80
	uploadDir        = "web-uploads"
	uploadKeepDays   = 30
	uploadStderrKeep = 4 << 10
	uploadStdoutKeep = 4 << 10
	uploadErrorMax   = 200
	uploadPathMax    = 512
	uploadShownMax   = 120
	uploadTypeMax    = 100
	uploadDefaultTyp = "application/octet-stream"
	auditChatUpload  = "chat-upload"
)

var (
	uploadRelRE      = regexp.MustCompile(`^web-uploads/[0-9]{8}/[0-9a-f]{8}-[A-Za-z0-9._-]{1,80}$`)
	uploadPathRE     = regexp.MustCompile(`^(?:/[A-Za-z0-9._-]+)*/web-uploads/[0-9]{8}/[0-9a-f]{8}-[A-Za-z0-9._-]{1,80}$`)
	uploadUnsafeRE   = regexp.MustCompile(`[^A-Za-z0-9._-]`)
	uploadExtensions = map[string]string{
		"image/png":       ".png",
		"image/jpeg":      ".jpg",
		"image/gif":       ".gif",
		"image/webp":      ".webp",
		"application/pdf": ".pdf",
		"text/plain":      ".txt",
	}
)

func validUploadRel(rel string) bool { return uploadRelRE.MatchString(rel) }

func validUploadPath(p string) bool {
	return len(p) <= uploadPathMax && uploadPathRE.MatchString(p) && path.Clean(p) == p
}

// uploadMediaType reduces a Content-Type header to a bare lower-case type, or
// to the generic binary type when it is missing or malformed.
func uploadMediaType(header string) string {
	typ, _, err := mime.ParseMediaType(header)
	if err != nil || len(typ) > uploadTypeMax || !strings.Contains(typ, "/") {
		return uploadDefaultTyp
	}
	return typ
}

func uploadExtension(typ string) string {
	if ext, ok := uploadExtensions[typ]; ok {
		return ext
	}
	return ".bin"
}

func hintBase(hint string) string {
	hint = strings.ReplaceAll(hint, `\`, "/")
	if i := strings.LastIndexByte(hint, '/'); i >= 0 {
		hint = hint[i+1:]
	}
	return hint
}

// sanitizeUploadName turns the client's filename hint into the name part of
// the stored path: basename only, every character outside [A-Za-z0-9._-]
// replaced, no leading dot, at most 80 characters with the extension kept.
// An empty hint becomes paste-HHMMSS plus an extension from the content type.
func sanitizeUploadName(hint, typ string, now time.Time) string {
	name := uploadUnsafeRE.ReplaceAllString(hintBase(hint), "_")
	name = strings.TrimLeft(name, ".")
	if name == "" {
		return "paste-" + now.Format("150405") + uploadExtension(typ)
	}
	if len(name) > uploadNameMax {
		ext := path.Ext(name)
		if len(ext) > 16 || len(ext) == len(name) {
			ext = ""
		}
		name = name[:uploadNameMax-len(ext)] + ext
	}
	return name
}

// uploadShownName is what the chip and the transcript call the file: the
// client's own name, cleaned, or the stored name when it gave none.
func uploadShownName(hint, stored string) string {
	if shown := clip(oneLine(hintBase(hint)), uploadShownMax); strings.Trim(shown, ". ") != "" {
		return shown
	}
	return stored
}

func newUploadID() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func uploadRel(now time.Time, id, name string) string {
	return uploadDir + "/" + now.Format("20060102") + "/" + id + "-" + name
}

// parseUploadedPath reads the absolute path the remote command printed. Login
// shells can print banners before it, so only the last line counts.
func parseUploadedPath(stdout, rel string) (string, bool) {
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	got := strings.TrimSpace(lines[len(lines)-1])
	if !validUploadPath(got) || !strings.HasSuffix(got, "/"+rel) {
		return "", false
	}
	return got, true
}

type UploadRunner interface {
	Upload(ctx context.Context, rel string, size int64, body io.Reader) (stdout, stderr string, err error)
}

type sshUploadRunner struct {
	bin    string
	target string
}

func newSSHUploadRunner(target string) *sshUploadRunner {
	return &sshUploadRunner{bin: sshBin, target: target}
}

// remoteCommand is one fixed command line for the far side's login shell: ssh
// joins its remote arguments with spaces, so this is a single argument with
// no quoting layer around it. Only rel (matched by uploadRelRE, which has no
// character the shell treats specially) and size (an integer) vary. The file
// is written under a .part name and renamed once its length is the declared
// one, so a dropped connection never leaves a truncated file under its real
// name; any failure removes the partial file.
func (r *sshUploadRunner) remoteCommand(rel string, size int64) string {
	dest := `"$HOME/` + rel + `"`
	part := `"$HOME/` + rel + `.part"`
	day := `"$HOME/` + path.Dir(rel) + `"`
	return fmt.Sprintf(`umask 077 && mkdir -p %[1]s && cat > %[2]s && [ "$(wc -c < %[2]s)" -eq %[4]d ] && mv %[2]s %[3]s || { rm -f %[2]s; exit 1; }; find "$HOME/%[5]s" -type f -mtime +%[6]d -delete; printf '%%s\n' %[3]s`,
		day, part, dest, size, uploadDir, uploadKeepDays)
}

func (r *sshUploadRunner) argv(rel string, size int64) []string {
	return sshCommandArgs(r.target, r.remoteCommand(rel, size))
}

func (r *sshUploadRunner) Upload(ctx context.Context, rel string, size int64, body io.Reader) (string, string, error) {
	if !validChatTarget(r.target) || !validUploadRel(rel) || size < 1 || size > uploadMax {
		return "", "", errors.New("uploads are misconfigured")
	}
	cmd := exec.CommandContext(ctx, r.bin, r.argv(rel, size)...)
	cmd.Env = childEnv()
	cmd.Stdin = body
	stdout := &tailBuffer{max: uploadStdoutKeep}
	stderr := &tailBuffer{max: uploadStderrKeep}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	return string(stdout.buf), string(stderr.buf), err
}

type Uploads struct {
	runner  UploadRunner
	slots   chan struct{}
	timeout time.Duration
}

func newUploads(runner UploadRunner) *Uploads {
	return &Uploads{runner: runner, slots: make(chan struct{}, uploadSlots), timeout: uploadTimeout}
}

func (u *Uploads) reserve() (release func(), ok bool) {
	select {
	case u.slots <- struct{}{}:
		return func() { <-u.slots }, true
	default:
		return nil, false
	}
}

// uploadBody remembers why reading the request body stopped, so a client that
// went away or sent too much can be told apart from a remote failure.
type uploadBody struct {
	r   io.Reader
	err error
}

func (b *uploadBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil && err != io.EOF {
		b.err = err
	}
	return n, err
}

type UploadedFile struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	Type string `json:"type"`
}

func uploadErrorText(stderr string, err error) string {
	text := oneLine(stderr)
	if text == "" {
		text = "the copy to the agent's machine failed"
		if err != nil {
			text += " (" + clip(oneLine(err.Error()), 80) + ")"
		}
		return text
	}
	if r := []rune(text); len(r) > uploadErrorMax {
		return "…" + string(r[len(r)-uploadErrorMax:])
	}
	return text
}

func (a *App) handleChatUpload(w http.ResponseWriter, r *http.Request, s Session) {
	up := a.upload
	if up == nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	size := r.ContentLength
	switch {
	case size < 0:
		writeError(w, http.StatusLengthRequired, "the file's size is required")
		return
	case size == 0:
		writeError(w, http.StatusBadRequest, "the file is empty")
		return
	case size > uploadMax:
		writeError(w, http.StatusRequestEntityTooLarge, "the file is over 25 MB")
		return
	}
	hint := r.URL.Query().Get("name")
	if !utf8.ValidString(hint) {
		hint = ""
	}
	release, ok := up.reserve()
	if !ok {
		writeError(w, http.StatusTooManyRequests, "two uploads are already running; wait for one to finish")
		return
	}
	defer release()
	typ := uploadMediaType(r.Header.Get("Content-Type"))
	now := a.clock()
	stored := sanitizeUploadName(hint, typ, now)
	shown := uploadShownName(hint, stored)
	id, err := newUploadID()
	if err != nil {
		a.log.Error("upload id could not be made", "err", err.Error())
		writeError(w, http.StatusInternalServerError, "could not start the upload")
		return
	}
	rel := uploadRel(now, id, stored)
	if !validUploadRel(rel) {
		writeError(w, http.StatusInternalServerError, "could not start the upload")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), up.timeout)
	defer cancel()
	body := &uploadBody{r: http.MaxBytesReader(w, r.Body, uploadMax)}
	stdout, stderr, err := up.runner.Upload(ctx, rel, size, body)
	var tooBig *http.MaxBytesError
	var status int
	var message string
	switch {
	case errors.As(body.err, &tooBig):
		status, message = http.StatusRequestEntityTooLarge, "the file is over 25 MB"
	case err == nil:
		if got, ok := parseUploadedPath(stdout, rel); ok {
			a.audit(s, auditChatUpload, "name", clip(stored, uploadNameMax), "size", size, "result", "ok")
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "file": UploadedFile{Path: got, Name: shown, Size: size, Type: typ}})
			return
		}
		status, message = http.StatusBadGateway, "The agent's machine did not say where the file went"
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		status, message = http.StatusGatewayTimeout, "the upload took longer than 2 minutes"
	case body.err != nil:
		status, message = http.StatusBadRequest, "the upload was interrupted"
	default:
		status, message = http.StatusBadGateway, uploadErrorText(stderr, err)
	}
	a.audit(s, auditChatUpload, "name", clip(stored, uploadNameMax), "size", size, "result", "error", "status", status)
	writeError(w, status, message)
}
