package hostexec

import (
	"testing"
	"time"
)

const sleepingSudoScript = `#!/bin/sh
echo "$*" >> "%SUDOLOG%"
exec sleep 30
`

func TestATimeoutKillsTheRunAndAnUnsetTimeoutDoesNot(t *testing.T) {
	f := newFixture(t, ".hostexec-timeout.", secretOpScript, sleepingSudoScript, nil)
	started := time.Now()
	res, err := f.host.Exec([]string{"true"}, Options{Timeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode == 0 || time.Since(started) > 10*time.Second {
		t.Errorf("a run past its timeout is killed: %+v after %s", res, time.Since(started))
	}

	quick := newFixture(t, ".hostexec-timeout-ok.", secretOpScript, secretSudoScript, nil)
	done, err := quick.host.Exec([]string{"true"}, Options{Timeout: 30 * time.Second})
	if err != nil || done.ExitCode != 0 {
		t.Errorf("a run inside its timeout is untouched: %+v %v", done, err)
	}
}
