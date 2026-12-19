// Package dsl splits deploy arguments into nodes and tokens. It only parses
// the syntax; package plan gives the tokens their meaning.
//
// Syntax (compatible with anydbver):
//
//	deploy [node0 tokens] [nodeN tokens]...
//	token  = keyword [":" rest] | keyword "," options   (comma form)
//	rest   = [version ","] option ("," option)*         (most keywords)
//	       | node list                                   (node-list keywords)
//	option = name ["=" value]
package dsl

import (
	"fmt"
	"strconv"
	"strings"
)

// Option is one option of a token, in the order typed.
type Option struct {
	Name     string
	Value    string
	HasValue bool
}

// Token is one keyword with its version and options.
type Token struct {
	Raw     string
	Keyword string // as typed, before alias resolution
	Version string // empty when not given; "latest" when typed
	// Rest is the raw text after ':' for node-list keywords.
	Rest    string
	Options []Option
}

// Get returns the last value of an option (later options win).
func (t *Token) Get(name string) (Option, bool) {
	for i := len(t.Options) - 1; i >= 0; i-- {
		if t.Options[i].Name == name {
			return t.Options[i], true
		}
	}
	return Option{}, false
}

// Has reports whether the option is present.
func (t *Token) Has(name string) bool { _, ok := t.Get(name); return ok }

// Node is one node and its tokens.
type Node struct {
	Name   string // node0, node1, ...
	Index  int
	Tokens []Token
}

// SyntaxError is a token the parser cannot read.
type SyntaxError struct {
	Arg string
	Msg string
}

func (e *SyntaxError) Error() string { return fmt.Sprintf("%q: %s", e.Arg, e.Msg) }

// IsNodeRef reports whether s names a node: nodeN or default (node0).
func IsNodeRef(s string) bool {
	if s == "default" {
		return true
	}
	_, ok := NodeIndex(s)
	return ok
}

// NodeIndex parses nodeN (or default) into N. Only canonical forms are
// accepted: node0, node1, node12, never node01 or node1x.
func NodeIndex(s string) (int, bool) {
	if s == "default" {
		return 0, true
	}
	if !strings.HasPrefix(s, "node") || len(s) == 4 {
		return 0, false
	}
	digits := s[4:]
	if len(digits) > 1 && digits[0] == '0' {
		return 0, false
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// NodeName returns the canonical name of node n.
func NodeName(n int) string { return "node" + strconv.Itoa(n) }

// isVersion reports whether the first element after ':' is a version:
// it has no '=', and it is a node reference, or starts with a digit,
// "main" or "latest", optionally after a leading 'v'.
func isVersion(s string) bool {
	if s == "" || strings.Contains(s, "=") {
		return false
	}
	if IsNodeRef(s) || s == "latest" {
		return true
	}
	s = strings.TrimPrefix(s, "v")
	if strings.HasPrefix(s, "main") {
		return true
	}
	return s != "" && s[0] >= '0' && s[0] <= '9'
}

// Parse splits deploy arguments into nodes. isNodeList tells which
// keywords (after alias resolution) take a raw node list as their value;
// resolve maps a typed keyword to its canonical name.
func Parse(args []string, resolve func(string) string, isNodeList func(string) bool) ([]Node, []error) {
	var errs []error
	byIndex := map[int]*Node{}
	var order []int
	cur := -1
	ensure := func(i int) {
		if _, ok := byIndex[i]; !ok {
			byIndex[i] = &Node{Name: NodeName(i), Index: i}
			order = append(order, i)
		}
		cur = i
	}
	for _, arg := range args {
		if arg == "" {
			continue
		}
		if strings.HasPrefix(arg, "node") || arg == "default" {
			n, ok := NodeIndex(arg)
			if !ok {
				errs = append(errs, &SyntaxError{Arg: arg, Msg: "not a node name, use node0, node1, node2..."})
				continue
			}
			ensure(n)
			continue
		}
		if cur < 0 {
			ensure(0)
		}
		tok, err := ParseToken(arg, resolve, isNodeList)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		byIndex[cur].Tokens = append(byIndex[cur].Tokens, tok)
	}
	if len(order) == 0 {
		ensure(0)
	}
	nodes := make([]Node, 0, len(order))
	for _, i := range sortedInts(order) {
		nodes = append(nodes, *byIndex[i])
	}
	return nodes, errs
}

// ParseToken parses one keyword token.
func ParseToken(arg string, resolve func(string) string, isNodeList func(string) bool) (Token, error) {
	t := Token{Raw: arg}
	s := arg
	// Comma form: "kw,opt..." with no ':' before the first ',' reads as "kw:opt...".
	if c := strings.IndexByte(s, ','); c >= 0 {
		if k := strings.IndexByte(s, ':'); k < 0 || k > c {
			s = s[:c] + ":" + s[c+1:]
		}
	}
	kw, rest, hasRest := strings.Cut(s, ":")
	if kw == "" {
		return t, &SyntaxError{Arg: arg, Msg: "missing keyword"}
	}
	t.Keyword = kw
	if !hasRest || rest == "" {
		return t, nil
	}
	canon := kw
	if resolve != nil {
		canon = resolve(kw)
	}
	if isNodeList != nil && isNodeList(canon) {
		t.Rest = rest
		return t, nil
	}
	parts := strings.Split(rest, ",")
	if isVersion(parts[0]) {
		t.Version = parts[0]
		parts = parts[1:]
	}
	for _, p := range parts {
		if p == "" {
			continue
		}
		name, val, has := strings.Cut(p, "=")
		if name == "" {
			return t, &SyntaxError{Arg: arg, Msg: fmt.Sprintf("option %q has no name", p)}
		}
		t.Options = append(t.Options, Option{Name: name, Value: val, HasValue: has})
	}
	return t, nil
}

func sortedInts(a []int) []int {
	out := append([]int(nil), a...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
