package config

import (
	"reflect"
	"testing"
)

func TestParseUIDList(t *testing.T) {
	cases := []struct {
		in   string
		want []uint64
	}{
		{"1001", []uint64{1001}},
		{" 1001 , 1002 ", []uint64{1001, 1002}},
		{"1001,,1002,", []uint64{1001, 1002}},
		{"7,7", []uint64{7, 7}},
		{"", []uint64{}},
		{" , ", []uint64{}},
		{"1001,abc", []uint64{}},
		{"1001,-1", []uint64{}},
		{"1001,1.5", []uint64{}},
		{"1001,9007199254740993", []uint64{}},
		{"0x10", []uint64{16}},
		{"1e3", []uint64{1000}},
	}
	for _, c := range cases {
		if got := ParseUIDList(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %v, want %v", c.in, got, c.want)
		}
	}
}

func loadWith(t *testing.T, env map[string]string) *Config {
	t.Helper()
	env["BROKER_SITE_CONFIG"] = "/nonexistent/site.json"
	cfg, err := Load(func(k string) (string, bool) { v, ok := env[k]; return v, ok }, "/", "/")
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestExpectedUIDsPrefersTheVariableOverTheUserLookup(t *testing.T) {
	lookup := func(string) (uint64, bool) {
		t.Fatal("the user lookup must not run when the variable is set")
		return 0, false
	}
	if got := loadWith(t, map[string]string{"BROKER_CALLER_UIDS": "5,6"}).ExpectedUIDs(lookup); !reflect.DeepEqual(got, []uint64{5, 6}) {
		t.Errorf("got %v", got)
	}
	if got := loadWith(t, map[string]string{"BROKER_CALLER_UIDS": ""}).ExpectedUIDs(lookup); !reflect.DeepEqual(got, []uint64{}) {
		t.Errorf("an empty variable matches nobody: got %v", got)
	}
}

func TestExpectedUIDsDefaultsToTheAgentUser(t *testing.T) {
	var asked string
	lookup := func(name string) (uint64, bool) { asked = name; return 1001, true }
	if got := loadWith(t, map[string]string{}).ExpectedUIDs(lookup); !reflect.DeepEqual(got, []uint64{1001}) || asked != "agent" {
		t.Errorf("got %v after asking for %q", got, asked)
	}
	none := func(string) (uint64, bool) { return 0, false }
	if got := loadWith(t, map[string]string{}).ExpectedUIDs(none); !reflect.DeepEqual(got, []uint64{}) {
		t.Errorf("no user means nobody: got %v", got)
	}
}
