package corpus

import (
	"reflect"
	"strings"
	"testing"
)

// TestEveryLineIsAnEntry catches a line parse would skip: one without the
// "name | arguments" separator.
func TestEveryLineIsAnEntry(t *testing.T) {
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") && !strings.Contains(line, "|") {
			t.Errorf("corpus.txt:%d has no '|': %.60s", i+1, line)
		}
	}
}

func TestAllParses(t *testing.T) {
	es := All()
	if len(es) < 20 {
		t.Fatalf("only %d entries", len(es))
	}
	seen := map[string]bool{}
	for _, e := range es {
		if e.Name == "" || len(e.Args) == 0 {
			t.Fatalf("bad entry %+v", e)
		}
		if seen[e.Name] {
			t.Fatalf("duplicate name %s", e.Name)
		}
		seen[e.Name] = true
	}
}

func names(es []Entry) []string {
	var n []string
	for _, e := range es {
		n = append(n, e.Name)
	}
	return n
}

func TestSelect(t *testing.T) {
	es := []Entry{{Name: "pxc80"}, {Name: "pxc57-el7"}, {Name: "ps-async"}}
	for _, c := range []struct {
		pat  string
		want []string
	}{
		{"all", []string{"pxc80", "pxc57-el7", "ps-async"}},
		{"pxc", []string{"pxc80", "pxc57-el7"}},
		{"pxc%", []string{"pxc80", "pxc57-el7"}},
		{"pxc__", []string{"pxc80"}},
		{"%async", []string{"ps-async"}},
		{"nothing", nil},
	} {
		if got := names(Select(es, c.pat)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("Select(%q) = %v, want %v", c.pat, got, c.want)
		}
	}
}

func TestSkipOS(t *testing.T) {
	e := Entry{Name: "pxc57-el7", Args: []string{"os:el7", "pxc:5.7", "node1", "os:el9,x"}}
	if _, ok := SkipOS(e, []string{"el7"}); !ok {
		t.Error("el7 not skipped")
	}
	if _, ok := SkipOS(e, []string{"el9"}); !ok {
		t.Error("os:el9,x not skipped")
	}
	if _, ok := SkipOS(e, []string{"jammy", ""}); ok {
		t.Error("jammy skipped")
	}
}

func TestWithRegistryCache(t *testing.T) {
	for _, c := range []struct{ in, want []string }{
		{[]string{"k3d", "k8s-pg", "node1", "k3d:1.31"}, []string{"k3d,registry-cache=http://r:5000", "k8s-pg", "node1", "k3d:1.31,registry-cache=http://r:5000"}},
		{[]string{"k3d:1.30,nodes=3", "x"}, []string{"k3d:1.30,nodes=3,registry-cache=http://r:5000", "x"}},
		{[]string{"ps:8.4"}, []string{"ps:8.4"}},
	} {
		if got := WithRegistryCache(c.in, "http://r:5000"); !reflect.DeepEqual(got, c.want) {
			t.Errorf("WithRegistryCache(%v) = %v", c.in, got)
		}
	}
}
