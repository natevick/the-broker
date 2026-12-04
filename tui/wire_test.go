package main

import (
	"bufio"
	"net"
	"strings"
	"testing"
	"time"
)

func TestDurationWire(t *testing.T) {
	cases := []struct {
		in   string
		want any
	}{
		{"", ""},
		{"  ", "  "},
		{"15m", "15m"},
		{"1h", "1h"},
		{"8h", "8h"},
		{"until-midnight", "until-midnight"},
		{"indefinite", "indefinite"},
		{"  1h  ", "1h"},
		{"30m", int64(1_800_000)},
		{"2h", int64(7_200_000)},
		{"7d", int64(604_800_000)},
		{"15s", int64(15_000)},
		{"500ms", int64(500)},
		{"1500", int64(90_000_000)},
		{"45", int64(2_700_000)},
		{"9999999999999999", "9999999999999999"},
		{"nope", "nope"},
		{"0m", "0m"},
		{"-1m", "-1m"},
	}
	for _, tc := range cases {
		got := durationWire(tc.in)
		if got != tc.want {
			t.Fatalf("durationWire(%q) = %#v, want %#v", tc.in, got, tc.want)
		}
	}
}

func TestDecodeWireDoesNotQueueGrantFrames(t *testing.T) {
	for _, line := range []string{
		"",
		"not json",
		`{"requestId":1,"action":"ls"}`,
		`{"type":""}`,
		`{"type":"nope"}`,
		`{"type":"grants","grants":[]}`,
		`{"type":"grant.result","ok":true,"op":"create"}`,
		`{"type":"activity","line":"{\"decision\":\"allow\"}"}`,
		`{"type":"activity.result","ok":true}`,
		`{"type":"mode","mode":"lockdown","expiresAt":null}`,
		`{"type":"mode.result","ok":true,"mode":"normal","expiresAt":null}`,
	} {
		if _, ok := decodeWire(line).(addMsg); ok {
			t.Fatalf("queued %q", line)
		}
	}
	add, ok := decodeWire(`{"type":"add","requestId":3,"action":"ls","argv":["ls"]}`).(addMsg)
	if !ok || add.RequestID != 3 || len(add.Argv) != 1 || add.Argv[0] != "ls" {
		t.Fatalf("%#v", add)
	}
	rm, ok := decodeWire(`{"type":"remove","id":3,"by":"pane"}`).(removeMsg)
	if !ok || rm.id != 3 || rm.by != "pane" {
		t.Fatalf("%#v", rm)
	}
	flash, ok := decodeWire(`{"type":"activity.result","ok":false,"error":"activity is read-only"}`).(flashMsg)
	if !ok || flash.text != "activity is read-only" {
		t.Fatalf("%#v", flash)
	}
	mode, ok := decodeWire(`{"type":"mode","mode":"bypass","expiresAt":null}`).(modeStatusMsg)
	if !ok || mode.Mode != "bypass" || mode.Expires != nil {
		t.Fatalf("%#v", mode)
	}
	okFlag := false
	refused, ok := decodeWire(`{"type":"mode.result","ok":false,"error":"bypass needs a finite duration: 15m, 1h, 8h, until-midnight, or a positive integer of milliseconds"}`).(modeStatusMsg)
	if !ok || refused.OK == nil || *refused.OK != okFlag || !strings.Contains(refused.Error, "finite duration") {
		t.Fatalf("%#v", refused)
	}
}

func TestReadNextSkipsJunkThenDecodesAdd(t *testing.T) {
	srv, cli := net.Pipe()
	defer srv.Close()
	defer cli.Close()
	go func() {
		_, _ = srv.Write([]byte("not json\n{\"type\":\"nope\"}\n{\"requestId\":1,\"action\":\"ls\"}\n{\"type\":\"add\",\"requestId\":4,\"action\":\"ls\"}\n"))
	}()
	msg := readNext(cli, bufio.NewReader(cli))()
	add, ok := msg.(addMsg)
	if !ok || add.RequestID != 4 {
		t.Fatalf("%#v", msg)
	}
}

func TestActivityAndModeFramesStayOutOfTheQueue(t *testing.T) {
	m := quietModel(t)
	m = step(m, decodeWire(`{"type":"activity","line":"{\"timestamp\":\"t\",\"decision\":\"allow\",\"action\":\"ls\"}"}`))
	m = step(m, decodeWire(`{"type":"mode","mode":"lockdown","expiresAt":null}`))
	if len(m.reqs) != 0 || len(m.activity) != 1 || m.modeName != "lockdown" {
		t.Fatalf("reqs %d activity %d mode %q", len(m.reqs), len(m.activity), m.modeName)
	}
	m.tab = tabActivity
	if !strings.Contains(m.View(), "allow") {
		t.Fatal(m.View())
	}
	m.tab = tabMode
	if !strings.Contains(m.View(), "lockdown") {
		t.Fatal(m.View())
	}
}

func TestWireCarriesMillisecondScaleRequestIDs(t *testing.T) {
	add, ok := decodeWire(`{"type":"add","requestId":1792324860001,"action":"ls"}`).(addMsg)
	if !ok || add.RequestID != 1792324860001 {
		t.Fatalf("add %#v", add)
	}
	rm, ok := decodeWire(`{"type":"remove","id":1792324860001,"by":"pane"}`).(removeMsg)
	if !ok || rm.id != 1792324860001 {
		t.Fatalf("remove %#v", rm)
	}
}

func TestHumanDur(t *testing.T) {
	cases := map[time.Duration]string{
		-5 * time.Second:                "0s",
		0:                               "0s",
		999 * time.Millisecond:          "0s",
		45 * time.Second:                "45s",
		59 * time.Second:                "59s",
		time.Minute:                     "1m",
		2*time.Minute + 35*time.Second:  "2m35s",
		15 * time.Minute:                "15m",
		21*time.Minute + 8*time.Second:  "21m8s",
		time.Hour:                       "1h",
		59*time.Minute + 59*time.Second: "59m59s",
		7*time.Hour + 50*time.Minute + 37*time.Second: "7h50m",
		24 * time.Hour: "1d",
		3*24*time.Hour + 4*time.Hour + 30*time.Minute:   "3d4h",
		10*24*time.Hour + 23*time.Hour + 59*time.Minute: "10d23h",
	}
	for d, want := range cases {
		if got := humanDur(d); got != want {
			t.Errorf("%v: got %q want %q", d, got, want)
		}
	}
}

func TestDurationsReadHumanEverywhere(t *testing.T) {
	at := time.Unix(1_700_000_000, 0)
	pinClock(t, at)
	exp := at.Add(7*time.Hour + 50*time.Minute).UnixMilli()
	if got := grantExpiry(&exp); got != "7h50m" {
		t.Fatalf("grant expiry %q", got)
	}
	r := event{ExpiresAt: at.Add(155 * time.Second).UnixMilli(), TimeoutMs: 180_000}
	connected, _ := windowClient(t)
	if got := stripANSI(connected.detailHeader(&r, 80)); !strings.Contains(got, "expires in 2m35s") {
		t.Fatalf("detail header %q", got)
	}
	if label, _ := modeStripLabel("bypass", &exp, at); label != "BYPASS 7h50m" {
		t.Fatalf("mode strip %q", label)
	}
	m := quietModel(t)
	m = step(m, addMsg(r))
	if !strings.Contains(m.View(), " 2m35s") || strings.Contains(m.View(), "2:35") {
		t.Fatalf("queue row:\n%s", m.View())
	}
}
