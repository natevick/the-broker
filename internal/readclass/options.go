package readclass

import (
	"slices"
	"strings"
)

type optionPath struct {
	path    []string
	allowed []string
}

type optionTable struct {
	tool       string
	every      []string
	digits     string
	eitherDash bool
	paths      []optionPath
}

func on(path string, options ...string) optionPath {
	allowed := []string{}
	for _, group := range options {
		allowed = append(allowed, strings.Fields(group)...)
	}
	return optionPath{path: strings.Fields(path), allowed: allowed}
}

const (
	gitDiffOptions = `-p -u --patch -s --no-patch --raw --stat --numstat --shortstat --dirstat --summary --compact-summary
		--name-only --name-status --cc --no-color --color --word-diff --word-diff-regex --color-words --color-moved
		--no-renames -M --find-renames -C --find-copies --find-copies-harder -D --irreversible-delete --diff-filter -S -G --pickaxe-all --pickaxe-regex
		-w -b --ignore-all-space --ignore-space-change --ignore-blank-lines --ignore-space-at-eol --ignore-cr-at-eol
		-U --unified --inter-hunk-context -W --function-context -R --relative --no-relative --exit-code -q --quiet
		--abbrev --full-index --binary --check --no-prefix --minimal --patience --histogram --anchored --diff-algorithm
		-a --ignore-submodules --no-ext-diff --no-textconv -z`
	gitRangeOptions = `-n --max-count --skip --since --after --until --before --author --committer --grep -i --regexp-ignore-case
		--invert-grep --all-match -E --extended-regexp -F --fixed-strings -P --perl-regexp --all --branches --tags --remotes
		--glob --exclude --first-parent --merges --no-merges --min-parents --max-parents`
	gitLogOptions = `--oneline --graph --decorate --no-decorate --decorate-refs --decorate-refs-exclude --format --pretty
		--abbrev-commit --no-abbrev-commit --date --relative-date --reverse --topo-order --date-order --author-date-order --follow -L
		--left-right --cherry-pick --cherry-mark --cherry --left-only --right-only --boundary --simplify-merges
		--simplify-by-decoration --full-history --dense --sparse --ancestry-path --source --children --parents --not
		--no-walk --walk-reflogs -g --notes --no-notes --mailmap --no-mailmap --use-mailmap --log-size -m --diff-merges --no-diff-merges`
	ghRepoOptions = "--json -R --repo"
	tableOptions  = "--format --no-header"
	flyApp        = "-a --app"
	flyJSON       = "-j --json"
	hbOne         = "--project-id --id"
	hbPage        = "--project-id --limit"
)

