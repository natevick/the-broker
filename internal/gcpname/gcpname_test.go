package gcpname

import (
	"strings"
	"testing"
)

func TestProfileNames(t *testing.T) {
	good := []string{"prod-ro", "a", "Prod.RO_1", "x" + strings.Repeat("y", 63)}
	bad := []string{"", "-lead", ".lead", "has space", "star*", "q?", "a/b", "a\nb", "a\x00b", "é", "x" + strings.Repeat("y", 64), "prod\n", "../x", "a:b"}
	for _, s := range good {
		if !ValidProfileName(s) {
			t.Errorf("%q should be a profile name", s)
		}
	}
	for _, s := range bad {
		if ValidProfileName(s) {
			t.Errorf("%q must not be a profile name", s)
		}
	}
}

func TestServiceAccounts(t *testing.T) {
	good := []string{
		"reader@my-project-1.iam.gserviceaccount.com",
		"123456789012-compute@developer.gserviceaccount.com",
	}
	bad := []string{
		"", "reader@evil.example", "reader@my-project-1.iam.gserviceaccount.com.evil.example",
		"reader@my-project-1.iam.gserviceaccount.com\n", "re ader@my-project-1.iam.gserviceaccount.com",
		"reader@my-project-1.iam.gserviceaccount.com/../x", "a@my-project-1.iam.gserviceaccount.com",
		"reader%40x@my-project-1.iam.gserviceaccount.com", "reader@my-project-1.iam.gserviceaccount.com:generateAccessToken",
		"reader@my-project-1.iam.gserviceaccount.com?x=1", "READER@my-project-1.iam.gserviceaccount.com",
		"reader@@my-project-1.iam.gserviceaccount.com", "reader@my-project-1.iam.gserviceaccount.com\x00",
		"reader@my_project.iam.gserviceaccount.com", "reader@my-project-1.iam.gserviceaccount.comé",
		"reader@my-project-1.iam.gserviceaccount.com@evil.example",
	}
	for _, s := range good {
		if !ValidServiceAccount(s) {
			t.Errorf("%q should be a service account", s)
		}
	}
	for _, s := range bad {
		if ValidServiceAccount(s) {
			t.Errorf("%q must not be a service account", s)
		}
	}
}

func TestProjects(t *testing.T) {
	good := []string{"my-project-1", "abcde1", "p" + strings.Repeat("a", 28) + "9"}
	bad := []string{"", "short", "1starts-digit", "ends-with-dash-", "UPPER-case", "has_underscore", "p ace", "my-project\n", "a.b:c-project", "p" + strings.Repeat("a", 30), "my-project\x00", "プロジェクト"}
	for _, s := range good {
		if !ValidProject(s) {
			t.Errorf("%q should be a project", s)
		}
	}
	for _, s := range bad {
		if ValidProject(s) {
			t.Errorf("%q must not be a project", s)
		}
	}
}
