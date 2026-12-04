package main

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func goListFiles(t *testing.T, field string, flags ...string) string {
	t.Helper()
	args := append([]string{"list"}, flags...)
	args = append(args, "-f", `{{join .`+field+` "\n"}}`, ".")
	out, err := exec.Command("go", args...).Output()
	if err != nil {
		t.Fatalf("go %v: %v", args, err)
	}
	return string(out)
}

func TestPreviewHarnessIsNotPartOfAnyNormalBuild(t *testing.T) {
	for _, field := range []string{"GoFiles", "TestGoFiles", "XTestGoFiles"} {
		if got := goListFiles(t, field); strings.Contains(got, "preview") {
			t.Errorf("a default build lists a preview file in %s: %s", field, got)
		}
	}
	if with, without := goListFiles(t, "GoFiles", "-tags", "preview"), goListFiles(t, "GoFiles"); with != without {
		t.Errorf("the preview tag changes the files of the shipped binary:\nwith tag:\n%s\nwithout:\n%s", with, without)
	}
	if got := goListFiles(t, "TestGoFiles", "-tags", "preview"); !strings.Contains(got, "preview_test.go") {
		t.Errorf("the preview tag no longer selects preview_test.go: %s", got)
	}
}

func TestPreviewFilesAreTestOnlyAndBehindTheBuildTag(t *testing.T) {
	files, err := filepath.Glob("*preview*")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if info, err := os.Stat(f); err != nil || info.IsDir() || !strings.HasSuffix(f, ".go") {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(f, "_test.go") || !strings.HasPrefix(string(raw), "//go:build preview\n") {
			t.Errorf("%s must be a _test.go file that starts with //go:build preview", f)
		}
	}
}

func TestShippedHandlerHasNoPreviewRoutes(t *testing.T) {
	fx := newFixture(t)
	for _, path := range []string{"/__preview/unlock", "/__preview/empty", "/__preview/input", "/__preview/nochats"} {
		if rec := fx.get(path, fx.phoneCookie()); rec.Code != http.StatusNotFound {
			t.Errorf("%s answered %d in the shipped handler", path, rec.Code)
		}
	}
}
