package op

import (
	"os"
	"slices"
	"strings"
	"testing"

	"broker/internal/jscompat"
)

func TestLoadProfilesBuildsProfilesAndExplainsExclusions(t *testing.T) {
	got := LoadProfiles([]string{
		"OP_ACCOUNT_Fake-One_TOKEN=tok-1",
		"OP_PROFILE_Work-Env_ACCOUNT=FAKE-ONE",
		"OP_PROFILE_Work-Env_ENV=env-work",
		"OP_PROFILE_NO_ACCOUNT_ENV=env-x",
		"OP_PROFILE_NO_ENV_ACCOUNT=fake_one",
		"OP_PROFILE_NO_TOKEN_ACCOUNT=ghost",
		"OP_PROFILE_NO_TOKEN_ENV=env-y",
		"OP_PROFILE_EMPTY_ACCOUNT=",
		"OP_ACCOUNT_BLANK_TOKEN=",
		"PATH=/usr/bin",
	})
	want := Profile{Name: "work_env", Account: "fake_one", Token: "tok-1", EnvID: "env-work"}
	if len(got.Profiles) != 1 || got.Profiles["work_env"] != want {
		t.Errorf("profiles: %+v", got.Profiles)
	}
	wantWarnings := []string{
		"profile 'no_account': missing OP_PROFILE_NO_ACCOUNT_ACCOUNT — excluded",
		"profile 'no_env': missing OP_PROFILE_NO_ENV_ENV — excluded",
		"profile 'no_token': references account 'ghost' but OP_ACCOUNT_GHOST_TOKEN is not set — excluded",
	}
	if !slices.Equal(got.Warnings, wantWarnings) {
		t.Errorf("warnings: %q", got.Warnings)
	}
}

func TestLoadProfilesReadsTheNameThroughGreedyMatchingAndSkipsLineBreaks(t *testing.T) {
	got := LoadProfiles([]string{
		"OP_ACCOUNT_A_TOKEN_TOKEN=t",
		"OP_PROFILE_X_ENV_ACCOUNT=a_token",
		"OP_PROFILE_X_ENV_ENV=e",
		"OP_PROFILE_NL\nX_ACCOUNT=a_token",
	})
	if p, ok := got.Profiles["x_env"]; !ok || p.Account != "a_token" {
		t.Errorf("a name may itself end in _ENV: %+v", got.Profiles)
	}
	if len(got.Profiles) != 1 || len(got.Warnings) != 0 {
		t.Errorf("a key whose name holds a line break matches no pattern: %+v %q", got.Profiles, got.Warnings)
	}
}

func TestProfileNamesSortByUTF16UnitsAndUppercaseWithSpecialCasing(t *testing.T) {
	m := &Manager{registry: LoadProfiles([]string{
		"OP_ACCOUNT_Z_TOKEN=t",
		"OP_PROFILE_\U0001F600_ACCOUNT=z", "OP_PROFILE_\U0001F600_ENV=e",
		"OP_PROFILE_\uFFFD_ACCOUNT=z", "OP_PROFILE_\uFFFD_ENV=e",
		"OP_PROFILE_ß_ACCOUNT=z", "OP_PROFILE_ß_ENV=e",
	})}
	if got := m.ListProfiles(); !slices.Equal(got, []string{"ß", "\U0001F600", "\uFFFD"}) {
		t.Errorf("names sort by UTF-16 units: an astral name falls between U+00DF and U+FFFD: %q", got)
	}
	broken := LoadProfiles([]string{"OP_PROFILE_ß_ENV=e"})
	if len(broken.Warnings) != 1 || !strings.Contains(broken.Warnings[0], "OP_PROFILE_SS_ACCOUNT") {
		t.Errorf("toUpperCase uses the full case mapping: %q", broken.Warnings)
	}
}

func TestParseDotenv(t *testing.T) {
	got := ParseDotenv("# comment\r\n  A=1\r\n\"Q\"=\"quoted\"\nB='single'\nC=\"mixed'\nD=\"\nE=x=y\n=novalue\nnoequals\n__proto__=polluted\n  key with space = v \n10=ten\n2=two\n")
	pairs := []string{}
	for _, k := range got.Keys() {
		v, _ := got.Get(k)
		pairs = append(pairs, k+"="+v.(string))
	}
	want := []string{"2=two", "10=ten", "A=1", "\"Q\"=quoted", "B=single", "C=\"mixed'", "D=", "E=x=y", "key with space= v "}
	if !slices.Equal(pairs, want) {
		t.Errorf("got %q", pairs)
	}
	if _, ok := got.Get("__proto__"); ok {
		t.Error("a __proto__ line sets no own key, as an assignment to __proto__ does not")
	}
}

func TestMaskSecretValuesIsLongestFirstAndIgnoresEmptyAndDuplicates(t *testing.T) {
	if got := MaskSecretValues("xabcdefx abc", []string{"abc", "abcdef", "", "abc"}); got != "x<concealed by 1Password>x <concealed by 1Password>" {
		t.Errorf("got %q", got)
	}
	if got := MaskSecretValues("a😀b", []string{"😀"}); got != "a<concealed by 1Password>b" {
		t.Errorf("got %q", got)
	}
}

func TestStateFileShapesLoadAsTypeScriptLoadsThem(t *testing.T) {
	cases := map[string]struct {
		file   string
		reads  string
		warned bool
	}{
		"object":        {`{"a":[1,2,"x",null,1e999],"b":5,"c":[3]}`, `{"a":2,"c":1}`, false},
		"array":         {`[[1],[2,3],"s"]`, `{"0":1,"1":2}`, false},
		"null":          {`null`, `{}`, true},
		"number":        {`5`, `{}`, false},
		"string":        {`"abc"`, `{}`, false},
		"unparseable":   {`{`, `{}`, true},
		"empty":         {``, `{}`, true},
		"integer first": {`{"z":[1],"3":[1],"1":[1]}`, `{"1":1,"3":1,"z":1}`, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, holdProfiles)
			f.clock.ms = 10
			if err := os.WriteFile(f.stateOp, []byte(c.file), 0o600); err != nil {
				t.Fatal(err)
			}
			hold, _ := f.mgr.Status().Get("secretHold")
			reads, _ := hold.(*jscompat.Object).Get("readsLast10m")
			text, _ := jscompat.Marshal(reads)
			if text != c.reads {
				t.Errorf("readsLast10m %s, want %s", text, c.reads)
			}
			if warned := strings.Contains(f.warned.String(), "read-count state unreadable"); warned != c.warned {
				t.Errorf("warned %v: %q", warned, f.warned.String())
			}
		})
	}
}

func TestStatusHasTheTypeScriptShape(t *testing.T) {
	f := newFixture(t, map[string]string{"a": "fake"})
	text, _ := jscompat.Marshal(f.mgr.Status())
	want := `{"profiles":[{"name":"a","account":"fake","environmentId":"env-a"}],"warnings":[],"secretHold":{"ttlMs":600000,"held":0,"hits":0,"misses":0,"fallbacks":0,"readsLast10m":{}}}`
	if text != want {
		t.Errorf("got %s", text)
	}
}
