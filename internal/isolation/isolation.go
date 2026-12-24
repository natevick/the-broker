package isolation

import "slices"

type Mode string

const (
	None         Mode = "none"
	Home         Mode = "home"
	Credentialed Mode = "credentialed"
)

type Runner struct {
	FreshDirs []string
	Env       []string
}

var homeVars = []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "GH_CONFIG_DIR"}

var freshDirVars = map[string][]string{
	"crunchy": {"XDG_CONFIG_HOME"},
	"gh":      {"XDG_CACHE_HOME"},
}

func credentialedFixedEnv(hostEtc string) []string {
	return []string{
		"CURL_HOME=" + hostEtc + "/curlhome",
		"GIT_CONFIG_GLOBAL=" + hostEtc + "/gitconfig",
		"AWS_CONFIG_FILE=/dev/null",
		"AWS_SHARED_CREDENTIALS_FILE=/dev/null",
		"PSQLRC=/dev/null",
		"KUBECTL_KUBERC=false",
		"PYTHONNOUSERSITE=1",
		"NPM_CONFIG_USERCONFIG=/dev/null",
	}
}

func ModeFor(refCount, injectedCount int, isolatedHome bool) Mode {
	if refCount > 0 || injectedCount > 0 {
		return Credentialed
	}
	if isolatedHome {
		return Home
	}
	return None
}

func RunnerIsolation(cmd, emptyDir string, mode Mode, runnerHome, hostEtc string) Runner {
	if mode == None {
		return Runner{FreshDirs: []string{}, Env: []string{}}
	}
	freshDirs := []string{}
	if mode == Credentialed {
		freshDirs = append(freshDirs, freshDirVars[cmd]...)
	}
	env := []string{}
	for _, name := range homeVars {
		if !slices.Contains(freshDirs, name) {
			env = append(env, name+"="+emptyDir)
		}
	}
	if mode == Credentialed {
		env = append(env, credentialedFixedEnv(hostEtc)...)
		env = append(env, "DOCKER_CONFIG="+emptyDir, "FLY_CONFIG_DIR="+runnerHome+"/.fly", "AGENT_GH_AUDIT="+runnerHome+"/.local/state/agent-gh-audit.jsonl")
	}
	return Runner{FreshDirs: freshDirs, Env: env}
}
