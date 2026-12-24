package readclass

import (
	"slices"
	"strings"

	"broker/internal/config"
	"broker/internal/isolation"
	"broker/internal/jscompat"
	"broker/internal/policy"
)

var AWSCredentialNames = []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"}

const (
	awsEmptyDir   = "/isolated"
	revealsSecret = "prints a secret"
)

var awsIsolationEnv = []string{"HOME=" + awsEmptyDir, "AWS_CONFIG_FILE=/dev/null", "AWS_SHARED_CREDENTIALS_FILE=/dev/null"}

var (
	flyNoTail      = []string{"-n", "--no-tail"}
	flyLeaves      = []string{"version"}
	flyUnpinned    = []string{"version", "apps list", "orgs list", "auth whoami", "incidents list"}
	flyValueFlags  = []string{"-a", "--app", "-m", "--machine", "-r", "--region", "--org", "--check-name", "--rate"}
	gitBranchList  = []string{"--list", "-l", "--contains", "--no-contains", "--merged", "--no-merged", "--points-at"}
	gitBranchLong  = []string{"delete", "move", "copy", "force", "set-upstream-to", "unset-upstream", "edit-description", "track", "no-track", "create-reflog"}
	gitBranchShort = "dDmMcCfut"
)

func mustCompile(source, flags string) *jscompat.Regexp {
	re, err := jscompat.Compile(source, flags)
	if err != nil {
		panic(err)
	}
	return re
}

var (
	awsSensitiveOpName = mustCompile(`credential|token|password|secret|presign|login|-url|session|challenge|auth|ingest|job-details|export`, "")
	awsSecretOpPattern = mustCompile(`^get-.*-embed-url$`, "")
)

type Request struct {
	Credentials      []string
	Profile          *string
	AwsProfile       string
	Root             bool
	PolicyTrustsBare bool
}

type Class struct {
	Prefix  string
	Refused string
}

func (c Class) IsRefused() bool { return c.Refused != "" }

func refuse(reason string) Class { return Class{Refused: reason} }

type ToolRule struct {
	Name           string
	Why            string
	Refuse         bool
	Creds          []string
	Profiles       []string
	Long           []string
	Start          []string
	Short          string
	OutputIsFormat bool
	OutputFormats  []string
	SingleDashLong bool
}

type optionSet struct {
	long           []string
	start          []string
	short          string
	singleDashLong bool
}

type neverPath struct {
	path []string
	why  string
}

var neverPaths = []neverPath{
	{[]string{"op"}, revealsSecret},
	{[]string{"flyio", "ssh"}, "mints credentials or opens a shell"},
	{[]string{"flyio", "tokens"}, "mints credentials"},
	{[]string{"flyio", "auth", "token"}, revealsSecret},
}

type Classifier struct {
	tools   []ToolRule
	flyApps []string
}

