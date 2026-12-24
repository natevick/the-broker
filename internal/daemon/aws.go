package daemon

import "net/http"

func (s *Server) awsProfiles(w http.ResponseWriter) {
	profiles := []any{}
	for _, p := range s.aws.ListProfiles() {
		entry := object("name", p.Name, "accountId", p.AccountID, "roleName", p.RoleName)
		if p.Region != nil {
			entry.Set("region", *p.Region)
		}
		entry.Set("policy", string(s.policy.EvaluateAwsProfile(p.Name)))
		profiles = append(profiles, entry)
	}
	sendJSON(w, http.StatusOK, object("profiles", profiles))
}
