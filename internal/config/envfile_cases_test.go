package config

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var envFileCaseNames = []string{"LE_PLAIN", "LE_SPACED", "LE_DQ", "LE_SQ", "LE_MIXED", "LE_EMPTY", "LE_EQ", "LE_CRLF", "LE_INLINE", "LE_PRESET", "LE_AFTER", "LE_INDENT", "LE_NOVAL", "export LE_EXPORT", "LE_HASH"}

func loadCaseEnvFile(t *testing.T, body string, preset map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "case.env")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range envFileCaseNames {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	for name, value := range preset {
		t.Setenv(name, value)
	}
	t.Setenv("BROKER_ENV_FILE", file)
	var log bytes.Buffer
	LoadEnvFile(os.LookupEnv, os.Setenv, dir, &log)
	return strings.Replace(log.String(), file, "FILE", 1)
}

func TestCaseEnvFileLines(t *testing.T) {
	body := strings.Join([]string{
		"LE_PLAIN=one",
		"  LE_SPACED  =  two words  ",
		`LE_DQ="double quoted"`,
		"LE_SQ='single quoted'",
		`LE_MIXED="half quoted'`,
		"LE_EMPTY=",
		"LE_EQ=a=b=c",
		"# a comment",
		"",
		"   # an indented comment",
		"=nokey",
		"LE_NOVAL",
		"LE_INLINE=value # not a comment",
		"\tLE_INDENT=tabbed",
		"export LE_EXPORT=x",
		"LE_HASH=#kept",
	}, "\n") + "\n"
	logged := loadCaseEnvFile(t, body, nil)
	for _, c := range []struct{ label, key, want string }{
		{"E1: a KEY=VALUE line sets the variable", "LE_PLAIN", "one"},
		{"E2: key and value are trimmed", "LE_SPACED", "two words"},
		{"E3: one layer of double quotes is removed", "LE_DQ", "double quoted"},
		{"E4: one layer of single quotes is removed", "LE_SQ", "single quoted"},
		{"E5: mismatched quotes are kept as written", "LE_MIXED", `"half quoted'`},
		{"E6: an empty value sets an empty string", "LE_EMPTY", ""},
		{"E7: only the first = splits key from value", "LE_EQ", "a=b=c"},
		{"E8: a trailing comment is part of the value", "LE_INLINE", "value # not a comment"},
		{"E9: leading whitespace on a line is ignored", "LE_INDENT", "tabbed"},
		{"E12: export is not parsed, the whole word is the key", "export LE_EXPORT", "x"},
		{"E13: a value may start with #", "LE_HASH", "#kept"},
	} {
		if got, set := os.LookupEnv(c.key); !set || got != c.want {
			t.Errorf("%s: %q (set %v)", c.label, got, set)
		}
	}
	if got, set := os.LookupEnv("LE_NOVAL"); set {
		t.Errorf("E10: a line with no = is skipped: %q", got)
	}
	for _, entry := range ParseEnvFile(body, func(string) bool { return false }) {
		if entry.Key == "" || entry.Value == "nokey" {
			t.Errorf("E11: a line whose = is first sets no variable: %+v", entry)
		}
	}
	if logged != "[env] loaded 11 vars from FILE\n" {
		t.Errorf("E14: the summary counts the variables it set and names the file: %q", logged)
	}
}

func TestCaseEnvFileCrlfPresetAndEmpty(t *testing.T) {
	loadCaseEnvFile(t, "LE_CRLF=windows\r\nLE_AFTER=next\r\n", nil)
	if a, b := os.Getenv("LE_CRLF"), os.Getenv("LE_AFTER"); a != "windows" || b != "next" {
		t.Errorf("C1: CRLF line endings leave no carriage return in the value: %q %q", a, b)
	}
	logged := loadCaseEnvFile(t, "LE_PRESET=from-file\nLE_AFTER=from-file\n", map[string]string{"LE_PRESET": "from-env"})
	if got := os.Getenv("LE_PRESET"); got != "from-env" {
		t.Errorf("W1: a variable already in the environment wins over the file: %q", got)
	}
	if got := os.Getenv("LE_AFTER"); got != "from-file" {
		t.Errorf("W2: the other variables in the file still load: %q", got)
	}
	if logged != "[env] loaded 1 vars from FILE\n" {
		t.Errorf("W3: the summary does not count the one that was skipped: %q", logged)
	}
	loadCaseEnvFile(t, "LE_PRESET=from-file\n", map[string]string{"LE_PRESET": ""})
	if got, set := os.LookupEnv("LE_PRESET"); !set || got != "" {
		t.Errorf("W4: an empty variable in the environment still wins: %q", got)
	}
	if got := loadCaseEnvFile(t, "", nil); got != "[env] loaded 0 vars from FILE\n" {
		t.Errorf("M2: an empty file loads zero variables and says so: %q", got)
	}
}

func TestCaseEnvFileDefaultsToTheWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, ".env")
	if err := os.WriteFile(file, []byte("LE_PLAIN=from-cwd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"LE_PLAIN", "BROKER_ENV_FILE"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	var log bytes.Buffer
	LoadEnvFile(os.LookupEnv, os.Setenv, dir, &log)
	if got := os.Getenv("LE_PLAIN"); got != "from-cwd" || log.String() != "[env] loaded 1 vars from "+file+"\n" {
		t.Errorf("D1: with no BROKER_ENV_FILE the .env in the working directory is read: %q %q", got, log.String())
	}
}