func New(site config.Site) *Classifier {
	work := []string{}
	if site.WorkProfile != nil {
		work = []string{*site.WorkProfile}
	}
	flyApps := append([]string{}, site.FlyApps...)
	profilesGh := append([]string{"personal"}, work...)
	profilesGh = append(profilesGh, "oss")
	tools := []ToolRule{
		{Name: "git", Why: "repo config the agent controls (core.fsmonitor, diff.external, textconv, credential helpers) would run planted code with the injected token",
			Long:  []string{"ext-diff", "textconv", "exec-path", "exec", "upload-pack", "receive-pack", "config", "config-env", "git-dir", "work-tree", "namespace", "super-prefix", "no-index", "contents", "template", "set-upstream"},
			Short: "c"},
		{Name: "gh", Why: "root-owned /usr/bin/gh; built-in commands cannot be aliased or shadowed; runs with an empty HOME and GH_CONFIG_DIR",
			Creds: []string{"GH_TOKEN"}, Profiles: profilesGh, Long: []string{"web", "hostname", "browser"}, Short: "w"},
		{Name: "crunchy", Why: "root-owned wrapper over a root-owned cb; runs with an empty HOME",
			Creds: []string{"CB_API_KEY"}, Profiles: work},
		{Name: "badger", Why: "root-owned wrapper over a root-owned hb; --endpoint, --api-key and --config would redirect or replace the token",
			Creds: []string{"HONEYBADGER_AUTH_TOKEN"}, Profiles: work, Long: []string{"endpoint", "api-key", "config"}, OutputFormats: []string{"json", "table", "text"}},
		{Name: "tailscale-api", Why: "root-owned wrapper pinned to api.tailscale.com; a GET takes no body",
			Creds: []string{"TS_OAUTH_CLIENT_ID", "TS_OAUTH_SECRET"}, Profiles: []string{"personal"}, Long: []string{"if-match", "content-type"}, Start: []string{"data"}, Short: "d"},
		{Name: "tailscale", Why: "uses no injected credential", Long: []string{"web", "listen", "browser"}, SingleDashLong: true},
		{Name: "mise", Why: "runs code from project config (tasks, hooks, env templates)", Long: []string{"cd", "env"}, Short: "CE"},
		{Name: "aws", Why: "with an AWS profile the run always gets the isolated runner (AWS_CONFIG_FILE and AWS_SHARED_CREDENTIALS_FILE are /dev/null, HOME is an empty dir); only allowlisted services and verbs are read",
			Long: awsRefusedLong, OutputIsFormat: true},
		{Name: "flyio", Why: "root-owned wrapper over a root-owned flyctl; credentialed runs get FLY_CONFIG_DIR=<runner home>/.fly, so the read-only HOME does not matter; an explicit subcommand list, and every app-scoped read has to name an app from the site config with -a/--app",
			Creds: []string{"FLY_TOKEN"}, Profiles: work, Long: []string{"config", "access-token", "debug", "verbose", "watch", "local", "org"}, Short: "ct"},
		{Name: "rwx", Refuse: true, Why: "/usr/local/bin/rwx is owned by agent (0775): running it is code execution the agent chose, as the runner"},
		{Name: "gog", Refuse: true, Why: "/usr/local/bin/gog is owned by agent and needs account config in HOME"},
		{Name: "himalaya", Refuse: true, Why: "/usr/local/bin/himalaya is owned by agent and needs account config in HOME"},
		{Name: "spark", Refuse: true, Why: "binary, ownership and config needs are not established"},
		{Name: "op", Refuse: true, Why: "every op subcommand can print a secret"},
	}
	return &Classifier{tools: tools, flyApps: flyApps}
}

func (c *Classifier) Tools() []ToolRule { return c.tools }

func (c *Classifier) tool(name string) (ToolRule, bool) {
	for _, t := range c.tools {
		if t.Name == name {
			return t, true
		}
	}
	return ToolRule{}, false
}

type AWSVerbs struct {
	Service string
	Verbs   []string
}

func AWSAutoReadVerbs() []AWSVerbs {
	out := make([]AWSVerbs, len(awsAutoReadVerbs))
	for i, v := range awsAutoReadVerbs {
		out[i] = AWSVerbs{v.service, v.verbs}
	}
	return out
}

func awsVerbsFor(service string) ([]string, bool) {
	for _, v := range awsAutoReadVerbs {
		if v.service == service {
			return v.verbs, true
		}
	}
	return nil, false
}

func literalsOf(argv []string) []string {
	out := []string{}
	for _, token := range argv[1:] {
		if strings.HasPrefix(token, "-") {
			break
		}
		out = append(out, token)
	}
	return out
}

func startsWithPath(literals, path []string) bool {
	for i, token := range path[1:] {
		if i >= len(literals) || literals[i] != token {
			return false
		}
	}
	return true
}

func hasConfigEnv(literals []string) bool {
	for i, token := range literals {
		if token == "config" && i+1 < len(literals) && literals[i+1] == "env" {
			return true
		}
	}
	return false
}

