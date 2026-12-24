package jscompat

import "testing"

func TestSliceCutsAstralCharacterInTwoUnits(t *testing.T) {
	got, err := Marshal(Slice("abcdefg\U0001F600", 0, 8))
	if err != nil || got != `"abcdefg\ud83d"` {
		t.Fatalf("got %s, %v", got, err)
	}
}

func TestLengths(t *testing.T) {
	cases := []struct {
		in                  string
		units, points, size int
	}{
		{"", 0, 0, 0},
		{"\U0001F600", 2, 1, 4},
		{"e\u0301", 2, 2, 3},
		{"\u65e5\u672c", 2, 2, 6},
	}
	for _, c := range cases {
		if Len(c.in) != c.units || CodePointLen(c.in) != c.points || len(ToUTF8(c.in)) != c.size {
			t.Errorf("%q: got %d %d %d", c.in, Len(c.in), CodePointLen(c.in), len(ToUTF8(c.in)))
		}
	}
}

func TestMarshalMatchesJSONStringify(t *testing.T) {
	obj := NewObject()
	obj.Set("b", 1.0)
	obj.Set("10", "<>&\u2028")
	obj.Set("2", -0.0)
	obj.Set("a", FromUnits([]uint16{0xD800}))
	got, err := Marshal(obj)
	want := "{\"2\":0,\"10\":\"<>&\u2028\",\"b\":1,\"a\":\"\\ud800\"}"
	if err != nil || got != want {
		t.Fatalf("got %s, %v", got, err)
	}
}

func TestFormatNumber(t *testing.T) {
	cases := map[float64]string{
		1e21: "1e+21", 1e20: "100000000000000000000", 1e-7: "1e-7", 1e-6: "0.000001",
		123456789012345680000: "123456789012345680000", 0.30000000000000004: "0.30000000000000004",
		5e-324: "5e-324", -1.5: "-1.5", 100: "100", 1.5e300: "1.5e+300",
	}
	for in, want := range cases {
		if got := FormatNumber(in); got != want {
			t.Errorf("%v: got %s want %s", in, got, want)
		}
	}
}

func TestParseRejectsWhatJSONParseRejects(t *testing.T) {
	for _, bad := range []string{"", "01", "[1,]", "{\"a\":1,}", "'a'", "\"a\tb\"", "\ufeff1", "1 2", "+1", ".5"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestSpaceClassIncludesUnicodeSpaces(t *testing.T) {
	re, err := Compile(`^\s+$`, "")
	if err != nil {
		t.Fatal(err)
	}
	if !re.Test("\u00a0\u2028\ufeff\u3000\v") || re.Test("\u200b") || re.Test("\u0085") {
		t.Fatal("\\s does not follow the ECMAScript set")
	}
}

func TestDotExcludesJSLineTerminators(t *testing.T) {
	re, _ := Compile(`^a.b$`, "")
	for _, sep := range []string{"\n", "\r", "\u2028", "\u2029"} {
		if re.Test("a" + sep + "b") {
			t.Errorf(". matched %q", sep)
		}
	}
}

func TestCompileRefusesLookaheadAndBackreference(t *testing.T) {
	for _, src := range []string{`a(?=b)`, `(a)\1`, `(?<=a)b`} {
		if _, err := Compile(src, ""); err == nil {
			t.Errorf("accepted %s", src)
		}
	}
}

func TestYAMLLoadFollowsJsYaml(t *testing.T) {
	cases := map[string]string{
		"a: yes":      `{"a":"yes"}`,
		"a: 0777":     `{"a":777}`,
		"a: 1_000":    `{"a":"1_000"}`,
		"1: a\n~: b":  `{"1":"a","null":"b"}`,
		"a: 2001-1-1": `{"a":"2001-1-1"}`,
		"a: .inf":     `{"a":null}`,
	}
	for in, want := range cases {
		v, err := YAMLLoad(in)
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		if got, _ := Marshal(v); got != want {
			t.Errorf("%q: got %s want %s", in, got, want)
		}
	}
	for _, bad := range []string{"a: 1\na: 2", "a: 1\n---\nb: 2", "a:\n\t- 1", "a: &x [*x]"} {
		if _, err := YAMLLoad(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestToUpperUsesTheFullCaseMapping(t *testing.T) {
	for in, want := range map[string]string{"abc-1": "ABC-1", "ß": "SS", "ŉ": "ʼN", "ǰ": "J̌", "ﬁ": "FI", "i": "I", "é": "É"} {
		if got := ToUpper(in); got != want {
			t.Errorf("ToUpper(%q) = %q, want %q", in, got, want)
		}
	}
	if got := ToUpper("a" + FromUnits([]uint16{0xD800}) + "b"); got != "A"+FromUnits([]uint16{0xD800})+"B" {
		t.Errorf("a lone surrogate passes through: %q", got)
	}
}

func TestSortUnitsOrdersByUTF16UnitNotCodePoint(t *testing.T) {
	values := []string{"\uffff", "\U0001F600", "b", "a", "ab", ""}
	SortUnits(values)
	want := []string{"", "a", "ab", "b", "\U0001F600", "\uffff"}
	for i := range want {
		if values[i] != want[i] {
			t.Fatalf("got %q, want %q", values, want)
		}
	}
}

func TestMatchAllReturnsEveryNonOverlappingMatchLikeAGlobalMatch(t *testing.T) {
	re, err := Compile(`[A-Z]{4}-[A-Z]{4}`, "")
	if err != nil {
		t.Fatal(err)
	}
	got := re.MatchAll("ABCD-EFGH x WXYZ-QRST ABCD-EFG")
	if len(got) != 2 || got[0] != "ABCD-EFGH" || got[1] != "WXYZ-QRST" {
		t.Fatalf("got %q", got)
	}
	if none := re.MatchAll("nothing"); len(none) != 0 {
		t.Fatalf("got %q", none)
	}
}
