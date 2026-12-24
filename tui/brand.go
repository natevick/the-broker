package main

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

const (
	brandNameCells = 24
	brandIconCells = 2
)

type branding struct{ name, icon string }

var (
	defaultBranding = branding{name: "THE BROKER", icon: "💵"}
	panelBranding   = defaultBranding
)

func siteConfigPaths(getenv func(string) string, exe string) []string {
	if p := getenv("BROKER_SITE_CONFIG"); p != "" {
		return []string{p}
	}
	var paths []string
	if exe != "" {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		paths = append(paths, filepath.Join(filepath.Dir(exe), "..", "config", "site.json"))
	}
	if home := getenv("HOME"); home != "" {
		paths = append(paths, filepath.Join(home, "config", "site.json"))
	}
	return paths
}

func loadBranding(paths []string) branding {
	for _, p := range paths {
		if data, err := os.ReadFile(p); err == nil {
			return parseBranding(data)
		}
	}
	return defaultBranding
}

func parseBranding(data []byte) branding {
	var site struct {
		Name string  `json:"name"`
		Icon *string `json:"icon"`
	}
	if json.Unmarshal(data, &site) != nil {
		return defaultBranding
	}
	b := defaultBranding
	b.name = cmp.Or(strings.TrimSpace(ansi.Truncate(strings.TrimSpace(cleanLine(site.Name)), brandNameCells, "")), b.name)
	if site.Icon != nil {
		if icon := strings.TrimSpace(cleanLine(*site.Icon)); lipgloss.Width(icon) <= brandIconCells {
			b.icon = icon
		}
	}
	return b
}

func brand() string {
	out := ""
	if panelBranding.icon != "" {
		out = cYellow.Bold(true).Render(panelBranding.icon) + spaces(1)
	}
	letters := []rune(panelBranding.name)
	for i, letter := range letters {
		color := gradient(brandStops, float64(i)/float64(max(1, len(letters)-1)))
		out += base.Bold(true).Foreground(color).Render(string(letter))
	}
	return out
}
