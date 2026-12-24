package main

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"sync"

	"broker/internal/jscompat"
)

func revive(v any) any {
	switch x := v.(type) {
	case []any:
		for i := range x {
			x[i] = revive(x[i])
		}
		return x
	case *jscompat.Object:
		if raw, ok := x.Get("$u16"); ok {
			units := raw.([]any)
			out := make([]uint16, len(units))
			for i, u := range units {
				out[i] = uint16(u.(float64))
			}
			return jscompat.FromUnits(out)
		}
		if raw, ok := x.Get("$file"); ok {
			b, err := os.ReadFile(raw.(string))
			if err != nil {
				fatal("bad $file: %v", err)
			}
			return string(b)
		}
		if raw, ok := x.Get("$cat"); ok {
			var sb strings.Builder
			for _, part := range revive(raw).([]any) {
				sb.WriteString(part.(string))
			}
			return sb.String()
		}
		if raw, ok := x.Get("$hex"); ok {
			b, err := hex.DecodeString(raw.(string))
			if err != nil {
				fatal("bad $hex: %v", err)
			}
			return b
		}
		out := jscompat.NewObject()
		for _, k := range x.Keys() {
			val, _ := x.Get(k)
			out.Set(k, revive(val))
		}
		return out
	}
	return v
}

var repoDir = sync.OnceValue(func() string {
	dir, err := os.Getwd()
	if err != nil {
		fatal("%v", err)
	}
	return dir
})

func fatal(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "go driver: "+format+"\n", a...)
	os.Exit(2)
}

func run(id, fnName string, args []any) string {
	fn, ok := registry[fnName]
	if !ok {
		fatal("case %s: no registry entry for %s", id, fnName)
	}
	value, err := fn(args)
	if err != nil {
		if os.Getenv("DIFF_DEBUG") != "" {
			fmt.Fprintf(os.Stderr, "go driver: case %s: %v\n", id, err)
		}
		return `{"error":true}`
	}
	if _, undefined := value.(jscompat.Undefined); undefined {
		return `{"undefined":true}`
	}
	text, err := jscompat.Marshal(value)
	if err != nil {
		return `{"error":true}`
	}
	return `{"value":` + text + `}`
}

func main() {
	if len(os.Args) != 2 {
		fatal("usage: godriver <corpus.jsonl>")
	}
	f, err := os.Open(os.Args[1])
	if err != nil {
		fatal("%v", err)
	}
	defer f.Close()
	out := bufio.NewWriter(os.Stdout)
	defer out.Flush()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 1<<26)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		parsed, err := jscompat.Parse(line)
		if err != nil {
			fatal("bad corpus line %q: %v", line, err)
		}
		c := parsed.(*jscompat.Object)
		id, _ := c.Get("id")
		fn, _ := c.Get("fn")
		args, _ := c.Get("args")
		argList, _ := args.([]any)
		fmt.Fprintf(out, "%s\t%s\n", id.(string), run(id.(string), fn.(string), revive(argList).([]any)))
	}
	if err := scanner.Err(); err != nil {
		fatal("%v", err)
	}
}
