package gcp

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"path"
	"strings"
	"time"

	"broker/internal/childproc"
	"broker/internal/jscompat"
)

const prepareScript = `umask 077 && /bin/mkdir -m 0700 "$1" && /bin/mkdir -m 0700 "$1/config" && /bin/cat > "$1/token"`

const sweepScript = `for d in "$1"/` + tokenDirPrefix + `*; do if [ -d "$d" ] && [ ! -L "$d" ] && /bin/rm -rf "$d"; then echo "$d"; fi; done; true`

type Handoff struct {
	Env *jscompat.Object
	Dir string

	m *Manager
}

func (m *Manager) asRunner(timeout time.Duration, input []byte, argv ...string) childproc.Result {
	args := append([]string{"-n", "-u", m.opts.RunnerUser, "--"}, argv...)
	stdin := childproc.StdinIgnore
	if input != nil {
		stdin = childproc.StdinOpenPipe
	}
	return childproc.Run(childproc.Spec{
		File:      m.opts.Sudo,
		Args:      args,
		Env:       []string{"PATH=" + m.path()},
		Dir:       "/",
		Timeout:   timeout,
		MaxBuffer: maxToolOut,
		Stdin:     stdin,
		Input:     input,
	})
}

func (m *Manager) tokenBase() string {
	if m.opts.TokenBase != "" {
		return m.opts.TokenBase
	}
	if m.opts.GOOS != "darwin" {
		return "/dev/shm"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tempBase != "" {
		return m.tempBase
	}
	res := m.asRunner(helperTimeout, nil, "/usr/bin/getconf", "DARWIN_USER_TEMP_DIR")
	base := strings.TrimRight(jscompat.Trim(res.Stdout), "/")
	if res.Failed || !strings.HasPrefix(base, "/") || strings.ContainsAny(base, "\n\x00") {
		base = "/tmp"
	}
	m.tempBase = base
	return base
}

func randomName() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return tokenDirPrefix + hex.EncodeToString(raw), nil
}

func (m *Manager) Prepare(p Profile, token Token) (*Handoff, error) {
	name := p.Name
	fail := func(detail string) error {
		return &Error{&name, "could not hand the GCP token for '" + p.Name + "' to the runner: " + jscompat.Slice(detail, 0, maxFailureText)}
	}
	if m.opts.RunnerUser == "" {
		return nil, fail("no runner user is configured")
	}
	leaf, err := randomName()
	if err != nil {
		return nil, fail("no random name could be made")
	}
	dir := path.Join(m.tokenBase(), leaf)
	handoff := &Handoff{Dir: dir, m: m}
	res := m.asRunner(helperTimeout, []byte(token.Value), "/bin/sh", "-c", prepareScript, "sh", dir)
	if res.SpawnErr != nil || res.Failed {
		handoff.Remove()
		detail := res.Message
		if res.SpawnErr == nil {
			detail = jscompat.Trim(res.Stderr)
		}
		return nil, fail(m.scrubAll(detail, token.Value))
	}
	env := jscompat.NewObject()
	env.Set("CLOUDSDK_AUTH_ACCESS_TOKEN_FILE", dir+"/token")
	env.Set("CLOUDSDK_CONFIG", dir+"/config")
	env.Set("CLOUDSDK_CORE_PROJECT", p.Project)
	env.Set("GOOGLE_OAUTH_ACCESS_TOKEN", token.Value)
	handoff.Env = env
	return handoff, nil
}

func (h *Handoff) Remove() {
	if h == nil || h.Dir == "" || !strings.HasPrefix(path.Base(h.Dir), tokenDirPrefix) {
		return
	}
	res := h.m.asRunner(helperTimeout, nil, "/bin/rm", "-rf", h.Dir)
	if res.Failed {
		h.m.logf("[gcp] could not remove the token directory " + h.Dir)
	}
}

func (m *Manager) Sweep() (int, error) {
	if m.opts.RunnerUser == "" {
		return 0, errors.New("no runner user is configured")
	}
	res := m.asRunner(sweepTimeout, nil, "/bin/sh", "-c", sweepScript, "sh", m.tokenBase())
	if res.SpawnErr != nil || res.Failed {
		return 0, errors.New("the sweep did not run")
	}
	removed := 0
	for _, line := range strings.Split(res.Stdout, "\n") {
		if strings.HasPrefix(path.Base(line), tokenDirPrefix) {
			removed++
		}
	}
	return removed, nil
}
