package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

func writeSite(t *testing.T, dir, body string) string {
	t.Helper()
	p := filepath.Join(dir, "config", "site.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func useBranding(t *testing.T, b branding) {
	t.Helper()
	before := panelBranding
	panelBranding = b
	t.Cleanup(func() { panelBranding = before })
}

func TestTheSiteConfigNamesThePanel(t *testing.T) {
	acme := `{"name":"A C M E","icon":"⚡","workProfile":"work","flyApps":[]}`
	for name, tc := range map[string]struct {
		body string
		want branding
	}{
		"name and icon":        {acme, branding{"A C M E", "⚡"}},
		"name only":            {`{"name":"ACME"}`, branding{"ACME", "💵"}},
		"icon only":            {`{"icon":"⚡"}`, branding{"THE BROKER", "⚡"}},
		"no icon":              {`{"name":"ACME","icon":""}`, branding{"ACME", ""}},
		"neither":              {`{"workProfile":"work","flyApps":[]}`, defaultBranding},
		"blank name":           {`{"name":"  \t"}`, defaultBranding},
		"wrong type":           {`{"name":5}`, defaultBranding},
		"broken file":          {`{"name":`, defaultBranding},
		"empty file":           {``, defaultBranding},
		"terminal codes":       {`{"name":"\u001b[2JA\u202eB\nC"}`, branding{"[2JABC", "💵"}},
		"only control bytes":   {`{"name":"\u0007\u200b"}`, defaultBranding},
		"long name":            {`{"name":"` + strings.Repeat("A", 60) + `"}`, branding{strings.Repeat("A", brandNameCells), "💵"}},
		"icon that is a word":  {`{"icon":"MONEY"}`, defaultBranding},
		"wide letters are cut": {`{"name":"` + strings.Repeat("世", 20) + `"}`, branding{strings.Repeat("世", brandNameCells/2), "💵"}},
	} {
		if got := loadBranding([]string{writeSite(t, t.TempDir(), tc.body)}); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

func TestTheExampleSiteConfigShowsTheDefaultName(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "config", "site.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := parseBranding(data); got != defaultBranding || !strings.Contains(string(data), `"name"`) {
		t.Errorf("got %q", got)
	}
}

func TestThePanelLooksForTheSiteConfigInOrder(t *testing.T) {
	checkout, home := t.TempDir(), t.TempDir()
	checkout, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(checkout, "bin", "broker-approve")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "broker-approve")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"HOME": home}
	paths := siteConfigPaths(func(k string) string { return env[k] }, link)
	if want := []string{filepath.Join(checkout, "config", "site.json"), filepath.Join(home, "config", "site.json")}; !slices.Equal(paths, want) {
		t.Fatalf("got %q, want %q", paths, want)
	}
	if got := loadBranding(paths); got != defaultBranding {
		t.Errorf("no file: got %q", got)
	}
	writeSite(t, home, `{"name":"HOME"}`)
	if got := loadBranding(paths); got.name != "HOME" {
		t.Errorf("home file: got %q", got)
	}
	writeSite(t, checkout, `{"name":"CHECKOUT"}`)
	if got := loadBranding(paths); got.name != "CHECKOUT" {
		t.Errorf("checkout file: got %q", got)
	}
	env["BROKER_SITE_CONFIG"] = "/nonexistent/site.json"
	if got := siteConfigPaths(func(k string) string { return env[k] }, link); !slices.Equal(got, []string{"/nonexistent/site.json"}) {
		t.Errorf("BROKER_SITE_CONFIG must be the only file read: %q", got)
	}
}

func TestTheConfiguredNameIsInThePanelAndTheOverlay(t *testing.T) {
	useBranding(t, branding{"A C M E", "⚡"})
	m, _ := overlayClient(t)
	m.w, m.h = 100, 30
	for name, view := range map[string]string{"overlay": m.overlayView(), "panel": m.headerLine()} {
		if got := stripANSI(view); !strings.Contains(got, "⚡ A C M E  approval") || strings.Contains(got, "BROKER") {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestAnyNameLengthKeepsTheHeaderInItsWidth(t *testing.T) {
	m, _ := overlayClient(t)
	for _, b := range []branding{{"X", ""}, {"X", "⚡"}, {strings.Repeat("W", brandNameCells), "💵"}} {
		useBranding(t, b)
		if got, want := stripANSI(brand()), strings.TrimSpace(b.icon+" "+b.name); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
		for _, w := range []int{40, 60, 100, 160} {
			m.w = w
			if got := lipgloss.Width(m.headerLine()); got != m.innerW() {
				t.Errorf("%q at %d columns: the header is %d cells, want %d", b.name, w, got, m.innerW())
			}
		}
	}
}

func TestAOneLetterNameTakesTheFirstThemeColor(t *testing.T) {
	withColor(t)
	useBranding(t, branding{"X", ""})
	if got, want := brand(), base.Bold(true).Foreground(brandStops[0]).Render("X"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
