package jscompat

import (
	"math"
	"testing"
)

func same(a, b float64) bool { return a == b || (math.IsNaN(a) && math.IsNaN(b)) }

func TestToNumber(t *testing.T) {
	cases := map[string]float64{
		"": 0, "  ": 0, "42": 42, "-42": -42, "+4": 4, ".5": 0.5, "5.": 5, "1e3": 1000, "0x1F": 31, "0o17": 15, "0b11": 3, "010": 10,
		"\u00a07\u00a0": 7, "Infinity": math.Inf(1), "-Infinity": math.Inf(-1), "1e999": math.Inf(1),
		"abc": math.NaN(), "12px": math.NaN(), "1_0": math.NaN(), "-0x10": math.NaN(), "0x": math.NaN(), "infinity": math.NaN(),
		"\u00857": math.NaN(), "1e": math.NaN(), ".": math.NaN(), "0x1.8": math.NaN(), "0x1p3": math.NaN(), "\uff11": math.NaN(),
	}
	for in, want := range cases {
		if got := ToNumber(in); !same(got, want) {
			t.Errorf("ToNumber(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestParseInt10(t *testing.T) {
	cases := map[string]float64{
		"42": 42, "  -7.9": -7, "0x10": 0, "12px": 12, "+5": 5, "0007": 7, "abc": math.NaN(), "": math.NaN(), "-": math.NaN(),
		"123456789012345678901": 123456789012345678901,
	}
	for in, want := range cases {
		if got := ParseInt10(in); !same(got, want) {
			t.Errorf("ParseInt10(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestTrim(t *testing.T) {
	if got := Trim("\ufeff\u00a0 x y\u3000\n"); got != "x y" {
		t.Errorf("got %q", got)
	}
	if got := Trim("\u0085x\u180e"); got != "\u0085x\u180e" {
		t.Errorf("NEL and the Mongolian vowel separator are not JS whitespace, got %q", got)
	}
	if got := TrimLeft("  x "); got != "x " {
		t.Errorf("got %q", got)
	}
}
