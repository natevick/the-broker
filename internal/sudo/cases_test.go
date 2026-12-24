package sudo

import "testing"

func TestCaseIntakeRefusesABooleanOrObjectReason(t *testing.T) {
	for label, body := range map[string]string{
		"intake refuses true":    `{"command":"echo","reason":true}`,
		`intake refuses {"a":1}`: `{"command":"echo","reason":{"a":1}}`,
	} {
		if got, refused := ExecIntakeError(req(t, body)); !refused || got != "'reason' must be a string" {
			t.Errorf("%s: %q %v", label, got, refused)
		}
	}
}
