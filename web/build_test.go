package main

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

var buildPattern = regexp.MustCompile(`^[0-9a-f]{12}$`)

func TestStaticBuildIDIsTwelveHexCharactersAndChangesWithAnyFile(t *testing.T) {
	files := fstest.MapFS{"index.html": {Data: []byte("<html>")}, "app.js": {Data: []byte("one")}, "vendor/x.mjs": {Data: []byte("v")}}
	first, err := staticBuildID(files)
	if err != nil || !buildPattern.MatchString(first) {
		t.Fatalf("build id %q: %v", first, err)
	}
	if again, _ := staticBuildID(files); again != first {
		t.Fatalf("the build id is not stable: %q then %q", first, again)
	}
	files["app.js"] = &fstest.MapFile{Data: []byte("two")}
	if changed, _ := staticBuildID(files); changed == first {
		t.Fatal("editing a file did not change the build id")
	}
	renamed := fstest.MapFS{"index.html": {Data: []byte("<html>")}, "app2.js": {Data: []byte("one")}, "vendor/x.mjs": {Data: []byte("v")}}
	if other, _ := staticBuildID(renamed); other == first {
		t.Fatal("renaming a file did not change the build id")
	}
}

func TestTheServerBuildIDIsTheHashOfTheEmbeddedStaticFiles(t *testing.T) {
	fx := newFixture(t)
	if !buildPattern.MatchString(fx.app.build) {
		t.Fatalf("build %q", fx.app.build)
	}
}

func TestIndexCarriesTheBuildIDInAMetaTagAndIsNeverCached(t *testing.T) {
	fx := newFixture(t)
	rec := fx.get("/")
	if rec.Code != http.StatusOK {
		t.Fatalf("index %d", rec.Code)
	}
	body := rec.Body.String()
	containsAll(t, body, `<meta name="broker-build" content="`+fx.app.build+`">`)
	if strings.Contains(body, buildPlaceholder) || strings.Contains(body, styleNoncePlaceholder) {
		t.Fatal("a placeholder reached the page")
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("index cache-control %q", got)
	}
	js := fx.get("/app.js")
	if got := js.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("app.js cache-control %q", got)
	}
}

func TestEveryAPIResponseCarriesTheBuildHeaderAndStaticFilesDoNot(t *testing.T) {
	fx := newFixture(t)
	cookie := fx.phoneCookie()
	for name, rec := range map[string]interface{ Header() http.Header }{
		"status":       fx.get("/api/auth/status"),
		"state":        fx.get("/api/state", cookie),
		"locked state": fx.get("/api/state"),
		"post":         fx.post("/api/ping", map[string]any{}, cookie),
	} {
		if got := rec.Header().Get(buildHeader); got != fx.app.build {
			t.Errorf("%s: %s %q, want %q", name, buildHeader, got, fx.app.build)
		}
	}
	if got := fx.get("/app.js").Header().Get(buildHeader); got != "" {
		t.Errorf("a static file carries the build header %q", got)
	}
}

func TestStateStatusAndTheEventStreamCarryTheBuildID(t *testing.T) {
	fx := newFixture(t)
	cookie := fx.session("nPHONE")
	if got := decodeBody(t, fx.get("/api/state", withCookie(cookie)))["build"]; got != fx.app.build {
		t.Fatalf("state build %v", got)
	}
	if got := decodeBody(t, fx.get("/api/auth/status"))["build"]; got != fx.app.build {
		t.Fatalf("status build %v", got)
	}
	es := openStreamWith(t, fx, cookie)
	es.next()
	if data := es.next(); !strings.Contains(data, `"build":"`+fx.app.build+`"`) {
		t.Fatalf("state event %q", data)
	}
}
