package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"broker/internal/config"
	"broker/internal/jscompat"
	"broker/internal/policy"
)

const (
	policyCheckCommand = "policy-check"
	policyCheckMarker  = "broker-policy-check-v1"
	policyCheckLimit   = "BROKER_POLICY_CHECK_TIMEOUT"

	checkOK        = 0
	checkLintFails = 4
	checkNotRun    = 5

	defaultCheckSeconds = 60
	reasonWidth         = 200
)

type checkResult struct {
	code int
	text string
}

type policyChecker struct {
	uid     int
	lookup  config.Lookup
	cwd     string
	binary  string
	inspect func(policyFile, siteFile, binary string) checkResult
}

func notRun(format string, args ...any) checkResult {
	return checkResult{checkNotRun, "could not run: " + fmt.Sprintf(format, args...)}
}

func printable(text string) string {
	var out strings.Builder
	for _, r := range text {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			fmt.Fprintf(&out, `\u{%x}`, r)
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

func shorten(text string) string {
	runes := []rune(text)
	if len(runes) <= reasonWidth {
		return text
	}
	return string(runes[:reasonWidth]) + "..."
}

func checkSeconds(lookup config.Lookup) (int, bool) {
	raw, ok := lookup(policyCheckLimit)
	if !ok {
		return defaultCheckSeconds, true
	}
	seconds, err := strconv.Atoi(raw)
	return seconds, err == nil && seconds >= 1 && seconds <= 9999
}

func (c policyChecker) envFileProblem(policyFile, siteFile string) string {
	file := config.EnvFilePath(c.lookup, c.cwd)
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if err != nil {
		return fmt.Sprintf("cannot read %s, which may move the policy or the site config", file)
	}
	exported := func(key string) bool {
		_, ok := c.lookup(key)
		return ok
	}
	named := map[string]string{"POLICY_PATH": policyFile, "BROKER_SITE_CONFIG": siteFile}
	for _, entry := range config.ParseEnvFile(jscompat.DecodeUTF8(data), exported) {
		want, ok := named[entry.Key]
		if ok && entry.Value != "" && c.absolute(entry.Value) != want {
			return fmt.Sprintf("%s sets %s to another file than the one named here; name that file, or export %s", file, entry.Key, entry.Key)
		}
	}
	return ""
}

func (c policyChecker) absolute(name string) string {
	if filepath.IsAbs(name) {
		return filepath.Clean(name)
	}
	return filepath.Join(c.cwd, name)
}

func (c policyChecker) check(args []string) checkResult {
	if c.uid == 0 {
		return notRun("refusing to run as root; run it as the broker user")
	}
	if len(args) != 2 || args[0] == "" || args[1] == "" {
		return notRun("usage: the-broker %s <policy.yaml> <site.json> (%s)", policyCheckCommand, policyCheckMarker)
	}
	seconds, ok := checkSeconds(c.lookup)
	if !ok {
		return notRun("%s must be a number of seconds from 1 to 9999", policyCheckLimit)
	}
	policyFile, siteFile := c.absolute(args[0]), c.absolute(args[1])
	if problem := c.envFileProblem(policyFile, siteFile); problem != "" {
		return notRun("%s", problem)
	}
	done := make(chan checkResult, 1)
	go func() {
		defer func() {
			if recover() != nil {
				done <- notRun("the policy engine crashed on %s", policyFile)
			}
		}()
		done <- c.inspect(policyFile, siteFile, c.binary)
	}()
	select {
	case result := <-done:
		return result
	case <-time.After(time.Duration(seconds) * time.Second):
		return notRun("no answer within %ds", seconds)
	}
}

func (c policyChecker) run(args []string, stdout, stderr io.Writer) int {
	result := c.check(args)
	out := stderr
	if result.code == checkOK {
		out = stdout
	}
	fmt.Fprintln(out, "policy-check: "+printable(result.text))
	return result.code
}

func fileProblem(file string) string {
	info, err := os.Stat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return "no such policy file: " + file
	}
	if err == nil && !info.Mode().IsRegular() {
		return "the policy is not a regular file: " + file
	}
	if err == nil {
		var handle *os.File
		if handle, err = os.Open(file); err == nil {
			handle.Close()
		}
	}
	if err != nil {
		return "the policy is not readable: " + file
	}
	return ""
}

func fileDigest(file string) (string, error) {
	handle, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer handle.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, handle); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

func inspectPolicy(policyFile, siteFile, binary string) checkResult {
	if problem := fileProblem(policyFile); problem != "" {
		return notRun("%s", problem)
	}
	site, err := config.LoadSite(siteFile)
	if err != nil {
		return notRun("the site config is refused: %s", shorten(err.Error()))
	}
	engine := policy.NewEngine(policyFile, nil)
	if problems := engine.LintErrors(); len(problems) > 0 {
		return checkResult{checkLintFails, fmt.Sprintf("lint fails for %s: %s", policyFile, shorten(problems[0]))}
	}
	digest, err := fileDigest(filepath.Clean(binary))
	if err != nil {
		return notRun("cannot read the daemon binary %s", binary)
	}
	names := []string{}
	for _, profile := range engine.GcpProfiles() {
		names = append(names, profile.Name)
	}
	gcp := "no GCP profiles"
	if len(names) > 0 {
		gcp = fmt.Sprintf("%d GCP profile(s): %s", len(names), shorten(strings.Join(names, ", ")))
	}
	return checkResult{checkOK, fmt.Sprintf("ok: %s loads and passes lint; %s; %s; binary %s sha256 %s",
		policyFile, config.SiteSummary(site, siteFile), gcp, filepath.Clean(binary), digest)}
}

func policyCheck(args []string, stdout, stderr io.Writer) int {
	cwd, cwdErr := os.Getwd()
	binary, binaryErr := os.Executable()
	if err := errors.Join(cwdErr, binaryErr); err != nil {
		fmt.Fprintln(stderr, "policy-check: "+printable(notRun("%v", err).text))
		return checkNotRun
	}
	checker := policyChecker{uid: os.Geteuid(), lookup: os.LookupEnv, cwd: cwd, binary: binary, inspect: inspectPolicy}
	return checker.run(args, stdout, stderr)
}
