package main

import (
	"bytes"
	"testing"
)

func flatten(items []inputItem) (plain []byte, wheels []wheelEvent) {
	for _, it := range items {
		if it.Wheel != nil {
			wheels = append(wheels, *it.Wheel)
			continue
		}
		plain = append(plain, it.Data...)
	}
	return plain, wheels
}

func parseAll(chunks ...string) (plain []byte, wheels []wheelEvent) {
	var p inputParser
	var items []inputItem
	for _, c := range chunks {
		items = append(items, p.Feed([]byte(c))...)
	}
	items = append(items, p.Flush()...)
	return flatten(items)
}

func TestInputParserExtractsWheelNotchesAndKeepsOtherBytes(t *testing.T) {
	plain, wheels := parseAll("ab\x1b[<64;1;1M\x1b[<65;1;1Mcd\x1b[<68;3;4Mé")
	if string(plain) != "abcdé" {
		t.Fatalf("plain %q", plain)
	}
	if len(wheels) != 3 || !wheels[0].Up || wheels[1].Up || !wheels[2].Up || wheels[2].Cx != 3 || wheels[2].Cy != 4 {
		t.Fatalf("wheels %+v", wheels)
	}
	if string(wheels[0].Raw) != "\x1b[<64;1;1M" {
		t.Fatalf("raw %q", wheels[0].Raw)
	}
}

func TestInputParserLeavesNonWheelSequencesAlone(t *testing.T) {
	for _, in := range []string{
		"\x1b[A", "\x1bOA", "\x1b", "\x1b[<0;1;1M", "\x1b[<0;1;1m", "\x1b[<64;1;1m", "\x1b[200~paste\x1b[201~", "\x03\x7f\t", "\x1b[<", "\x1b[<64;1;", "\x1b[<x",
	} {
		plain, wheels := parseAll(in)
		if len(wheels) != 0 || string(plain) != in {
			t.Errorf("%q became plain %q wheels %v", in, plain, wheels)
		}
	}
}

func TestInputParserIsIndependentOfChunkBoundaries(t *testing.T) {
	in := "x\x1b[<64;12;7M\xe6\x97\xa5\x1b[Ay\x1b[<65;1;1M\x1b[<0;5;5M!"
	wantPlain, wantWheels := parseAll(in)
	if string(wantPlain) != "x日\x1b[Ay\x1b[<0;5;5M!" || len(wantWheels) != 2 {
		t.Fatalf("baseline %q %v", wantPlain, wantWheels)
	}
	for i := 0; i <= len(in); i++ {
		for j := i; j <= len(in); j++ {
			plain, wheels := parseAll(in[:i], in[i:j], in[j:])
			if !bytes.Equal(plain, wantPlain) || len(wheels) != len(wantWheels) {
				t.Fatalf("split %d,%d: %q %v", i, j, plain, wheels)
			}
		}
	}
}

func TestInputParserHoldsAnIncompleteRuneUntilItCompletes(t *testing.T) {
	var p inputParser
	if items := p.Feed([]byte("a\xe6\x97")); string(flattenPlain(items)) != "a" || !p.Pending() {
		t.Fatalf("should hold the partial rune, pending=%v", p.Pending())
	}
	if items := p.Feed([]byte("\xa5!")); string(flattenPlain(items)) != "日!" || p.Pending() {
		t.Fatalf("rune not completed: %q", flattenPlain(items))
	}
	p.Feed([]byte("\xe6"))
	if got := flattenPlain(p.Flush()); string(got) != "\xe6" || p.Pending() {
		t.Fatalf("flush must release the held bytes, got %q", got)
	}
}

func TestInputParserNeverStallsOnALongBogusSequence(t *testing.T) {
	bogus := "\x1b[<" + string(bytes.Repeat([]byte("1;"), 30)) + "M"
	plain, wheels := parseAll(bogus)
	if string(plain) != bogus || len(wheels) != 0 {
		t.Fatalf("plain %q", plain)
	}
}

func TestInputParserEscapeAloneIsHeldForTheFlushTimer(t *testing.T) {
	var p inputParser
	if items := p.Feed([]byte("\x1b")); len(items) != 0 || !p.PendingIsEscape() {
		t.Fatal("a lone ESC must wait for the escape timer")
	}
	if got := flattenPlain(p.Flush()); string(got) != "\x1b" {
		t.Fatalf("flush %q", got)
	}
}

func flattenPlain(items []inputItem) []byte {
	plain, _ := flatten(items)
	return plain
}

func TestWheelBytesRouting(t *testing.T) {
	up := &wheelEvent{Up: true, Cx: 1, Cy: 1, Raw: []byte("\x1b[<64;1;1M")}
	down := &wheelEvent{Up: false, Cx: 1, Cy: 1, Raw: []byte("\x1b[<65;1;1M")}
	cases := []struct {
		name  string
		w     *wheelEvent
		modes map[int]bool
		alt   bool
		want  string
	}{
		{"sgr tracking passes through", up, map[int]bool{1000: true, 1006: true}, false, "\x1b[<64;1;1M"},
		{"button tracking sgr", down, map[int]bool{1002: true, 1006: true}, true, "\x1b[<65;1;1M"},
		{"x10 encodes", up, map[int]bool{1000: true}, false, "\x1b[M`!!"},
		{"x10 down", down, map[int]bool{1003: true}, false, "\x1b[Ma!!"},
		{"alt screen arrows", up, map[int]bool{1007: true}, true, "\x1b[A"},
		{"alt screen arrows down", down, map[int]bool{1007: true}, true, "\x1b[B"},
		{"application cursor keys", up, map[int]bool{1007: true, 1: true}, true, "\x1bOA"},
		{"alt screen without 1007", up, map[int]bool{}, true, ""},
		{"primary screen", up, map[int]bool{1007: true}, false, ""},
		{"x10 out of range", &wheelEvent{Up: true, Cx: 200, Cy: 1}, map[int]bool{1000: true}, false, ""},
	}
	for _, c := range cases {
		if got := wheelBytes(c.w, c.modes, c.alt); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

func TestValidUTF8ReplacesEachInvalidByteWithoutDroppingOthers(t *testing.T) {
	if got := validUTF8([]byte("a\xffb\xfe\xfdc日")); got != "a�b��c日" {
		t.Fatalf("got %q", got)
	}
}
