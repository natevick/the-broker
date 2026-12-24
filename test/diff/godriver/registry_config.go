package main

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"broker/internal/config"
	"broker/internal/jscompat"
)

func jsString(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	}
	return jscompat.FormatNumber(f)
}

func fileBytes(args []any, i int) ([]byte, bool, error) {
	if i >= len(args) || args[i] == nil {
		return nil, false, nil
	}
	switch v := args[i].(type) {
	case string:
		return jscompat.ToUTF8(v), true, nil
	case []byte:
		return v, true, nil
	}
	return nil, false, errArgs
}

func optionalString(args []any, i int) (string, bool, error) {
	if i >= len(args) || args[i] == nil {
		return "", false, nil
	}
	s, err := str(args, i)
	return s, err == nil, err
}

func loadenvCase(args []any) (any, error) {
	raw, present, err := fileBytes(args, 0)
	if err != nil {
		return nil, err
	}
	preset := map[string]string{}
	if len(args) > 1 {
		if o, ok := args[1].(*jscompat.Object); ok {
			for _, k := range o.Keys() {
				v, _ := o.Get(k)
				preset[k] = v.(string)
			}
		}
	}
	dir, err := os.MkdirTemp("", "diff-env-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "case.env")
	if present {
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			return nil, err
		}
	}
	lookup := func(key string) (string, bool) {
		if key == "BROKER_ENV_FILE" {
			return file, true
		}
		if v, ok := preset[key]; ok {
			return v, true
		}
		return os.LookupEnv(key)
	}
	set := map[string]string{}
	var log bytes.Buffer
	config.LoadEnvFile(lookup, func(k, v string) error { set[k] = v; return nil }, dir, &log)
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	pairs := []any{}
	for _, k := range keys {
		pairs = append(pairs, []any{k, set[k]})
	}
	lines := []any{}
	if log.Len() > 0 {
		lines = append(lines, strings.ReplaceAll(strings.TrimSuffix(log.String(), "\n"), file, "<file>"))
	}
	return object("log", lines, "set", pairs), nil
}

var siteErrors = map[string]bool{
	"expected an object":                        true,
	"workProfile must be a lowercase name":      true,
	"flyApps must be a list of lowercase names": true,
}

func siteCase(args []any) (any, error) {
	raw, present, err := fileBytes(args, 0)
	if err != nil {
		return nil, err
	}
	mode, _, err := optionalString(args, 1)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "diff-site-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "site.json")
	if mode == "dir" {
		if err := os.Mkdir(file, 0o755); err != nil {
			return nil, err
		}
	} else if present {
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			return nil, err
		}
	}
	site, err := config.LoadSite(file)
	if err != nil {
		text := strings.ReplaceAll(err.Error(), file, "<file>")
		rest := strings.TrimPrefix(text, "<file>: ")
		if siteErrors[rest] {
			return object("error", text), nil
		}
		return object("error", "<file>: <engine message>"), nil
	}
	var profile, source any
	if site.WorkProfile != nil {
		profile = *site.WorkProfile
	}
	if site.Source != nil {
		source = "<file>"
	}
	apps := []any{}
	for _, a := range site.FlyApps {
		apps = append(apps, a)
	}
	return object(
		"site", object("workProfile", profile, "flyApps", apps, "source", source),
		"summary", config.SiteSummary(site, "<file>"),
	), nil
}

func init() {
	registry["jsNumber"] = func(args []any) (any, error) {
		s, err := str(args, 0)
		return jsString(jscompat.ToNumber(s)), err
	}
	registry["jsParseInt"] = func(args []any) (any, error) {
		s, err := str(args, 0)
		return jsString(jscompat.ParseInt10(s)), err
	}
	registry["jsTrim"] = func(args []any) (any, error) {
		s, err := str(args, 0)
		return []any{jscompat.Trim(s), jscompat.TrimLeft(s), jscompat.TrimRight(s)}, err
	}
	registry["loadenv"] = loadenvCase
	registry["siteLoad"] = siteCase
	registry["askFilerUnits"] = func(args []any) (any, error) {
		raw, set, err := optionalString(args, 0)
		if err != nil {
			return nil, err
		}
		out := []any{}
		for _, u := range config.AskFilerUnits(raw, set) {
			out = append(out, u)
		}
		return out, nil
	}
	registry["secretHoldTtl"] = func(args []any) (any, error) {
		raw, set, err := optionalString(args, 0)
		if err != nil {
			return nil, err
		}
		lookup := func(key string) (string, bool) {
			switch key {
			case "OP_SECRET_HOLD_TTL_MS":
				return raw, set
			case "BROKER_SITE_CONFIG":
				return "/nonexistent/site.json", true
			}
			return "", false
		}
		cfg, err := config.Load(lookup, "/", "/")
		if err != nil {
			return nil, err
		}
		return cfg.SecretHoldTTLMs, nil
	}
}