var optionTables = []optionTable{
	{tool: "git", digits: "nUMC", paths: []optionPath{
		on("status", `-s --short -b --branch -sb -bs --show-stash --porcelain --long -v --verbose -u -uall --untracked-files
			--ignore-submodules --ignored -z --column --no-column --ahead-behind --no-ahead-behind --renames --no-renames --find-renames`),
		on("log", gitDiffOptions, gitRangeOptions, gitLogOptions),
		on("show", gitDiffOptions, gitRangeOptions, gitLogOptions),
		on("diff", gitDiffOptions, "--cached --staged --merge-base --base --ours --theirs"),
		on("branch", `-a --all -r --remotes -v --verbose -vv -av -avv -va -rv -vr --list -l --contains --no-contains --merged --no-merged
			--points-at --show-current --sort --format --column --no-column --color --no-color --abbrev --no-abbrev
			-i --ignore-case --omit-empty -q --quiet`),
		on("fetch", `--all --tags -t --no-tags -n --prune -p --depth --deepen --shallow-since --shallow-exclude --unshallow --dry-run
			-v --verbose -q --quiet --progress --no-progress -j --jobs --ipv4 --ipv6 --no-recurse-submodules`),
		on("ls-files", `--cached -d --deleted -m --modified --others -i --ignored -s --stage -u --unmerged -k --killed -z -t -v -f
			-x --exclude --exclude-standard --error-unmatch --full-name --abbrev --eol --deduplicate --format --with-tree
			--directory --no-empty-directory`),
		on("ls-remote", "--heads --branches --tags -t --refs -q --quiet --exit-code --get-url --sort --symref"),
		on("rev-parse", `--abbrev-ref --short --verify -q --quiet --show-toplevel --show-prefix --show-cdup --is-inside-work-tree
			--is-inside-git-dir --is-bare-repository --is-shallow-repository --absolute-git-dir --git-common-dir --symbolic
			--symbolic-full-name --all --branches --tags --remotes --glob --exclude --not --default --revs-only --no-revs --flags --no-flags
			--sq --show-superproject-working-tree --show-object-format --show-ref-format --path-format --git-path --since --until`),
		on("describe", `--all --tags --contains --abbrev --candidates --exact-match --debug --long --match --exclude --always
			--first-parent --dirty --broken`),
		on("blame", `-b --root --show-stats -L -l -t --reverse --first-parent -p --porcelain --line-porcelain --incremental --encoding
			--date -M -C --score-debug -f --show-name -n --show-number -s -e --show-email -w --abbrev --since --ignore-rev
			--progress --no-progress --color-lines --color-by-age`),
		on("shortlog", gitRangeOptions, "-s --summary --numbered -e --email -sn -ns -sne -nse --format --group -w"),
	}},
	{tool: "gh", paths: []optionPath{
		on("pr view", ghRepoOptions, "-c --comments"),
		on("pr list", ghRepoOptions, "--app -a --assignee -A --author -B --base -d --draft -H --head -l --label -L --limit -S --search -s --state"),
		on("pr diff", "-R --repo --color -e --exclude --name-only --patch"),
		on("pr checks", ghRepoOptions, "--fail-fast -i --interval --required --watch"),
		on("pr status", ghRepoOptions, "-c --conflict-status"),
		on("issue view", ghRepoOptions, "-c --comments"),
		on("issue list", ghRepoOptions, "--app -a --assignee -A --author -l --label -L --limit --mention -m --milestone -S --search -s --state --type"),
		on("run view", ghRepoOptions, "-a --attempt --exit-status -j --job --log --log-failed -v --verbose"),
		on("run list", ghRepoOptions, "-a --all -b --branch -c --commit --created -e --event -L --limit -s --status -u --user --workflow"),
		on("repo view", "--json -b --branch"),
		on("repo list", "--json --archived --fork -l --language -L --limit --no-archived --source --topic --visibility"),
		on("workflow list", ghRepoOptions, "-a --all -L --limit"),
	}},
	{tool: "flyio", paths: []optionPath{
		on("status", flyApp, flyJSON, "--rate"),
		on("logs", flyApp, flyJSON, "-m --machine -n --no-tail -r --region"),
		on("releases", flyApp, flyJSON, "--image"),
		on("services list", flyApp, flyJSON),
		on("incidents list", flyApp, flyJSON),
		on("version", flyJSON),
		on("apps list", flyJSON, "-q --quiet"),
		on("apps releases", flyApp, flyJSON, "--image"),
		on("machine list", flyApp, flyJSON, "-q --quiet"),
		on("machines list", flyApp, flyJSON, "-q --quiet"),
		on("machine status", flyApp, flyJSON, "-d --display-config"),
		on("machines status", flyApp, flyJSON, "-d --display-config"),
		on("machine leases view", flyApp, flyJSON),
		on("machines leases view", flyApp, flyJSON),
		on("secrets list", flyApp, flyJSON),
		on("config show", flyApp, "--toml --yaml"),
		on("config validate", flyApp, "-s --strict"),
		on("volumes list", flyApp, flyJSON, "--all"),
		on("volumes show", flyApp, flyJSON),
		on("volumes snapshots list", flyApp, flyJSON),
		on("certs list", flyApp, flyJSON),
		on("ips list", flyApp, flyJSON),
		on("ips private", flyApp, flyJSON),
		on("checks list", flyApp, flyJSON, "--check-name"),
		on("image show", flyApp, flyJSON),
		on("auth whoami", flyJSON),
		on("orgs list", flyJSON),
		on("scale show", flyApp, flyJSON),
	}},
	{tool: "badger", paths: []optionPath{
		on("faults list", hbPage, "--order -q --query"),
		on("faults get", hbOne),
		on("faults counts", "--project-id"),
		on("faults notices", hbOne, "--limit"),
		on("faults affected-users", hbOne, "-q --query"),
		on("projects get", "--id"),
		on("insights query", "--project-id -q --query --stream-ids --timezone --ts"),
		on("deployments list", hbPage, "--after --before -e --environment --local-user"),
	}},
	{tool: "crunchy", paths: []optionPath{
		on("list", tableOptions, "--team"),
		on("logs", "--tail"),
		on("scope", `--cluster --suite --database --bloat --blocking-queries --cache-hit --slowest-calls --connections --index-hit
			--index-size --locks --long-running --seq-scans --tables --unused-indexes --vacuum-stats`),
		on("role list", tableOptions, "--cluster"),
		on("config-param get", tableOptions, "--cluster"),
		on("config-param list-supported", tableOptions),
		on("network info", tableOptions, "--network"),
		on("network list", tableOptions, "--team"),
		on("network list-firewall-rules", tableOptions, "--network"),
		on("network list-peerings", tableOptions, "--network"),
		on("network get-peering", tableOptions, "--network --peering"),
		on("maintenance info", "--cluster"),
		on("team-member list", "--team"),
		on("team-member info", "--team --account --email"),
		on("upgrade status", "--cluster"),
	}},
	{tool: "tailscale", eitherDash: true, paths: []optionPath{
		on("status", "--json --active --header --peers --self --verbose"),
		on("ip", "--1 --4 --6 --assert"),
		on("ping", "--c --icmp --peerapi --size --timeout --tsmp --until-direct --verbose"),
	}},
	{tool: "mise", every: strings.Fields("-q --quiet -v --verbose"), paths: []optionPath{
		on("ls", `-b --backend -c --current -g --global -i --installed --grouped -J --json -l --local --no-global --project -m --missing
			--all-sources --monorepo --no-header --prefix --prunable --truncate --no-truncate`),
		on("which", "-t --tool --plugin --version"),
	}},
}