func optionRefused(token string, options optionSet) bool {
	if strings.HasPrefix(token, "--") || (options.singleDashLong && token != "-" && strings.HasPrefix(token, "-")) {
		name := strings.TrimPrefix(token, "-")
		name = strings.TrimPrefix(name, "-")
		if at := strings.IndexByte(name, '='); at >= 0 {
			name = name[:at]
		}
		for _, danger := range options.long {
			if strings.HasPrefix(danger, name) {
				return true
			}
		}
		for _, start := range options.start {
			if strings.HasPrefix(name, start) {
				return true
			}
		}
		return false
	}
	if token == "-" || !strings.HasPrefix(token, "-") {
		return false
	}
	for _, r := range token[1:] {
		if strings.ContainsRune(options.short, r) {
			return true
		}
	}
	return false
}

func withoutFormatOutput(argv, formats []string) []string {
	out := []string{}
	for i := 0; i < len(argv); i++ {
		token := argv[i]
		if token == "--" {
			return append(out, argv[i:]...)
		}
		value, has := "", false
		switch {
		case token == "-o" || token == "--output":
			if i+1 < len(argv) {
				value, has = argv[i+1], true
			}
		case strings.HasPrefix(token, "--output="):
			value, has = token[len("--output="):], true
		}
		if !has || !slices.Contains(formats, value) {
			out = append(out, token)
		} else if token == "-o" || token == "--output" {
			i++
		}
	}
	return out
}

func firstRefusedOption(argv []string, options optionSet) (string, bool) {
	for _, token := range argv[1:] {
		if token == "--" {
			return "", false
		}
		if optionRefused(token, options) {
			return token, true
		}
	}
	return "", false
}

func ruleOptions(rule ToolRule) optionSet {
	start, short := []string{"out"}, "o"
	if rule.OutputIsFormat {
		start, short = []string{}, ""
	}
	return optionSet{
		long:           rule.Long,
		start:          append(append([]string{}, start...), rule.Start...),
		short:          short + rule.Short,
		singleDashLong: rule.SingleDashLong,
	}
}

func OptionFreeArgv(argv []string) []string {
	out := []string{}
	positional := false
	for _, token := range argv {
		if !positional && token == "--" {
			positional = true
		} else if positional || !strings.HasPrefix(token, "-") {
			out = append(out, token)
		}
	}
	return out
}

func appPinnedArgv(argv []string) []string {
	out := []string{}
	for i := 0; i < len(argv); i++ {
		token := argv[i]
		switch {
		case token == "-a" || token == "--app":
			i++
			value := ""
			if i < len(argv) {
				value = argv[i]
			}
			out = append(out, "-a", value)
		case strings.HasPrefix(token, "--app="):
			out = append(out, "-a", token[len("--app="):])
		case !strings.HasPrefix(token, "-"):
			out = append(out, token)
		}
	}
	return out
}

func gitBranchRefusal(argv []string, prefixLength int) (string, bool) {
	rest := []string{}
	if prefixLength < len(argv) {
		rest = argv[prefixLength:]
	}
	options := optionSet{long: gitBranchLong, start: []string{}, short: gitBranchShort}
	for _, token := range rest {
		if token == "--" {
			break
		}
		if optionRefused(token, options) {
			return "git branch option " + token + " changes refs", true
		}
	}
	listing := false
	for _, token := range rest {
		for _, flag := range gitBranchList {
			if token == flag || strings.HasPrefix(token, flag+"=") {
				listing = true
			}
		}
	}
	if !listing {
		for _, token := range rest {
			if !strings.HasPrefix(token, "-") {
				return "git branch <name> creates a ref", true
			}
		}
	}
	return "", false
}

func gitFetchRefusal(argv []string, prefixLength int) (string, bool) {
	if prefixLength > len(argv) {
		return "", false
	}
	for _, token := range argv[prefixLength:] {
		if !strings.HasPrefix(token, "-") && strings.Contains(token, ":") {
			return "git fetch " + token + " is a refspec or URL, not a plain remote name", true
		}
	}
	return "", false
}

func ghRepoRefusal(argv []string) (string, bool) {
	for _, token := range argv {
		if strings.Contains(token, "://") {
			return "gh argument names a URL and its host", true
		}
	}
	for i, token := range argv {
		value, has := "", false
		switch {
		case token == "-R" || token == "--repo":
			if i+1 < len(argv) {
				value, has = argv[i+1], true
			}
		case strings.HasPrefix(token, "--repo="):
			value, has = token[len("--repo="):], true
		case strings.HasPrefix(token, "-R"):
			value, has = token[2:], true
		}
		if has && len(strings.Split(value, "/")) != 2 {
			return "gh --repo is not OWNER/REPO", true
		}
	}
	for _, token := range argv[1:] {
		if !strings.HasPrefix(token, "-") && len(strings.Split(token, "/")) > 2 {
			return "gh argument " + token + " may name another host", true
		}
	}
	return "", false
}

