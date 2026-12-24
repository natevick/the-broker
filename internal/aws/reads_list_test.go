package aws

import (
	"os"
	"sort"
	"strings"
	"testing"

	"broker/internal/readclass"
)

const readsFile = "../readclass/aws_reads_list.go"

var neverListedParams = map[string]bool{"cli-input-json": true, "cli-input-yaml": true, "generate-cli-skeleton": true, "outfile": true}

var heldBack = map[string]string{
	"logs describe-subscription-filters": "newer models return an apiKey member",
	"pi get-performance-analysis-report": "newer models return a sensitive RecommendationDetails member",
}

func TestWriteAWSReads(t *testing.T) {
	if os.Getenv("UPDATE_AWS_READS") != "1" {
		t.Skip("set UPDATE_AWS_READS=1 to rewrite " + readsFile + " from the installed aws-cli, then review the diff")
	}
	_, rows := modelRows(t)
	lines := []string{}
	for _, r := range rows {
		if r.op == "" || r.flagged() || heldBack[r.service+" "+r.op] != "" || !readclass.AWSReadCandidate(r.service, r.op) {
			continue
		}
		line := []string{r.service, r.op}
		for _, p := range r.params {
			if !neverListedParams[p] {
				line = append(line, p)
			}
		}
		lines = append(lines, strings.Join(line, " "))
	}
	sort.Strings(lines)
	text := "package readclass\n\nconst awsReadsText = `\n" + strings.Join(lines, "\n") + "\n`\n"
	if err := os.WriteFile(readsFile, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d commands written", len(lines))
}