func allowedOptions(argv0 string, literals []string) (optionTable, []string) {
	for _, table := range optionTables {
		if table.tool != argv0 {
			continue
		}
		best, found := optionPath{}, false
		for _, p := range table.paths {
			if startsWithPath(literals, append([]string{argv0}, p.path...)) && (!found || len(p.path) > len(best.path)) {
				best, found = p, true
			}
		}
		return table, append(append([]string{}, table.every...), best.allowed...)
	}
	return optionTable{}, nil
}

func digitsOnly(text string) bool {
	if text == "" {
		return false
	}
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return false
		}
	}
	return true
}

func (table optionTable) countOption(token string) bool {
	if table.digits == "" || len(token) < 2 {
		return false
	}
	rest := token[1:]
	if strings.IndexByte(table.digits, rest[0]) >= 0 {
		rest = rest[1:]
	}
	return digitsOnly(rest)
}

func unlistedOption(argv, literals []string) (string, bool) {
	table, allowed := allowedOptions(argv[0], literals)
	for _, token := range argv[1:] {
		if token == "--" {
			return "", false
		}
		if token == "-" || !strings.HasPrefix(token, "-") {
			continue
		}
		name := token
		if table.eitherDash && !strings.HasPrefix(name, "--") {
			name = "-" + name
		}
		if strings.HasPrefix(name, "--") {
			name, _, _ = strings.Cut(name, "=")
		}
		if !slices.Contains(allowed, name) && !table.countOption(token) {
			return token, true
		}
	}
	return "", false
}
