package sudo

import "testing"

func TestCommandShapeRefusesWhatCouldPassAsRunnerFlagsOrEnvAssignments(t *testing.T) {
	for _, command := range []string{"HOME=/home/agentrun", "A=b", "=x", "/srv/agent/x=y/bin", "--fresh-dir", "--setenv", "-q", "-"} {
		body := `{"command":` + jsonString(command) + `,"args":["badger","faults","list"]}`
		if _, refused := ExecIntakeError(req(t, body)); !refused {
			t.Errorf("refused command: %s", command)
		}
	}
	for _, command := range []string{"badger", "/usr/bin/gh", "rwx", "git", "python3", "a-b", "x.y_z"} {
		body := `{"command":` + jsonString(command) + `,"args":[]}`
		if got, refused := ExecIntakeError(req(t, body)); refused {
			t.Errorf("allowed command: %s: %s", command, got)
		}
	}
	if _, refused := ExecIntakeError(req(t, `{"command":"rwx","args":["--output=/srv/agent/x","-q","A=b"]}`)); refused {
		t.Error("an equals sign or leading dash in an argument is fine")
	}
	if _, refused := ExecIntakeError(req(t, `{}`)); refused {
		t.Error("a request with no command (write, policy, aws login) is unaffected")
	}
}

func jsonString(s string) string { return `"` + s + `"` }
