package op

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"broker/internal/childproc"
	"broker/internal/jscompat"
)

const (
	environmentMaxBuffer = 1024 * 1024
	secretsMaxBuffer     = 4 * 1024 * 1024
)

var (
	freshResolve = mustCompile(`[?&]attribute=t?otp\b`)
	unsupported  = mustCompile(`unknown (flag|shorthand flag)|unknown command`)
)

func TempDir(lookup func(string) (string, bool)) string {
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		if v, ok := lookup(name); ok && v != "" {
			if len(v) > 1 && strings.HasSuffix(v, "/") {
				v = v[:len(v)-1]
			}
			return v
		}
	}
	return "/tmp"
}

func (m *Manager) baseEnv(token string) []string {
	path, home := "/usr/local/bin:/usr/bin:/bin", "/tmp"
	if v, ok := m.lookup("PATH"); ok && v != "" {
		path = v
	}
	if v, ok := m.lookup("HOME"); ok && v != "" {
		home = v
	}
	return []string{"PATH=" + path, "HOME=" + home, "OP_SERVICE_ACCOUNT_TOKEN=" + token}
}

func (m *Manager) timeout() time.Duration {
	if ms := m.cfg.OpTimeoutMs; ms > 0 {
		return time.Duration(ms * float64(time.Millisecond))
	}
	return 0
}

func RefsFileText(refs *jscompat.Object) string {
	var b strings.Builder
	for _, key := range refs.Keys() {
		v, _ := refs.Get(key)
		text, _ := v.(string)
		b.WriteString(key + "=" + text + "\n")
	}
	if refs.Len() == 0 {
		return "\n"
	}
	return b.String()
}

func (m *Manager) MakeRefsDir() (dir, envFile string, err error) {
	dir, err = os.MkdirTemp(filepath.Clean(TempDir(m.lookup)), "broker-refs-")
	if err != nil {
		return "", "", err
	}
	return dir, filepath.Join(dir, "refs.env"), nil
}

func (m *Manager) NeedsFreshResolve(refs *jscompat.Object) bool {
	for _, key := range refs.Keys() {
		v, _ := refs.Get(key)
		if text, ok := v.(string); ok && freshResolve.Test(asciiLower(text)) {
			return true
		}
	}
	return false
}

func (m *Manager) NoteSecretFallback() {
	m.mu.Lock()
	m.stats.Fallbacks++
	m.mu.Unlock()
}

func (m *Manager) DropHeldReads() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.generation++
	n := len(m.held) + len(m.heldSecrets)
	m.held = map[string]heldEnv{}
	m.inflight = map[string]*flight{}
	m.heldSecrets = map[string]heldSecret{}
	m.secretInflight = map[string]*flight{}
	return n
}

func secretKey(token, ref string) string {
	sum := sha256.Sum256(jscompat.ToUTF8(token))
	return hex.EncodeToString(sum[:]) + "\x00" + ref
}

func capMessage(message string) string { return jscompat.Slice(message, 0, 500) }

