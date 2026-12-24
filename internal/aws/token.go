package aws

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"broker/internal/childproc"
	"broker/internal/jscompat"
)

type tokenEntry struct {
	path  string
	cache *jscompat.Object
}

func sha1Name(s string) string {
	sum := sha1.Sum(jscompat.ToUTF8(s))
	return hex.EncodeToString(sum[:]) + ".json"
}

func parseTokenFile(path string) (*jscompat.Object, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	parsed, err := jscompat.Parse(jscompat.DecodeUTF8(data))
	if err != nil {
		return nil, false
	}
	obj, ok := parsed.(*jscompat.Object)
	if !ok {
		return nil, false
	}
	return obj, true
}

func field(obj *jscompat.Object, key string) any {
	v, _ := obj.Get(key)
	return v
}

func usable(obj *jscompat.Object) bool {
	return truthyValue(field(obj, "accessToken")) && truthyValue(field(obj, "expiresAt"))
}

func (m *Manager) readSsoToken(sessionName string, startURL *string) *tokenEntry {
	dir := m.opts.SSOCacheDir
	candidates := []string{sha1Name(sessionName)}
	if truthy(startURL) {
		candidates = append(candidates, sha1Name(*startURL))
	}
	for _, name := range candidates {
		file := filepath.Join(dir, name)
		if _, err := os.Stat(file); err != nil {
			continue
		}
		if obj, ok := parseTokenFile(file); ok && usable(obj) {
			return &tokenEntry{path: file, cache: obj}
		}
	}
	if _, err := os.Stat(dir); err != nil {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		full := filepath.Join(dir, name)
		obj, ok := parseTokenFile(full)
		if !ok {
			continue
		}
		matches := field(obj, "sessionName") == any(sessionName)
		if !matches && truthy(startURL) {
			matches = field(obj, "startUrl") == any(*startURL)
		}
		if matches && usable(obj) {
			return &tokenEntry{path: full, cache: obj}
		}
	}
	return nil
}

func (m *Manager) refreshSsoToken(file string, cache *jscompat.Object) (*jscompat.Object, error) {
	m.mu.Lock()
	if existing, ok := m.refresh[file]; ok {
		existing.waiters++
		m.mu.Unlock()
		<-existing.done
		return existing.token, existing.err
	}
	f := &flight{done: make(chan struct{})}
	m.refresh[file] = f
	m.mu.Unlock()

	f.token, f.err = m.doRefresh(file, cache)

	m.mu.Lock()
	delete(m.refresh, file)
	m.mu.Unlock()
	close(f.done)
	return f.token, f.err
}

func (m *Manager) fetchTimeout() (time.Duration, error) {
	ms := m.opts.TimeoutMs
	if math.IsNaN(ms) || ms != math.Trunc(ms) || ms < 0 || ms > 4294967295 {
		return 0, fmt.Errorf("The value of \"delay\" is out of range. It must be an integer >= 0 && <= 4294967295. Received %s", jscompat.FormatNumber(ms))
	}
	return time.Duration(ms) * time.Millisecond, nil
}

func (m *Manager) doRefresh(file string, cache *jscompat.Object) (*jscompat.Object, error) {
	for _, key := range []string{"refreshToken", "clientId", "clientSecret", "region"} {
		if !truthyValue(field(cache, key)) {
			return nil, nil
		}
	}
	body := jscompat.NewObject()
	body.Set("grantType", "refresh_token")
	body.Set("clientId", field(cache, "clientId"))
	body.Set("clientSecret", field(cache, "clientSecret"))
	body.Set("refreshToken", field(cache, "refreshToken"))
	payload, err := jscompat.Marshal(body)
	if err != nil {
		return nil, nil
	}
	timeout, err := m.fetchTimeout()
	if err != nil {
		m.logf("[aws] SSO refresh failed: " + err.Error())
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	target, ok := m.opts.OIDCURL(stringOf(field(cache, "region")))
	if !ok {
		m.logf("[aws] SSO refresh failed: the cached region is not a plain region name")
		return nil, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(string(jscompat.ToUTF8(payload))))
	if err != nil {
		m.logf("[aws] SSO refresh failed: fetch failed")
		return nil, nil
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := m.opts.HTTP.Do(req)
	if err != nil {
		m.logf("[aws] SSO refresh failed: " + transportMessage(err, ctx))
		return nil, nil
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		m.logf(fmt.Sprintf("[aws] SSO refresh %d", res.StatusCode))
		return nil, nil
	}
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, nil
	}
	parsed, err := jscompat.Parse(jscompat.DecodeUTF8(raw))
	if err != nil {
		return nil, nil
	}
	if parsed == nil {
		return nil, typeError("accessToken")
	}
	answer, isObject := parsed.(*jscompat.Object)
	if !isObject {
		return nil, nil
	}
	accessToken := field(answer, "accessToken")
	expiresIn, isNumber := field(answer, "expiresIn").(float64)
	if !truthyValue(accessToken) || !isNumber {
		return nil, nil
	}
	expiresAt, valid := jscompat.ISOString(m.opts.Now() + expiresIn*1000)
	if !valid {
		return nil, errors.New("Invalid time value")
	}
	refreshToken := field(answer, "refreshToken")
	if refreshToken == nil {
		refreshToken = field(cache, "refreshToken")
	}
	updated := cache.Clone()
	updated.Set("accessToken", accessToken)
	updated.Set("expiresAt", expiresAt)
	updated.Set("refreshToken", refreshToken)
	m.writeBack(file, updated)
	return updated, nil
}

func transportMessage(err error, ctx context.Context) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "The operation was aborted due to timeout"
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err.Error()
	}
	return err.Error()
}

func (m *Manager) writeBack(file string, updated *jscompat.Object) {
	text, err := jscompat.Marshal(updated)
	if err != nil {
		return
	}
	tmp := fmt.Sprintf("%s.tmp.%d", file, os.Getpid())
	if err := os.WriteFile(tmp, jscompat.ToUTF8(text), 0o600); err != nil {
		m.logf("[aws] SSO refresh write-back failed: " + childproc.FSMessage(err, "open", tmp))
		return
	}
	if err := os.Rename(tmp, file); err != nil {
		var errno syscall.Errno
		message := err.Error()
		if errors.As(err, &errno) {
			name, _ := childproc.ErrnoName(errno)
			message = name + ": " + strings.ToLower(errno.Error()) + ", rename '" + tmp + "' -> '" + file + "'"
		}
		m.logf("[aws] SSO refresh write-back failed: " + message)
	}
}
