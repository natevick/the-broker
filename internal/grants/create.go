package grants

import (
	"broker/internal/jscompat"
	"broker/internal/policy"
)

func resolveCreateSession(m *jscompat.Object, from *Source) (any, string) {
	if clientSentIdentity(m) {
		return nil, "session scope cannot be set by the client"
	}
	scope, hasScope := m.Get("scope")
	scopeText, scopeIsString := scope.(string)
	if hasScope && !(scopeIsString && (scopeText == "request" || scopeText == "all" || scopeText == "*")) {
		return nil, `scope must be "request", "all", or "*"`
	}
	if scopeIsString && (scopeText == "all" || scopeText == "*") {
		return "*", ""
	}
	wantsRequest := (scopeIsString && scopeText == "request") || (!hasScope && from != nil && from.Session != nil)
	if !wantsRequest {
		return "*", ""
	}
	if from == nil || from.Session == nil {
		return nil, "no session selected"
	}
	src := from.Session
	if (src.Status != "verified" && src.Status != "mismatch") || !pinIdentity(src.Identity) {
		return nil, "requesting session is unverified; choose all sessions explicitly"
	}
	pin := jscompat.NewObject()
	pin.Set("pid", src.Identity.Pid)
	pin.Set("starttime", src.Identity.Starttime)
	pin.Set("bootId", jscompat.ToLower(*src.Identity.BootID))
	if src.ShortID != "" && sessionLabel.Test(src.ShortID) {
		pin.Set("label", src.ShortID)
	}
	if src.Status == "mismatch" {
		pin.Set("mismatch", true)
	}
	return pin, ""
}

func pinIdentity(id *Identity) bool {
	return id != nil && isSafeInteger(id.Pid) && id.Pid > 1 && isSafeInteger(id.Starttime) && id.Starttime >= 0 &&
		id.BootID != nil && bootIDRE.Test(jscompat.ToLower(*id.BootID))
}