func awsOpListed(list, literals []string) bool {
	if len(literals) < 2 {
		return false
	}
	service, op := literals[0], literals[1]
	for _, listed := range list {
		if strings.Contains(listed, " ") {
			if strings.HasPrefix(service+" "+op, listed) {
				return true
			}
		} else if strings.HasPrefix(op, listed) {
			return true
		}
	}
	return false
}

func awsSecretOp(literals []string) bool {
	return (len(literals) > 1 && awsSecretOpPattern.Test(literals[1])) || awsOpListed(awsSecretOps, literals)
}

func AWSAllowlistRefusal(service, op string) (string, bool) {
	verbs, ok := awsVerbsFor(service)
	if !ok {
		return "aws " + service + " is not an auto-read service", true
	}
	listed := false
	for _, verb := range verbs {
		if op == verb || strings.HasPrefix(op, verb+"-") {
			listed = true
		}
	}
	if !listed {
		return "aws " + service + " " + op + " is not an auto-read verb for " + service, true
	}
	if awsSensitiveOpName.Test(op) && !slices.Contains(awsReviewedNames, service+" "+op) {
		return "aws " + service + " " + op + " has a credential-like name", true
	}
	return "", false
}

func AWSReadCandidate(service, op string) bool {
	literals := []string{service, op}
	if awsSecretOp(literals) || awsOpListed(awsOutfileOps, literals) || policy.AllowAlwaysTokens([]string{"aws", service, op}) == nil {
		return false
	}
	_, refused := AWSAllowlistRefusal(service, op)
	return !refused
}

func awsProfileRefusal(req Request) (string, bool) {
	own := req.Credentials
	if len(own) > 0 {
		return "aws with an AWS profile takes no other credentials, not " + strings.Join(own, ", "), true
	}
	mode := isolation.ModeFor(len(own), len(AWSCredentialNames), false)
	env := isolation.RunnerIsolation("aws", awsEmptyDir, mode, "/", "").Env
	for _, entry := range awsIsolationEnv {
		if !slices.Contains(env, entry) {
			return "an AWS profile run is not isolated from AWS config files", true
		}
	}
	if !req.PolicyTrustsBare {
		return "policy does not allow aws with these credentials without options", true
	}
	return "", false
}

func credentialsRefusal(argv0 string, rule ToolRule, req Request) (string, bool) {
	if req.AwsProfile != "" {
		if argv0 == "aws" {
			return awsProfileRefusal(req)
		}
		return "an AWS profile is never auto-approved for a non-aws read", true
	}
	requested := req.Credentials
	if len(requested) == 0 {
		return "", false
	}
	if argv0 == "aws" {
		return "aws takes credentials only through an AWS profile", true
	}
	allowed := rule.Creds
	if len(allowed) == 0 {
		return argv0 + " with credentials: " + rule.Why, true
	}
	extra := []string{}
	for _, name := range requested {
		if !slices.Contains(allowed, name) {
			extra = append(extra, name)
		}
	}
	if len(extra) > 0 {
		return argv0 + " may only carry " + strings.Join(allowed, ", ") + ", not " + strings.Join(extra, ", "), true
	}
	if rule.Profiles != nil && !(req.Profile != nil && slices.Contains(rule.Profiles, *req.Profile)) {
		if len(rule.Profiles) > 0 {
			return argv0 + " credentials are only trusted for profiles " + strings.Join(rule.Profiles, ", "), true
		}
		return argv0 + " credentials are trusted for no profile: config/site.json sets no work profile", true
	}
	if !req.PolicyTrustsBare {
		return "policy does not allow " + argv0 + " with these credentials without options", true
	}
	return "", false
}

