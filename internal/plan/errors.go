package plan

import (
	"sort"
	"strings"

	"github.com/zelmario/dblaunch/internal/dsl"
	"github.com/zelmario/dblaunch/internal/keywords"
)

// Exit codes, compatible with anydbver.
const (
	CodeOK             = 0
	CodeError          = 1
	CodeNotConfigured  = 2
	CodeBackend        = 3
	CodeDeployFailed   = 4
	CodeImageMixed     = 5
	CodeUnknownKeyword = 6
	CodeUnknownVersion = 7
	CodeUnknownOption  = 8
)

// Problem is one validation error.
type Problem struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

// Errors collects every validation problem of a plan.
type Errors struct {
	Problems []Problem `json:"problems"`
}

func (e *Errors) add(code int, msg, hint string) {
	e.Problems = append(e.Problems, Problem{Code: code, Message: msg, Hint: hint})
}

// Empty reports whether no problem was found.
func (e *Errors) Empty() bool { return e == nil || len(e.Problems) == 0 }

func (e *Errors) Error() string {
	var b strings.Builder
	for i, p := range e.Problems {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("Error: " + p.Message)
		if p.Hint != "" {
			b.WriteString("\n  " + p.Hint)
		}
	}
	return b.String()
}

// ExitCode picks the exit code: keyword errors first, then options, image
// mixing and versions, the same precedence as anydbver.
func (e *Errors) ExitCode() int {
	if e.Empty() {
		return CodeOK
	}
	for _, c := range []int{CodeUnknownKeyword, CodeUnknownOption, CodeImageMixed, CodeUnknownVersion} {
		for _, p := range e.Problems {
			if p.Code == c {
				return c
			}
		}
	}
	return e.Problems[0].Code
}

func (e *Errors) unknownKeyword(node string, t dsl.Token) {
	if strings.TrimSpace(t.Raw) == "" {
		// "\ " at the end of a line: the shell passes a lone space and
		// runs the next line as a separate command.
		e.add(CodeUnknownKeyword, node+": an argument made only of spaces (\""+t.Raw+"\")",
			"Is there a space after a \\ at the end of a line? The shell then ends the command there and runs the next line on its own.")
		return
	}
	hint := "Run 'dblaunch deploy help keywords' to list valid keywords."
	if s := closest(t.Keyword, keywords.Names()); s != "" {
		hint = "Did you mean \"" + s + "\"? " + hint
	}
	e.add(CodeUnknownKeyword, node+": unknown keyword \""+t.Keyword+"\" (in \""+t.Raw+"\")", hint)
}

func (e *Errors) unknownOption(node string, kw *keywords.Keyword, t dsl.Token, opt string, image bool) {
	valid := kw.OptionNames(image)
	hint := "Valid options for " + kw.Name + ": " + strings.Join(valid, ", ")
	if s := closest(opt, valid); s != "" {
		hint = "Did you mean \"" + s + "\"? " + hint
	}
	e.add(CodeUnknownOption, node+": unknown option \""+opt+"\" for "+kw.Name+" (in \""+t.Raw+"\")", hint)
}

// closest returns the candidate with the smallest edit distance (at most 3),
// ties broken alphabetically.
func closest(s string, candidates []string) string {
	c := append([]string(nil), candidates...)
	sort.Strings(c)
	best, bestD := "", 4
	for _, x := range c {
		if d := levenshtein(s, x); d < bestD {
			best, bestD = x, d
		}
	}
	return best
}

func levenshtein(a, b string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}
