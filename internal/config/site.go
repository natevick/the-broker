package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"broker/internal/jscompat"
)

type Site struct {
	WorkProfile *string
	FlyApps     []string
	Source      *string
}

var siteName = func() *jscompat.Regexp {
	re, err := jscompat.Compile(`^[a-z0-9][a-z0-9-]{0,62}$`, "")
	if err != nil {
		panic(err)
	}
	return re
}()

func validName(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok && siteName.Test(s)
}

func LoadSite(file string) (Site, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Site{FlyApps: []string{}}, nil
		}
		return Site{}, fmt.Errorf("%s: %v", file, err)
	}
	parsed, err := jscompat.Parse(jscompat.DecodeUTF8(data))
	if err != nil {
		return Site{}, fmt.Errorf("%s: %v", file, err)
	}
	obj, ok := parsed.(*jscompat.Object)
	if !ok {
		return Site{}, fmt.Errorf("%s: expected an object", file)
	}
	rawProfile, _ := obj.Get("workProfile")
	profile, ok := validName(rawProfile)
	if !ok {
		return Site{}, fmt.Errorf("%s: workProfile must be a lowercase name", file)
	}
	rawApps, _ := obj.Get("flyApps")
	list, ok := rawApps.([]any)
	if !ok {
		return Site{}, fmt.Errorf("%s: flyApps must be a list of lowercase names", file)
	}
	apps := make([]string, 0, len(list))
	for _, a := range list {
		name, ok := validName(a)
		if !ok {
			return Site{}, fmt.Errorf("%s: flyApps must be a list of lowercase names", file)
		}
		apps = append(apps, name)
	}
	return Site{WorkProfile: &profile, FlyApps: apps, Source: &file}, nil
}

func SiteSummary(site Site, file string) string {
	if site.Source == nil {
		return fmt.Sprintf("site: no %s; no work profile or Fly app is trusted for auto-reads", file)
	}
	apps := strings.Join(site.FlyApps, ", ")
	if apps == "" {
		apps = "none"
	}
	return fmt.Sprintf("site: %s (work profile %s, Fly apps %s)", file, *site.WorkProfile, apps)
}