func isShortOptionCluster(token string) bool {
	units := jscompat.Units(token)
	if len(units) < 3 || units[0] != '-' || units[1] == '-' {
		return false
	}
	switch units[2] {
	case '\n', '\r', 0x2028, 0x2029:
		return false
	}
	return true
}

func (c *Classifier) flyRefusal(argv, literals []string) (string, bool) {
	var path []string
	for _, p := range flyReadPaths {
		match := true
		for i, word := range p {
			if i >= len(literals) || literals[i] != word {
				match = false
				break
			}
		}
		if match {
			path = p
			break
		}
	}
	if path == nil {
		return strings.Join(append([]string{"flyio"}, literals...), " ") + " is not an auto-read subcommand", true
	}
	pathText := strings.Join(path, " ")
	if slices.Contains(flyLeaves, pathText) {
		for _, token := range argv[min(1+len(path), len(argv)):] {
			if !strings.HasPrefix(token, "-") {
				return "flyio " + pathText + " takes no argument; a word after it is a subcommand such as upgrade", true
			}
		}
	}
	options := argv[1:]
	if slices.Contains(options, "--") {
		return "flyio -- hides what follows from option checks", true
	}
	for _, token := range options {
		if isShortOptionCluster(token) {
			return "flyio option " + token + " is a short-option cluster or attached value; the wrapper's app pin does not read it", true
		}
	}
	apps := []string{}
	for i, token := range options {
		if strings.HasPrefix(token, "--no-tail=") {
			return "flyio " + token + " can turn the tail back on", true
		}
		if strings.HasPrefix(token, "--app=") {
			apps = append(apps, token[len("--app="):])
		}
		if !slices.Contains(flyValueFlags, token) {
			continue
		}
		if i+1 >= len(options) || strings.HasPrefix(options[i+1], "-") {
			return "flyio " + token + " needs a value that does not start with -, which flyctl would read as its own option", true
		}
		if token == "-a" || token == "--app" {
			apps = append(apps, options[i+1])
		}
	}
	for _, app := range apps {
		if !slices.Contains(c.flyApps, app) {
			if len(c.flyApps) > 0 {
				return "flyio app " + app + " is not " + strings.Join(c.flyApps, " or "), true
			}
			return "flyio app " + app + " is not allowed: config/site.json lists no Fly apps", true
		}
	}
	if len(apps) == 0 && !slices.Contains(flyUnpinned, pathText) {
		hint := "<an app from config/site.json>"
		if len(c.flyApps) > 0 {
			hint = strings.Join(c.flyApps, " or -a ")
		}
		return "flyio " + pathText + " needs -a " + hint + "; without it flyctl resolves the app from an id", true
	}
	if path[0] == "logs" {
		tailOff := false
		for _, token := range options {
			if slices.Contains(flyNoTail, token) {
				tailOff = true
			}
		}
		if !tailOff {
			return "flyio logs without --no-tail streams forever", true
		}
	}
	return "", false
}

func (c *Classifier) toolRefusal(argv, tokens, literals []string) (string, bool) {
	argv0 := argv[0]
	if argv0 == "flyio" {
		return c.flyRefusal(argv, literals)
	}
	if argv0 == "git" && len(tokens) > 1 {
		if tokens[1] == "branch" {
			return gitBranchRefusal(argv, len(tokens))
		}
		if tokens[1] == "fetch" {
			return gitFetchRefusal(argv, len(tokens))
		}
	}
	if argv0 == "gh" {
		return ghRepoRefusal(argv)
	}
	return "", false
}

