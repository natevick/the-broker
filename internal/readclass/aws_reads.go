package readclass

import (
	"slices"
	"strings"
)

var awsReads = parseAWSReads(awsReadsText)

var awsGlobalOptions = []string{
	"--region", "--output", "--query", "--no-paginate", "--no-cli-pager", "--color",
	"--cli-read-timeout", "--cli-connect-timeout", "--no-cli-auto-prompt",
}

func parseAWSReads(text string) map[string][]string {
	reads := map[string][]string{}
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			reads[fields[0]+" "+fields[1]] = fields[2:]
		}
	}
	return reads
}

func AWSReads() map[string][]string { return awsReads }

func awsUnlisted(argv []string, service, op string) (string, bool) {
	name := service + " " + op
	params, ok := awsReads[name]
	if !ok {
		return "aws " + name + " is not on the reviewed command list", true
	}
	for _, token := range argv[1:] {
		if token == "-" || !strings.HasPrefix(token, "-") {
			continue
		}
		option, _, _ := strings.Cut(token, "=")
		if !slices.Contains(awsGlobalOptions, option) && !(strings.HasPrefix(option, "--") && slices.Contains(params, option[2:])) {
			return "option " + token + " is not on the reviewed list for aws " + name, true
		}
	}
	return "", false
}
