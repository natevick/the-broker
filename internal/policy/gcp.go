package policy

import (
	"broker/internal/gcpname"
	"broker/internal/jscompat"
)

type GcpProfile struct {
	Name           string
	ServiceAccount string
	Project        string
	Tier           Action
}

var gcpProfileKeys = []string{"service_account", "project", "tier"}

func isKnownGcpKey(key string) bool {
	for _, k := range gcpProfileKeys {
		if k == key {
			return true
		}
	}
	return false
}

func gcpEntries(raw any) (*jscompat.Object, bool) {
	if isUndefined(raw) || raw == nil {
		return jscompat.NewObject(), true
	}
	entries, ok := raw.(*jscompat.Object)
	return entries, ok
}

func lintGcpProfiles(raw any) []string {
	entries, ok := gcpEntries(raw)
	if !ok {
		return []string{"[policy] INVALID: gcp_profiles must be a mapping of profile name to { service_account, project, tier }."}
	}
	errs := []string{}
	for _, name := range entries.Keys() {
		entry, _ := entries.Get(name)
		where := `gcp_profiles["` + name + `"]`
		if !gcpname.ValidProfileName(name) {
			errs = append(errs, "[policy] INVALID: "+where+" is not a valid profile name — names are matched exactly and may use letters, digits, . _ - only (1 to 64 characters, not starting with a symbol).")
		}
		object, isObject := entry.(*jscompat.Object)
		if !isObject {
			errs = append(errs, "[policy] INVALID: "+where+" must be { service_account, project, tier }.")
			continue
		}
		for _, key := range object.Keys() {
			if !isKnownGcpKey(key) {
				errs = append(errs, "[policy] INVALID: "+where+" has an unknown key "+jsonOf(key)+" (allowed: service_account, project, tier).")
			}
		}
		sa, _ := prop(entry, "service_account").(string)
		if !gcpname.ValidServiceAccount(sa) {
			errs = append(errs, "[policy] INVALID: "+where+".service_account must be a service account email (got "+jsonOf(prop(entry, "service_account"))+").")
		}
		project, _ := prop(entry, "project").(string)
		if !gcpname.ValidProject(project) {
			errs = append(errs, "[policy] INVALID: "+where+".project must be a project id (got "+jsonOf(prop(entry, "project"))+").")
		}
		if tier := prop(entry, "tier"); !isAction(tier) {
			errs = append(errs, "[policy] INVALID: "+where+".tier must be allow|ask|deny (got "+jsonOf(tier)+").")
		}
	}
	return errs
}

func gcpProfileOf(name string, entry any) (GcpProfile, bool) {
	sa, saOK := prop(entry, "service_account").(string)
	project, projectOK := prop(entry, "project").(string)
	tier := prop(entry, "tier")
	if !gcpname.ValidProfileName(name) || !saOK || !projectOK || !isAction(tier) || !gcpname.ValidServiceAccount(sa) || !gcpname.ValidProject(project) {
		return GcpProfile{}, false
	}
	return GcpProfile{Name: name, ServiceAccount: sa, Project: project, Tier: Action(tier.(string))}, true
}

func (e *Engine) GcpProfiles() []GcpProfile {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.refresh()
	out := []GcpProfile{}
	if e.validated == nil {
		return out
	}
	entries, _ := gcpEntries(e.validated.gcpProfiles)
	names := entries.Keys()
	jscompat.SortUnits(names)
	for _, name := range names {
		entry, _ := entries.Get(name)
		if profile, ok := gcpProfileOf(name, entry); ok {
			out = append(out, profile)
		}
	}
	return out
}

func (e *Engine) DeclaresGcpProfiles() bool {
	raw, _, err := e.readRaw()
	if err != nil {
		return false
	}
	config, err := loadYAML(raw)
	if err != nil {
		return false
	}
	entries, ok := gcpEntries(prop(config, "gcp_profiles"))
	return ok && len(entries.Keys()) > 0
}

func (e *Engine) ResolveGcpProfile(name string) (GcpProfile, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.refresh()
	if e.validated == nil {
		return GcpProfile{}, false
	}
	entries, _ := gcpEntries(e.validated.gcpProfiles)
	entry, found := entries.Get(name)
	if !found {
		return GcpProfile{}, false
	}
	return gcpProfileOf(name, entry)
}

func (e *Engine) EvaluateGcpProfile(name string) Action {
	if profile, ok := e.ResolveGcpProfile(name); ok {
		return profile.Tier
	}
	return Deny
}
