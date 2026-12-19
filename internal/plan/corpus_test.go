package plan

import (
	"bufio"
	"os"
	"strings"
	"testing"
)

// corpusBad lists corpus commands that anydbver rejects too (legacy or
// wrong syntax in its docs). Everything else in the corpus must validate.
var corpusBad = map[string]int{
	"install":   CodeUnknownKeyword,
	"cache:":    CodeUnknownKeyword,
	"hostname:": CodeUnknownKeyword,
	"master:":   CodeUnknownKeyword,
}

// splitWords splits a shell command line, honouring single and double quotes.
func splitWords(s string) []string {
	var out []string
	var cur strings.Builder
	in := byte(0)
	has := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case in != 0 && ch == in:
			in = 0
		case in != 0:
			cur.WriteByte(ch)
		case ch == '\'' || ch == '"':
			in, has = ch, true
		case ch == ' ' || ch == '\t':
			if has || cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
				has = false
			}
		default:
			cur.WriteByte(ch)
		}
	}
	if has || cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// deployArgs returns the arguments after "deploy", or nil if the line is
// not a deploy command.
func deployArgs(cmd string) []string {
	w := splitWords(cmd)
	for i, x := range w {
		if x == "deploy" {
			return w[i+1:]
		}
	}
	return nil
}

func TestCorpus(t *testing.T) {
	f, err := os.Open("../../docs/analysis/deploy-corpus.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	n := 0
	for sc.Scan() {
		src, cmd, ok := strings.Cut(sc.Text(), "\t")
		if !ok {
			continue
		}
		args := deployArgs(cmd)
		if args == nil {
			continue
		}
		n++
		want := CodeOK
		for frag, code := range corpusBad {
			for _, a := range args {
				if strings.HasPrefix(a, frag) {
					want = code
				}
			}
		}
		keep := strings.Contains(cmd, "--keep")
		var dargs []string
		for _, a := range args {
			if !strings.HasPrefix(a, "--") {
				dargs = append(dargs, a)
			}
		}
		_, errs := Build(dargs, Options{Keep: keep})
		if got := errs.ExitCode(); got != want {
			t.Errorf("%s: %s\n  exit %d, want %d\n%v", src, cmd, got, want, errs)
		}
	}
	if n < 300 {
		t.Fatalf("only %d corpus commands read", n)
	}
}
