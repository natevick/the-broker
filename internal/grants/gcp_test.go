package grants

import (
	"strings"
	"testing"

	"broker/internal/jscompat"
	"broker/internal/policy"
)

const (
	gcpSA      = "reader@my-project-1.iam.gserviceaccount.com"
	gcpProject = "my-project-1"
)

func openWithGcp(e *env, allowed func(string) bool, identity func(string) (string, string, bool)) *Store {
	s := New(e.file, Hooks{
		FileAction:   func(argv []string) policy.Action { return policy.Ask },
		AwsAllowed:   func(string) bool { return true },
		GcpAllowed:   allowed,
		GcpIdentity:  identity,
		SessionAlive: func(pid, start int64) bool { return true },
	})
	s.Clock = func() int64 { return e.now }
	s.BootID = func() string { return e.boot }
	s.Log = &strings.Builder{}
	return s
}

func gcpIdentity(name string) (string, string, bool) {
	if name == "prod-ro" {
		return gcpSA, gcpProject, true
	}
	return "", "", false
}

func gcpCtx(name, sa, project string) Context {
	return Context{GcpProfile: bp(name), GcpServiceAccount: bp(sa), GcpProject: bp(project)}
}

func TestAGcpGrantTakesItsServiceAccountAndProjectFromThePolicyNotTheClient(t *testing.T) {
	e := newEnv(t)
	s := openWithGcp(e, func(string) bool { return true }, gcpIdentity)
	reply := s.Apply("create", obj("match", "gcloud compute instances list **", "gcpProfile", "prod-ro", "gcpServiceAccount", "evil@x.iam.gserviceaccount.com", "gcpProject", "evil-project"), nil, nil)
	if !reply.OK {
		t.Fatal(reply.Error)
	}
	for key, want := range map[string]string{"gcpProfile": "prod-ro", "gcpServiceAccount": gcpSA, "gcpProject": gcpProject} {
		if got, _ := reply.Grant.Get(key); got != want {
			t.Errorf("%s = %v", key, got)
		}
	}
	if _, has := reply.Grant.Get("awsProfile"); has {
		t.Error("no AWS fields on a GCP grant")
	}
}

func TestAGcpGrantCreatedFromAPendingRequestCopiesTheRequestsIdentity(t *testing.T) {
	e := newEnv(t)
	s := openWithGcp(e, func(string) bool { return true }, nil)
	from := pinnedSource()
	from.Action = "gcloud compute instances list"
	from.GcpProfile, from.GcpServiceAccount, from.GcpProject = bp("prod-ro"), bp(gcpSA), bp(gcpProject)
	reply := s.Apply("create", obj("match", "gcloud compute instances list", "scope", "all"), from, nil)
	if !reply.OK {
		t.Fatal(reply.Error)
	}
	if got, _ := reply.Grant.Get("gcpServiceAccount"); got != gcpSA {
		t.Errorf("%v", got)
	}
}

func TestAGcpGrantIsRefusedWhenPolicyDeniesTheProfileOrCannotResolveIt(t *testing.T) {
	e := newEnv(t)
	denied := openWithGcp(e, func(string) bool { return false }, gcpIdentity)
	if r := denied.Apply("create", obj("match", "gcloud config list", "gcpProfile", "prod-ro"), nil, nil); r.OK || r.Error != "GCP profile 'prod-ro' is not permitted by policy" {
		t.Errorf("%+v", r)
	}
	noHook := openWithGcp(e, nil, gcpIdentity)
	if r := noHook.Apply("create", obj("match", "gcloud config list", "gcpProfile", "prod-ro"), nil, nil); r.OK {
		t.Errorf("no policy hook means no GCP grant: %+v", r)
	}
	unknown := openWithGcp(e, func(string) bool { return true }, gcpIdentity)
	if r := unknown.Apply("create", obj("match", "gcloud config list", "gcpProfile", "nope"), nil, nil); r.OK || !strings.Contains(r.Error, "has no resolvable service account and project") {
		t.Errorf("%+v", r)
	}
	for _, bad := range []any{"", 5.0, nil, true} {
		if r := unknown.Apply("create", obj("match", "gcloud config list", "gcpProfile", bad), nil, nil); r.OK {
			t.Errorf("%v must be refused", bad)
		}
	}
	both := pinnedSource()
	both.Action = "gcloud config list"
	both.AwsProfile, both.AwsAccountID, both.AwsRoleName = bp("corp"), bp("1"), bp("r")
	both.GcpProfile, both.GcpServiceAccount, both.GcpProject = bp("prod-ro"), bp(gcpSA), bp(gcpProject)
	if r := unknown.Apply("create", obj("match", "gcloud config list", "scope", "all"), both, nil); r.OK || !strings.Contains(r.Error, "both an AWS profile and a GCP profile") {
		t.Errorf("%+v", r)
	}
}

