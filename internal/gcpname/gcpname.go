package gcpname

import "broker/internal/jscompat"

func mustCompile(source string) *jscompat.Regexp {
	re, err := jscompat.Compile(source, "")
	if err != nil {
		panic(err)
	}
	return re
}

var (
	profileName    = mustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	serviceAccount = mustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]@[a-z][a-z0-9-]{4,28}[a-z0-9]\.iam\.gserviceaccount\.com$`)
	defaultCompute = mustCompile(`^[0-9]{6,20}-compute@developer\.gserviceaccount\.com$`)
	project        = mustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
)

func ValidProfileName(s string) bool { return profileName.Test(s) }

func ValidServiceAccount(s string) bool { return serviceAccount.Test(s) || defaultCompute.Test(s) }

func ValidProject(s string) bool { return project.Test(s) }