func (c *Classifier) ReadOnlyReason(argv []string, req Request) Class {
	if req.Root {
		return refuse("a root request is never auto-approved")
	}
	if len(argv) == 0 || argv[0] == "" {
		return refuse("empty argv")
	}
	argv0 := argv[0]
	if reason, bad := policy.RuntimeArgv0Error(argv0); bad {
		return refuse(reason)
	}
	literals := literalsOf(argv)
	for _, never := range neverPaths {
		if never.path[0] == argv0 && startsWithPath(literals, never.path) {
			return refuse(strings.Join(never.path, " ") + " " + never.why)
		}
	}
	if hasConfigEnv(literals) {
		return refuse("config env prints environment values")
	}
	if argv0 == "aws" && awsSecretOp(literals) {
		return refuse("aws " + strings.Join(literals, " ") + " returns a secret or mints credentials")
	}
	if argv0 == "aws" && awsOpListed(awsOutfileOps, literals) {
		return refuse("aws " + strings.Join(literals, " ") + " writes a local file")
	}
	for _, token := range argv {
		if strings.Contains(token, "file://") || strings.Contains(token, "fileb://") {
			return refuse("an argument reads a local file")
		}
	}
	tokens := policy.AllowAlwaysTokens(argv)
	if tokens == nil {
		return refuse(strings.Join(append([]string{argv0}, literals...), " ") + " is not an allowlisted read prefix")
	}
	rule, ok := c.tool(argv0)
	if !ok {
		return refuse(argv0 + " has no auto-approve decision")
	}
	if argv0 == "aws" {
		if reason, bad := AWSAllowlistRefusal(tokens[1], tokens[2]); bad {
			return refuse(reason)
		}
	}
	allowRule, hasRule := policy.AllowAlwaysPattern(argv)
	ruleRefusal, ruleRefused := "no Allow Always rule", true
	if hasRule && allowRule != "" {
		ruleRefusal, ruleRefused = policy.AllowRuleRefusal(allowRule)
	}
	if ruleRefused {
		return refuse("Allow Always would refuse this: " + ruleRefusal)
	}
	if rule.Refuse {
		return refuse(argv0 + " is never auto-approved: " + rule.Why)
	}
	if reason, bad := credentialsRefusal(argv0, rule, req); bad {
		return refuse(reason)
	}
	checked := argv
	if rule.OutputFormats != nil {
		checked = withoutFormatOutput(argv, rule.OutputFormats)
	}
	if option, found := firstRefusedOption(checked, ruleOptions(rule)); found {
		return refuse("option " + option + " writes, executes or redirects")
	}
	if reason, bad := c.toolRefusal(argv, tokens, literals); bad {
		return refuse(reason)
	}
	if argv0 == "aws" {
		if reason, bad := awsUnlisted(argv, tokens[1], tokens[2]); bad {
			return refuse(reason)
		}
	} else if option, found := unlistedOption(checked, literals); found {
		return refuse("option " + option + " is not on the reviewed list for " + strings.Join(tokens, " "))
	}
	return Class{Prefix: strings.Join(tokens, " ")}
}

type Policy interface {
	AutoApproveReads() bool
	AskFromDefault(policy.Command) bool
	FileAction(policy.Command, policy.CredentialRequest) policy.Action
	EvaluateAwsProfile(string) policy.Action
}

func (c *Classifier) AutoReadFor(p Policy, argv []string, req Request) Class {
	if !p.AutoApproveReads() {
		return refuse("autoApproveReads is off")
	}
	if !p.AskFromDefault(policy.Argv(argv)) {
		return refuse("an explicit policy rule decided this, not default: ask")
	}
	if req.AwsProfile != "" && p.EvaluateAwsProfile(req.AwsProfile) != policy.Allow {
		return refuse("AWS profile " + req.AwsProfile + " is not allow-tier")
	}
	requested := append([]string{}, req.Credentials...)
	if req.AwsProfile != "" {
		requested = append(requested, AWSCredentialNames...)
	}
	bareForms := [][]string{OptionFreeArgv(argv)}
	if len(argv) > 0 && argv[0] == "flyio" {
		bareForms = append(bareForms, appPinnedArgv(argv))
	}
	credential := policy.CredentialRequest{Credentials: requested}
	if req.Profile != nil {
		credential.Profile, credential.HasProfile = *req.Profile, true
	}
	trusts := len(requested) == 0
	for _, bare := range bareForms {
		if trusts || p.FileAction(policy.Argv(bare), credential) == policy.Allow || (req.AwsProfile != "" && p.AskFromDefault(policy.Argv(bare))) {
			trusts = true
			break
		}
	}
	req.PolicyTrustsBare = trusts
	return c.ReadOnlyReason(argv, req)
}