func TestAGcpGrantMatchesOnlyTheSameProfileServiceAccountAndProject(t *testing.T) {
	e := newEnv(t)
	s := openWithGcp(e, func(string) bool { return true }, gcpIdentity)
	s.Apply("create", obj("match", "gcloud compute instances list **", "gcpProfile", "prod-ro", "scope", "all"), nil, nil)
	argv := []string{"gcloud", "compute", "instances", "list"}
	if s.Find(argv, gcpCtx("prod-ro", gcpSA, gcpProject), false, nil) == nil {
		t.Fatal("the same identity matches")
	}
	for name, ctx := range map[string]Context{
		"no gcp context":          {},
		"another profile":         gcpCtx("prod-rw", gcpSA, gcpProject),
		"another service account": gcpCtx("prod-ro", "writer@my-project-1.iam.gserviceaccount.com", gcpProject),
		"another project":         gcpCtx("prod-ro", gcpSA, "other-project"),
		"an aws profile":          {AwsProfile: bp("prod-ro"), AwsAccountID: bp("1"), AwsRoleName: bp("r")},
		"op creds":                {Profile: bp("p"), Creds: []string{"A"}},
	} {
		if s.Find(argv, ctx, false, nil) != nil {
			t.Errorf("%s must not match", name)
		}
	}
	if s.Find(argv, gcpCtx("prod-ro", gcpSA, gcpProject), true, nil) != nil {
		t.Error("an autonomous request never uses a grant that carries a GCP profile")
	}
}

func TestAPlainGrantDoesNotMatchAGcpRequest(t *testing.T) {
	e := newEnv(t)
	s := openWithGcp(e, func(string) bool { return true }, gcpIdentity)
	s.Apply("create", obj("match", "gcloud config list", "scope", "all"), nil, nil)
	if s.Find([]string{"gcloud", "config", "list"}, gcpCtx("prod-ro", gcpSA, gcpProject), false, nil) != nil {
		t.Error("a grant with no GCP context must not widen a GCP request")
	}
}

func TestGcpFieldsSurviveAReloadAndAMalformedOneIsDroppedOnLoad(t *testing.T) {
	e := newEnv(t)
	s := openWithGcp(e, func(string) bool { return true }, gcpIdentity)
	s.Apply("create", obj("match", "gcloud config list", "gcpProfile", "prod-ro", "scope", "all"), nil, nil)
	again := openWithGcp(e, func(string) bool { return true }, gcpIdentity)
	again.Load()
	if len(again.List()) != 1 {
		t.Fatal("the GCP grant is reloaded")
	}
	if again.Find([]string{"gcloud", "config", "list"}, gcpCtx("prod-ro", gcpSA, gcpProject), false, nil) == nil {
		t.Error("and still matches")
	}

	for name, g := range map[string]*jscompat.Object{
		"a profile without a service account": obj("gcpProfile", "p", "gcpProject", gcpProject),
		"a profile without a project":         obj("gcpProfile", "p", "gcpServiceAccount", gcpSA),
		"a service account without a profile": obj("gcpServiceAccount", gcpSA, "gcpProject", gcpProject),
		"both clouds":                         obj("gcpProfile", "p", "gcpServiceAccount", gcpSA, "gcpProject", gcpProject, "awsProfile", "a", "awsAccountId", "1", "awsRoleName", "r"),
		"an empty profile":                    obj("gcpProfile", "", "gcpServiceAccount", gcpSA, "gcpProject", gcpProject),
	} {
		base := obj("id", "deadbeef", "match", "gcloud config list", "creds", []any{}, "expiresAt", nil, "uses", 0.0, "createdAt", 1.0, "note", "", "session", "*")
		for _, k := range g.Keys() {
			v, _ := g.Get(k)
			base.Set(k, v)
		}
		if sound(base) {
			t.Errorf("%s must not load", name)
		}
	}
}

func TestRefusalRejectsAHalfFilledGcpContext(t *testing.T) {
	fileAsk := func([]string) policy.Action { return policy.Ask }
	allow := func(string) bool { return true }
	if reason, refused := Refusal([]string{"gcloud", "config", "list"}, gcpCtx("prod-ro", gcpSA, gcpProject), fileAsk, allow); refused {
		t.Errorf("a whole context is fine: %s", reason)
	}
	if _, refused := Refusal([]string{"gcloud", "config", "list"}, Context{GcpProfile: bp("prod-ro")}, fileAsk, allow); !refused {
		t.Error("a profile without its service account and project is refused")
	}
}
