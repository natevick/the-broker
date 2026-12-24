package main

import (
	"encoding/json"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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

func siteEnv(path string) func(string) string {
	return func(k string) string {
		if k == "BROKER_SITE_CONFIG" {
			return path
		}
		return ""
	}
}

func namedFixture(t *testing.T, name string) *fixture {
	t.Helper()
	return newFixtureWith(t, func(_ *fixture, d *AppDeps) { d.Name = name })
}

func TestTheSiteConfigNamesTheApp(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"set":                {`{"name":"ACME","icon":"⚡","workProfile":"work","flyApps":[]}`, "ACME"},
		"not set":            {`{"workProfile":"work","flyApps":[]}`, defaultBrandName},
		"blank":              {`{"name":" \t"}`, defaultBrandName},
		"wrong type":         {`{"name":5}`, defaultBrandName},
		"broken":             {`{"name":`, defaultBrandName},
		"empty":              {``, defaultBrandName},
		"hidden characters":  {`{"name":"A\u202eC\u0007M\nE"}`, "ACME"},
		"only hidden":        {`{"name":"\u200b"}`, defaultBrandName},
		"long":               {`{"name":"` + strings.Repeat("é", 60) + `"}`, strings.Repeat("é", brandNameLimit)},
		"long with an ended": {`{"name":"` + strings.Repeat("A", brandNameLimit-1) + ` BC"}`, strings.Repeat("A", brandNameLimit-1)},
	} {
		if got := loadBrandName([]string{writeSite(t, t.TempDir(), tc.body)}); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

func TestTheAppLooksForTheSiteConfigInOrder(t *testing.T) {
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	exe := filepath.Join(checkout, "bin", "broker-web")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "broker-web")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	paths := siteConfigPaths(siteEnv(""), link, home)
	if want := []string{filepath.Join(checkout, "config", "site.json"), filepath.Join(home, "config", "site.json")}; !slices.Equal(paths, want) {
		t.Fatalf("got %q, want %q", paths, want)
	}
	if got := loadBrandName(paths); got != defaultBrandName {
		t.Errorf("no file: %q", got)
	}
	writeSite(t, home, `{"name":"HOME"}`)
	if got := loadBrandName(paths); got != "HOME" {
		t.Errorf("home file: %q", got)
	}
	writeSite(t, checkout, `{"name":"CHECKOUT"}`)
	if got := loadBrandName(paths); got != "CHECKOUT" {
		t.Errorf("checkout file: %q", got)
	}
	only := writeSite(t, t.TempDir(), `{"name":"ONLY"}`)
	c, err := loadConfig(siteEnv(only), home)
	if err != nil || c.Name != "ONLY" {
		t.Errorf("BROKER_SITE_CONFIG: %q %v", c.Name, err)
	}
	if c, err = loadConfig(siteEnv("/nonexistent/site.json"), home); err != nil || c.Name != defaultBrandName {
		t.Errorf("BROKER_SITE_CONFIG must be the only file read: %q %v", c.Name, err)
	}
	if c, err = loadConfig(siteEnv(""), home); err != nil || c.Name != "HOME" {
		t.Errorf("without BROKER_SITE_CONFIG: %q %v", c.Name, err)
	}
}

func TestHowANameIsShown(t *testing.T) {
	for raw, want := range map[string]branding{
		"":              {"THE BROKER", "", "the broker", "the broker"},
		"ACME":          {"ACME", "broker", "acme broker", "acme"},
		"A C M E":       {"ACME", "broker", "acme broker", "acme"},
		"Acme  Ops":     {"Acme Ops", "broker", "acme ops broker", "acme ops"},
		"Acme Broker":   {"Acme Broker", "", "acme broker", "acme broker"},
		"X":             {"X", "broker", "x broker", "x"},
		"B R O K E R":   {"BROKER", "", "broker", "broker"},
		"A CME":         {"A CME", "broker", "a cme broker", "a cme"},
		"broker-of-one": {"broker-of-one", "", "broker-of-one", "broker-of-one"},
	} {
		if got := newBranding(raw); got != want {
			t.Errorf("%q: got %+v, want %+v", raw, got, want)
		}
	}
}

func TestEveryPageCarriesTheConfiguredName(t *testing.T) {
	fx := namedFixture(t, "A C M E")
	index := fx.get("/").Body.String()
	containsAll(t, index, `<title>acme</title>`, `<meta name="apple-mobile-web-app-title" content="acme">`,
		`aria-label="acme broker"><img src="/mark.svg"`, `aria-hidden="true">ACME<sub class="brand-sub">broker</sub></span>`,
		`<h1 class="lock-title" aria-label="acme broker">ACME<sub class="brand-sub">broker</sub></h1>`)
	for _, path := range []string{"/enroll", "/enroll.html"} {
		rec := fx.get(path)
		containsAll(t, rec.Body.String(), `<title>acme · enroll</title>`)
		if got := rec.Header().Get("Content-Type"); rec.Code != http.StatusOK || got != "text/html; charset=utf-8" {
			t.Errorf("%s: %d %q", path, rec.Code, got)
		}
	}
	for path, page := range map[string]string{"/": index, "/enroll": fx.get("/enroll").Body.String(), "/manifest.webmanifest": fx.get("/manifest.webmanifest").Body.String()} {
		if strings.Contains(page, "__") {
			t.Errorf("%s: a placeholder reached the page", path)
		}
	}
	if index := newFixture(t).get("/").Body.String(); !strings.Contains(index, `>THE BROKER<sub class="brand-sub"></sub></span>`) || !strings.Contains(index, `<title>the broker</title>`) {
		t.Error("the default name is not on the page")
	}
}

func TestANameCannotAddMarkupOrBreakTheManifest(t *testing.T) {
	for _, name := range []string{`</title><script>x`, `"><img src=x>`, `a","start_url":"/x`, `__STYLE_NONCE__`, `__BUILD__`, `__BROKER_SUB__`, `\`} {
		fx := namedFixture(t, name)
		index := fx.get("/").Body.String()
		shown, title := newBranding(name).name, newBranding(name).title
		containsAll(t, index, `<title>`+html.EscapeString(title)+`</title>`, `aria-hidden="true">`+html.EscapeString(shown)+`<sub`)
		if strings.Count(index, "<script") != 1 || strings.Contains(index, "<img src=x") {
			t.Errorf("%q added markup", name)
		}
		var manifest struct {
			Name      string `json:"name"`
			ShortName string `json:"short_name"`
			StartURL  string `json:"start_url"`
		}
		rec := fx.get("/manifest.webmanifest")
		if err := json.Unmarshal(rec.Body.Bytes(), &manifest); err != nil || manifest.Name != title || manifest.ShortName != title || manifest.StartURL != "/" {
			t.Errorf("%q: manifest %+v %v", name, manifest, err)
		}
		if got := rec.Header().Get("Content-Type"); got != "application/manifest+json" {
			t.Errorf("manifest type %q", got)
		}
	}
}

func TestANewNameIsANewBuild(t *testing.T) {
	one, same, other := namedFixture(t, "ACME").app.build, namedFixture(t, "A C M E").app.build, namedFixture(t, "OTHER").app.build
	if !buildPattern.MatchString(one) || one != same || one == other {
		t.Errorf("builds %q %q %q", one, same, other)
	}
}