func (s *Store) create(m *jscompat.Object, from *Source, requestID *int64) (Reply, []event) {
	if hasKey(m, "root") || hasKey(m, "sudo") {
		return fail("root requests are not grantable"), nil
	}
	session, errText := resolveCreateSession(m, from)
	if errText != "" {
		return fail(errText), nil
	}
	var rawProfile, awsProfile, accountID, roleName, creds any
	rawProfile, awsProfile, accountID, roleName = jscompat.Undefined{}, jscompat.Undefined{}, jscompat.Undefined{}, jscompat.Undefined{}
	if from != nil {
		rawProfile, awsProfile, creds = optAny(from.Profile), optAny(from.AwsProfile), strList(from.Creds)
	} else {
		rawProfile, awsProfile, creds = field(m, "profile"), field(m, "awsProfile"), field(m, "creds")
		if v, has := m.Get("creds"); !has || v == nil {
			creds = []any{}
		}
	}
	var profile any = rawProfile
	if text, ok := rawProfile.(string); ok {
		profile = Canon(text)
	}
	note := any("")
	if v, has := m.Get("note"); has && v != nil {
		note = v
	}
	var pending []string
	hasPending := from != nil
	if hasPending {
		if from.Argv != nil {
			pending = append([]string{}, from.Argv...)
		} else {
			pending = policy.CommandArgv(policy.Line(from.Action))
		}
	}
	matchValue, hasMatch := m.Get("match")
	if hasPending && !hasMatch && pendingArgvNeedsExplicitPattern(pending) {
		return fail(PendingPatternError), nil
	}
	var matchTokens []string
	haveTokens := false
	if text, ok := matchValue.(string); ok {
		parsed := policy.ParsePattern(text)
		if !parsed.Failed() {
			allBare := true
			for _, t := range parsed.Tokens {
				if t.Quoted {
					allBare = false
				}
			}
			if allBare {
				haveTokens = true
				for _, t := range parsed.Tokens {
					matchTokens = append(matchTokens, t.Text)
				}
			}
		}
	}
	prefilled := hasPending && haveTokens && len(matchTokens) == len(pending)
	if prefilled {
		for i, token := range matchTokens {
			if token != pending[i] {
				prefilled = false
			}
		}
	}
	if prefilled {
		for _, token := range pending {
			if containsStar(token) {
				return fail(PendingPatternError), nil
			}
		}
	}
	requested := matchValue
	if !hasMatch && hasPending {
		requested = joinTokens(pending)
	}
	if e := textError(requested, note); e != "" {
		return fail(e), nil
	}
	match := requested.(string)
	if hasPending && !policy.StrictArgvMatches(pending, match, false) {
		return fail("pattern does not match the pending request it was made from"), nil
	}
	if e := fileDenyError(match, s.hooks.FileAction); e != "" {
		return fail(e), nil
	}
	if name, ok := awsProfile.(string); ok && name != "" {
		if !s.hooks.AwsAllowed(name) {
			return fail("AWS profile '" + name + "' is not permitted by policy"), nil
		}
		if from != nil {
			accountID, roleName = optAny(from.AwsAccountID), optAny(from.AwsRoleName)
		} else {
			var account, role string
			var ok bool
			if s.hooks.AwsIdentity != nil {
				account, role, ok = s.hooks.AwsIdentity(name)
			}
			if !ok || account == "" || role == "" {
				return fail("AWS profile '" + name + "' has no resolvable account and role"), nil
			}
			accountID, roleName = account, role
		}
	}
	var gcpProfile, serviceAccount, project any = jscompat.Undefined{}, jscompat.Undefined{}, jscompat.Undefined{}
	if from != nil {
		gcpProfile, serviceAccount, project = optAny(from.GcpProfile), optAny(from.GcpServiceAccount), optAny(from.GcpProject)
	} else {
		gcpProfile = field(m, "gcpProfile")
	}
	if name, ok := gcpProfile.(string); ok && name != "" {
		if s.hooks.GcpAllowed == nil || !s.hooks.GcpAllowed(name) {
			return fail("GCP profile '" + name + "' is not permitted by policy"), nil
		}
		if from == nil {
			var account, projectID string
			var resolved bool
			if s.hooks.GcpIdentity != nil {
				account, projectID, resolved = s.hooks.GcpIdentity(name)
			}
			if !resolved || account == "" || projectID == "" {
				return fail("GCP profile '" + name + "' has no resolvable service account and project"), nil
			}
			serviceAccount, project = account, projectID
		}
	}
	if e := contextError(profile, awsProfile, accountID, roleName, creds); e != "" {
		return fail(e), nil
	}
	if e := gcpContextError(awsProfile, gcpProfile, serviceAccount, project); e != "" {
		return fail(e), nil
	}
	now := float64(s.Clock())
	durationValue, hasDuration := m.Get("duration")
	if !hasDuration || durationValue == nil {
		durationValue = "15m"
	}
	expiry := ExpiryFor(durationValue, now)
	if !expiry.Valid {
		return fail(DurationHelp), nil
	}
	id, err := s.mintID()
	if err != nil {
		return fail("could not mint a grant id"), nil
	}
	credList := []string{}
	for _, c := range creds.([]any) {
		credList = append(credList, c.(string))
	}
	grant := jscompat.NewObject()
	grant.Set("id", id)
	grant.Set("match", match)
	grant.Set("creds", strList(SortedUnique(credList)))
	if expiry.Never {
		grant.Set("expiresAt", nil)
	} else {
		grant.Set("expiresAt", expiry.At)
	}
	grant.Set("note", note)
	grant.Set("createdAt", now)
	uses := float64(0)
	if from != nil {
		uses = 1
	}
	grant.Set("uses", uses)
	grant.Set("session", session)
	if truthyString(profile) {
		grant.Set("profile", profile)
	}
	if truthyString(awsProfile) {
		grant.Set("awsProfile", awsProfile)
	}
	if truthyString(accountID) {
		grant.Set("awsAccountId", accountID)
	}
	if truthyString(roleName) {
		grant.Set("awsRoleName", roleName)
	}
	if truthyString(gcpProfile) {
		grant.Set("gcpProfile", gcpProfile)
		grant.Set("gcpServiceAccount", serviceAccount)
		grant.Set("gcpProject", project)
	}
	prev := s.grants
	wasDirty := s.dirty
	s.grants = append(append([]*jscompat.Object{}, s.grants...), grant)
	if !s.persistLocked() {
		s.grants = prev
		s.dirty = wasDirty
		return fail("could not persist grants.json; nothing changed"), nil
	}
	return Reply{OK: true, Grant: grant}, []event{{op: "create", grant: grant, requestID: requestID}}
}

func containsStar(token string) bool {
	for i := 0; i < len(token); i++ {
		if token[i] == '*' {
			return true
		}
	}
	return false
}
