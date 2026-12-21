// Package corpus holds dbLaunch's built-in deploy tests: one deploy per
// entry, each proven by verify. `dblaunch test` and tools/corpus/run.sh
// both read corpus.txt.
package corpus

import (
	_ "embed"
	"regexp"
	"strings"
)

//go:embed corpus.txt
var text string

// matrix.txt and k8s.txt are wider combination lists, run on the test box
// (CORPUS=internal/corpus/matrix.txt tools/corpus/run.sh).
var (
	//go:embed matrix.txt
	matrixText string
	//go:embed k8s.txt
	k8sText string
)

// Examples returns every deploy that verify proved, for deploy help:
// the corpus, the matrix and the operators list, without repeats.
func Examples() []Entry {
	seen := map[string]bool{}
	var out []Entry
	for _, s := range []string{text, matrixText, k8sText} {
		for _, e := range parse(s) {
			if c := e.Command(); !seen[c] {
				seen[c] = true
				out = append(out, e)
			}
		}
	}
	return out
}

// Entry is one built-in test.
type Entry struct {
	Name string   `json:"name"`
	Args []string `json:"args"`
}

// Command returns the deploy arguments as one line.
func (e Entry) Command() string { return strings.Join(e.Args, " ") }

// All returns every entry, in file order.
func All() []Entry { return parse(text) }

func parse(s string) []Entry {
	var out []Entry
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, args, ok := strings.Cut(line, "|")
		if !ok {
			continue
		}
		out = append(out, Entry{Name: strings.TrimSpace(name), Args: strings.Fields(args)})
	}
	return out
}

// Select returns the entries a test argument names: "all" and "list" mean
// every entry; a pattern with % or _ is matched as SQL LIKE on the name,
// as anydbver does; anything else matches names containing it.
func Select(entries []Entry, pattern string) []Entry {
	if pattern == "all" || pattern == "list" || pattern == "" {
		return entries
	}
	match := func(name string) bool { return strings.Contains(name, pattern) }
	if strings.ContainsAny(pattern, "%_") {
		var b strings.Builder
		b.WriteString("^")
		for _, r := range pattern {
			switch r {
			case '%':
				b.WriteString(".*")
			case '_':
				b.WriteString(".")
			default:
				b.WriteString(regexp.QuoteMeta(string(r)))
			}
		}
		b.WriteString("$")
		re := regexp.MustCompile(b.String())
		match = re.MatchString
	}
	var out []Entry
	for _, e := range entries {
		if match(e.Name) {
			out = append(out, e)
		}
	}
	return out
}

// SkipOS tells whether an entry is skipped by --skip-os: its name contains
// one of the values, or its command has os:<value>.
func SkipOS(e Entry, skip []string) (string, bool) {
	for _, s := range skip {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if strings.Contains(e.Name, s) {
			return s, true
		}
		for _, a := range e.Args {
			if a == "os:"+s || strings.HasPrefix(a, "os:"+s+",") {
				return s, true
			}
		}
	}
	return "", false
}

// WithRegistryCache adds registry-cache=<url> to every k3d keyword of the
// arguments (anydbver adds it to the last one only).
func WithRegistryCache(args []string, url string) []string {
	if url == "" {
		return args
	}
	out := append([]string(nil), args...)
	for i, a := range out {
		if a == "k3d" || strings.HasPrefix(a, "k3d:") || strings.HasPrefix(a, "k3d,") {
			out[i] = a + ",registry-cache=" + url
		}
	}
	return out
}
