package aws

import (
	"os"
	"sort"
	"strings"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"broker/internal/jscompat"
)

type Profile struct {
	Name        string
	AccountID   string
	RoleName    string
	Region      *string
	SessionName string
	StartURL    *string
	SSORegion   string
}

type SSOSession struct {
	Name      string
	StartURL  *string
	SSORegion *string
}

type rawProfile struct {
	name         string
	ssoSession   *string
	ssoStartURL  *string
	ssoRegion    *string
	ssoAccountID *string
	ssoRoleName  *string
	region       *string
}

type awsConfig struct {
	profiles     map[string]*rawProfile
	profileOrder []string
	sessions     map[string]*SSOSession
	sessionOrder []string
}

type section struct {
	kind string
	name string
}

func truthy(s *string) bool { return s != nil && *s != "" }

func lookup(entry map[string]string, key string) *string {
	if v, ok := entry[key]; ok {
		return &v
	}
	return nil
}

func parseConfig(text string) *awsConfig {
	cfg := &awsConfig{profiles: map[string]*rawProfile{}, sessions: map[string]*SSOSession{}}
	var current *section
	entry := map[string]string{}

	flush := func() {
		if current == nil {
			return
		}
		switch current.kind {
		case "profile":
			if _, seen := cfg.profiles[current.name]; !seen {
				cfg.profileOrder = append(cfg.profileOrder, current.name)
			}
			cfg.profiles[current.name] = &rawProfile{
				name:         current.name,
				ssoSession:   lookup(entry, "sso_session"),
				ssoStartURL:  lookup(entry, "sso_start_url"),
				ssoRegion:    lookup(entry, "sso_region"),
				ssoAccountID: lookup(entry, "sso_account_id"),
				ssoRoleName:  lookup(entry, "sso_role_name"),
				region:       lookup(entry, "region"),
			}
		case "sso-session":
			if _, seen := cfg.sessions[current.name]; !seen {
				cfg.sessionOrder = append(cfg.sessionOrder, current.name)
			}
			cfg.sessions[current.name] = &SSOSession{
				Name:      current.name,
				StartURL:  lookup(entry, "sso_start_url"),
				SSORegion: lookup(entry, "sso_region"),
			}
		}
		entry = map[string]string{}
	}

	for _, raw := range splitLines(text) {
		line := jscompat.Trim(raw)
		if line == "" || line[0] == ';' || line[0] == '#' {
			continue
		}
		if line[0] == '[' && line[len(line)-1] == ']' {
			flush()
			inner := jscompat.Trim(line[1 : len(line)-1])
			switch {
			case inner == "default":
				current = &section{"profile", "default"}
			case strings.HasPrefix(inner, "profile "):
				current = &section{"profile", jscompat.Trim(inner[8:])}
			case strings.HasPrefix(inner, "sso-session "):
				current = &section{"sso-session", jscompat.Trim(inner[12:])}
			default:
				current = &section{"other", inner}
			}
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := jscompat.Trim(line[:eq])
		if key == "__proto__" {
			continue
		}
		entry[key] = jscompat.Trim(line[eq+1:])
	}
	flush()
	return cfg
}

func splitLines(text string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			line := text[start:i]
			if len(line) > 0 && line[len(line)-1] == '\r' {
				line = line[:len(line)-1]
			}
			lines = append(lines, line)
			start = i + 1
		}
	}
	return append(lines, text[start:])
}

func readConfig(path string) (*awsConfig, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	return parseConfig(jscompat.DecodeUTF8(data)), true
}

func resolveOne(cfg *awsConfig, raw *rawProfile) *Profile {
	if !truthy(raw.ssoAccountID) || !truthy(raw.ssoRoleName) {
		return nil
	}
	var session SSOSession
	switch {
	case truthy(raw.ssoSession):
		found, ok := cfg.sessions[*raw.ssoSession]
		if !ok {
			return nil
		}
		session = *found
	case truthy(raw.ssoStartURL):
		session = SSOSession{Name: *raw.ssoStartURL, StartURL: raw.ssoStartURL, SSORegion: raw.ssoRegion}
	default:
		return nil
	}
	ssoRegion := session.SSORegion
	if ssoRegion == nil {
		ssoRegion = raw.ssoRegion
	}
	if !truthy(ssoRegion) {
		return nil
	}
	return &Profile{
		Name:        raw.name,
		AccountID:   *raw.ssoAccountID,
		RoleName:    *raw.ssoRoleName,
		Region:      raw.region,
		SessionName: session.Name,
		StartURL:    session.StartURL,
		SSORegion:   *ssoRegion,
	}
}

func ListProfilesFile(configFile string) []*Profile {
	cfg, ok := readConfig(configFile)
	if !ok {
		return []*Profile{}
	}
	out := []*Profile{}
	for _, name := range cfg.profileOrder {
		if resolved := resolveOne(cfg, cfg.profiles[name]); resolved != nil {
			out = append(out, resolved)
		}
	}
	collator := collate.New(language.AmericanEnglish)
	sort.SliceStable(out, func(i, j int) bool { return collator.CompareString(out[i].Name, out[j].Name) < 0 })
	return out
}

func ResolveProfileFile(configFile, name string) *Profile {
	cfg, ok := readConfig(configFile)
	if !ok {
		return nil
	}
	raw, found := cfg.profiles[name]
	if !found {
		return nil
	}
	return resolveOne(cfg, raw)
}

func ResolveSSOSessionFile(configFile, name string) *SSOSession {
	cfg, ok := readConfig(configFile)
	if !ok {
		return nil
	}
	if session, found := cfg.sessions[name]; found {
		copied := *session
		return &copied
	}
	return nil
}

func ListSSOSessionsFile(configFile string) []string {
	cfg, ok := readConfig(configFile)
	if !ok {
		return []string{}
	}
	names := append([]string{}, cfg.sessionOrder...)
	jscompat.SortUnits(names)
	return names
}

func Identity(configFile string) func(string) (string, string, bool) {
	return func(name string) (string, string, bool) {
		resolved := ResolveProfileFile(configFile, name)
		if resolved == nil {
			return "", "", false
		}
		return resolved.AccountID, resolved.RoleName, true
	}
}
