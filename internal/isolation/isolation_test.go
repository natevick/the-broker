package isolation

import (
	"slices"
	"testing"
)

func TestModeFor(t *testing.T) {
	for _, c := range []struct {
		refs, injected int
		home           bool
		want           Mode
	}{{0, 0, false, None}, {0, 0, true, Home}, {1, 0, false, Credentialed}, {0, 1, true, Credentialed}, {3, 2, false, Credentialed}} {
		if got := ModeFor(c.refs, c.injected, c.home); got != c.want {
			t.Errorf("%+v: got %s", c, got)
		}
	}
}

func TestNoIsolationAddsNothing(t *testing.T) {
	got := RunnerIsolation("gh", "/empty", None, "/runner", "/etc/the-broker")
	if len(got.FreshDirs) != 0 || len(got.Env) != 0 {
		t.Errorf("got %+v", got)
	}
}

func TestHomeIsolationPointsEveryHomeVariableAtTheEmptyDirectory(t *testing.T) {
	got := RunnerIsolation("gh", "/empty", Home, "/runner", "/etc/the-broker")
	want := []string{"HOME=/empty", "XDG_CONFIG_HOME=/empty", "XDG_CACHE_HOME=/empty", "XDG_DATA_HOME=/empty", "XDG_STATE_HOME=/empty", "GH_CONFIG_DIR=/empty"}
	if !slices.Equal(got.Env, want) || len(got.FreshDirs) != 0 {
		t.Errorf("got %+v", got)
	}
}

func TestCredentialedIsolationPinsConfigAndGivesGhAFreshCacheDirectory(t *testing.T) {
	got := RunnerIsolation("gh", "/empty", Credentialed, "/runner", "/etc/the-broker")
	if !slices.Equal(got.FreshDirs, []string{"XDG_CACHE_HOME"}) {
		t.Errorf("fresh dirs %v", got.FreshDirs)
	}
	if slices.Contains(got.Env, "XDG_CACHE_HOME=/empty") {
		t.Error("a fresh directory replaces the shared empty one")
	}
	for _, want := range []string{"HOME=/empty", "AWS_CONFIG_FILE=/dev/null", "AWS_SHARED_CREDENTIALS_FILE=/dev/null", "GIT_CONFIG_GLOBAL=/etc/the-broker/gitconfig", "CURL_HOME=/etc/the-broker/curlhome", "FLY_CONFIG_DIR=/runner/.fly", "AGENT_GH_AUDIT=/runner/.local/state/agent-gh-audit.jsonl", "DOCKER_CONFIG=/empty"} {
		if !slices.Contains(got.Env, want) {
			t.Errorf("missing %s in %v", want, got.Env)
		}
	}
	if crunchy := RunnerIsolation("crunchy", "/empty", Credentialed, "/runner", "/e"); !slices.Equal(crunchy.FreshDirs, []string{"XDG_CONFIG_HOME"}) {
		t.Errorf("crunchy: %v", crunchy.FreshDirs)
	}
}
