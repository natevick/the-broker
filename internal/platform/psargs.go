package platform

import "strings"

func ParsePSArgs(output string) []string {
	text := strings.TrimSuffix(output, "\n")
	argv := []string{}
	for _, token := range strings.Split(text, " ") {
		if token != "" {
			argv = append(argv, token)
		}
	}
	return argv
}
