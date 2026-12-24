package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultBrandName = "THE BROKER"
	brandNameLimit   = 24
)

type branding struct{ name, sub, label, title string }

func siteConfigPaths(getenv func(string) string, exe, home string) []string {
	if p := strings.TrimSpace(getenv("BROKER_SITE_CONFIG")); p != "" {
		return []string{p}
	}
	var paths []string
	if exe != "" {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		paths = append(paths, filepath.Join(filepath.Dir(exe), "..", "config", "site.json"))
	}
	if home != "" {
		paths = append(paths, filepath.Join(home, "config", "site.json"))
	}
	return paths
}

func loadBrandName(paths []string) string {
	for _, p := range paths {
		if data, err := os.ReadFile(p); err == nil {
			var site struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(data, &site) != nil {
				return defaultBrandName
			}
			return brandName(site.Name)
		}
	}
	return defaultBrandName
}

func brandName(raw string) string {
	letters := []rune(strings.TrimSpace(cleanLine(raw)))
	return cmp.Or(strings.TrimSpace(string(letters[:min(len(letters), brandNameLimit)])), defaultBrandName)
}

func newBranding(name string) branding {
	words := strings.Fields(brandName(name))
	spaced := len(words) > 1
	for _, w := range words {
		spaced = spaced && len([]rune(w)) == 1
	}
	b := branding{name: strings.Join(words, " "), sub: "broker"}
	if spaced {
		b.name = strings.Join(words, "")
	}
	b.title = strings.ToLower(b.name)
	if strings.Contains(b.title, b.sub) {
		b.sub = ""
	}
	b.label = strings.TrimSpace(b.title + " " + b.sub)
	return b
}

func (b branding) fill(page []byte, escape func(string) string) []byte {
	return []byte(strings.NewReplacer("__BROKER_NAME__", escape(b.name), "__BROKER_SUB__", escape(b.sub),
		"__BROKER_LABEL__", escape(b.label), "__BROKER_TITLE__", escape(b.title)).Replace(string(page)))
}

func (b branding) buildID(static string) string {
	sum := sha256.Sum256([]byte(static + "\x00" + b.name))
	return hex.EncodeToString(sum[:])[:buildIDLength]
}

func escapeJSON(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw[1 : len(raw)-1])
}

func (a *App) serveBranded(staticFS fs.FS, file string, escape func(string) string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		page, err := fs.ReadFile(staticFS, file)
		if err != nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		http.ServeContent(w, r, file, time.Time{}, bytes.NewReader(a.brand.fill(page, escape)))
	}
}
