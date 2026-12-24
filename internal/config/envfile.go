package config

import (
	"fmt"
	"io"
	"os"
	"strings"

	"broker/internal/jscompat"
)

type Entry struct {
	Key   string
	Value string
}

var objectPrototypeNames = map[string]bool{
	"constructor": true, "__defineGetter__": true, "__defineSetter__": true,
	"hasOwnProperty": true, "__lookupGetter__": true, "__lookupSetter__": true,
	"isPrototypeOf": true, "propertyIsEnumerable": true, "toString": true,
	"valueOf": true, "__proto__": true, "toLocaleString": true,
}

func splitLines(raw string) []string {
	pieces := strings.Split(raw, "\n")
	for i := 0; i < len(pieces)-1; i++ {
		pieces[i] = strings.TrimSuffix(pieces[i], "\r")
	}
	return pieces
}

func unquote(val string) string {
	if len(val) == 0 {
		return val
	}
	first, last := val[0], val[len(val)-1]
	if (first == '"' && last == '"') || (first == '\'' && last == '\'') {
		if len(val) == 1 {
			return ""
		}
		return val[1 : len(val)-1]
	}
	return val
}

func ParseEnvFile(raw string, inEnvironment func(key string) bool) []Entry {
	var out []Entry
	taken := map[string]bool{}
	for _, line0 := range splitLines(raw) {
		line := jscompat.TrimLeft(line0)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := jscompat.Trim(line[:eq])
		if taken[key] || objectPrototypeNames[key] || inEnvironment(key) {
			continue
		}
		taken[key] = true
		out = append(out, Entry{Key: key, Value: unquote(jscompat.Trim(line[eq+1:]))})
	}
	return out
}

func EnvFilePath(lookup Lookup, cwd string) string {
	if v, ok := lookup("BROKER_ENV_FILE"); ok && v != "" {
		return v
	}
	return joinPath(cwd, ".env")
}

func LoadEnvFile(lookup Lookup, set func(key, value string) error, cwd string, log io.Writer) {
	path := EnvFilePath(lookup, cwd)
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	entries := ParseEnvFile(jscompat.DecodeUTF8(data), func(key string) bool {
		_, ok := lookup(key)
		return ok
	})
	n := 0
	for _, e := range entries {
		if err := set(e.Key, e.Value); err != nil {
			continue
		}
		n++
	}
	fmt.Fprintf(log, "[env] loaded %d vars from %s\n", n, path)
}