func ParseDotenv(input string) *jscompat.Object {
	out := jscompat.NewObject()
	lines := strings.Split(input, "\n")
	for i := 0; i < len(lines)-1; i++ {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	for _, raw := range lines {
		line := jscompat.TrimLeft(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := jscompat.Trim(line[:eq])
		val := line[eq+1:]
		if (strings.HasPrefix(val, `"`) && strings.HasSuffix(val, `"`)) || (strings.HasPrefix(val, "'") && strings.HasSuffix(val, "'")) {
			if len(val) >= 2 {
				val = val[1 : len(val)-1]
			} else {
				val = ""
			}
		}
		if key != "__proto__" {
			out.Set(key, val)
		}
	}
	return out
}

func (m *Manager) fetchEnvironment(p Profile) (*jscompat.Object, error) {
	if err := m.ReserveOpCall(p.Account, "profile '"+p.Name+"'"); err != nil {
		return nil, err
	}
	res := childproc.Run(childproc.Spec{
		File:      m.cfg.OpPath,
		Args:      []string{"environment", "read", p.EnvID},
		Env:       m.baseEnv(p.Token),
		Timeout:   m.timeout(),
		MaxBuffer: environmentMaxBuffer,
	})
	if res.Failed {
		m.StartCooldownIfRateLimited(p.Account, res.Message, AnyRateLimit)
		return nil, opError("op environment read failed for profile '" + p.Name + "': " + capMessage(res.Message))
	}
	return ParseDotenv(res.Stdout), nil
}

func cloneEnv(o *jscompat.Object) *jscompat.Object { return o.Clone() }

func (m *Manager) ReadEnvironment(p Profile) (*jscompat.Object, error) {
	ttl := m.holdTTL()
	if ttl == 0 {
		return m.fetchEnvironment(p)
	}
	m.mu.Lock()
	if hit, ok := m.held[p.Name]; ok && m.now() < hit.expiresAt {
		m.mu.Unlock()
		return cloneEnv(hit.env), nil
	}
	fl, shared := m.inflight[p.Name]
	if !shared {
		generation := m.generation
		fl = &flight{done: make(chan struct{})}
		m.inflight[p.Name] = fl
		go func() {
			env, err := m.fetchEnvironment(p)
			m.mu.Lock()
			if err == nil && generation == m.generation {
				m.held[p.Name] = heldEnv{env: env, expiresAt: m.now() + ttl}
			}
			if m.inflight[p.Name] == fl {
				delete(m.inflight, p.Name)
			}
			m.mu.Unlock()
			fl.env, fl.err = env, err
			close(fl.done)
		}()
	}
	m.mu.Unlock()
	<-fl.done
	if fl.err != nil {
		return nil, fl.err
	}
	return cloneEnv(fl.env), nil
}

func (m *Manager) pruneHeldSecretsLocked(now float64) {
	for key, held := range m.heldSecrets {
		if now >= held.expiresAt {
			delete(m.heldSecrets, key)
		}
	}
}

func (m *Manager) heldSecretValues(token string, refs *jscompat.Object) (found, missing *jscompat.Object) {
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneHeldSecretsLocked(now)
	found, missing = jscompat.NewObject(), jscompat.NewObject()
	for _, key := range refs.Keys() {
		if key == "__proto__" {
			continue
		}
		v, _ := refs.Get(key)
		ref, _ := v.(string)
		if hit, ok := m.heldSecrets[secretKey(token, ref)]; ok && now < hit.expiresAt {
			found.Set(key, hit.value)
		} else {
			missing.Set(key, ref)
		}
	}
	return found, missing
}

func (m *Manager) fetchSecrets(account, token string, refs *jscompat.Object) (*jscompat.Object, error) {
	if err := m.ReserveOpCall(account, "this credentialed command"); err != nil {
		return nil, err
	}
	dir, envFile, err := m.MakeRefsDir()
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(envFile, jscompat.ToUTF8(RefsFileText(refs)), 0o600); err != nil {
		return nil, err
	}
	res := childproc.Run(childproc.Spec{
		File:      m.cfg.OpPath,
		Args:      []string{"run", "--env-file=" + envFile, "--no-masking", "--", m.cfg.EnvBin, "-0"},
		Env:       m.baseEnv(token),
		Timeout:   m.timeout(),
		MaxBuffer: secretsMaxBuffer,
	})
	if res.Failed {
		msg := capMessage(res.Message)
		output := res.Stderr
		if output == "" {
			output = msg
		}
		m.StartCooldownIfRateLimited(account, output, ReportedByOp)
		if unsupported.Test(asciiLower(res.Stderr)) {
			return nil, &SecretResolveError{Message: "this op does not support the held-secret resolve: " + msg}
		}
		return nil, opError("op run could not resolve the references: " + msg)
	}
	values := jscompat.NewObject()
	for _, entry := range strings.Split(res.Stdout, "\x00") {
		eq := strings.IndexByte(entry, '=')
		if eq <= 0 {
			continue
		}
		key := entry[:eq]
		if _, own := refs.Get(key); own && key != "__proto__" {
			values.Set(key, entry[eq+1:])
		}
	}
	for _, key := range refs.Keys() {
		v, present := values.Get(key)
		if !present {
			return nil, &SecretResolveError{Message: "op run returned no value for " + key}
		}
		if v == Concealed {
			return nil, &SecretResolveError{Message: "op run masked " + key + " despite --no-masking"}
		}
	}
	return values, nil
}

func (m *Manager) ResolveSecrets(account, token string, refs *jscompat.Object) (*jscompat.Object, error) {
	ttl := m.SecretHoldTTL()
	found, missing := m.heldSecretValues(token, refs)
	if missing.Len() == 0 {
		m.mu.Lock()
		m.stats.Hits++
		m.mu.Unlock()
		return found, nil
	}
	m.mu.Lock()
	m.stats.Misses++
	m.mu.Unlock()
	flightKey := flightKeyFor(token, missing)

	m.mu.Lock()
	fl, shared := m.secretInflight[flightKey]
	if !shared {
		generation := m.generation
		fl = &flight{done: make(chan struct{})}
		m.secretInflight[flightKey] = fl
		go func() {
			values, err := m.fetchSecrets(account, token, missing)
			m.mu.Lock()
			if err == nil && generation == m.generation {
				expiresAt := m.now() + ttl
				for _, key := range missing.Keys() {
					ref, _ := missing.Get(key)
					value, _ := values.Get(key)
					m.heldSecrets[secretKey(token, ref.(string))] = heldSecret{value: value.(string), expiresAt: expiresAt}
				}
			}
			if m.secretInflight[flightKey] == fl {
				delete(m.secretInflight, flightKey)
			}
			m.mu.Unlock()
			fl.env, fl.err = values, err
			close(fl.done)
		}()
	}
	m.mu.Unlock()
	<-fl.done
	if fl.err != nil {
		return nil, fl.err
	}
	merged := found.Clone()
	for _, key := range fl.env.Keys() {
		v, _ := fl.env.Get(key)
		merged.Set(key, v)
	}
	return merged, nil
}

func flightKeyFor(token string, missing *jscompat.Object) string {
	pairs := make([][2]string, 0, missing.Len())
	for _, key := range missing.Keys() {
		v, _ := missing.Get(key)
		ref, _ := v.(string)
		pairs = append(pairs, [2]string{key, ref})
	}
	sort.SliceStable(pairs, func(i, j int) bool {
		return jscompat.CompareUnits(pairs[i][0]+","+pairs[i][1], pairs[j][0]+","+pairs[j][1])
	})
	list := make([]any, len(pairs))
	for i, p := range pairs {
		list[i] = []any{p[0], p[1]}
	}
	text, err := jscompat.Marshal(list)
	if err != nil {
		panic(errors.New("flight key"))
	}
	sum := sha256.Sum256(jscompat.ToUTF8(token))
	return hex.EncodeToString(sum[:]) + "\x00" + text
}

func MaskSecretValues(text string, values []string) string {
	seen := map[string]bool{}
	ordered := []string{}
	for _, v := range values {
		if v != "" && !seen[v] {
			seen[v] = true
			ordered = append(ordered, v)
		}
	}
	sort.SliceStable(ordered, func(i, j int) bool { return jscompat.Len(ordered[i]) > jscompat.Len(ordered[j]) })
	for _, v := range ordered {
		text = strings.ReplaceAll(text, v, Concealed)
	}
	return text
}
