package deploy

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/zelmario/dblaunch/internal/node"
	"github.com/zelmario/dblaunch/internal/plan"
)

func TestSplitShell(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []string
	}{
		{"--max-connections=777", []string{"--max-connections=777"}},
		{"  a  b ", []string{"a", "b"}},
		{`--init-command='SET x = 1' "b c"`, []string{"--init-command=SET x = 1", "b c"}},
		{`''`, []string{""}},
	} {
		got, err := splitShell(c.in)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("splitShell(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	if _, err := splitShell(`'open`); err == nil {
		t.Error("unterminated quote accepted")
	}
}

func TestApplyImageOptions(t *testing.T) {
	f := filepath.Join(t.TempDir(), "ep.sh")
	if err := os.WriteFile(f, []byte("exec mysqld \"$@\""), 0o644); err != nil {
		t.Fatal(err)
	}
	c := &plan.Component{Keyword: "percona-server", Options: map[string]string{
		"expose": "3307:3306", "cpus": "1.5", "cpuset": "0-1", "memory": "1g",
		"args": "--max-connections=777", "entrypoint": f,
	}}
	sp := node.Spec{Args: []string{"-p", "x"}, Cmd: []string{"--server-id=1"}}
	if err := applyImageOptions(&sp, c); err != nil {
		t.Fatal(err)
	}
	wantArgs := []string{"-p", "x", "-p", "3307:3306", "--cpuset-cpus=0-1", "--entrypoint=/bin/sh"}
	wantCmd := []string{"-c", "exec mysqld \"$@\"", "dblaunch-entrypoint", "--server-id=1", "--max-connections=777"}
	if !reflect.DeepEqual(sp.Args, wantArgs) || !reflect.DeepEqual(sp.Cmd, wantCmd) || sp.CPUs != "1.5" || sp.Memory != "1g" {
		t.Errorf("got args %q cmd %q cpus %q memory %q", sp.Args, sp.Cmd, sp.CPUs, sp.Memory)
	}
}

func TestEntrypointOnOwnEntrypoint(t *testing.T) {
	c := &plan.Component{Keyword: "postgresql", Options: map[string]string{"entrypoint": "/x"}}
	sp := node.Spec{Args: []string{"--entrypoint", "/bin/sh"}}
	if err := applyImageOptions(&sp, c); err == nil {
		t.Error("entrypoint= accepted on a node with its own entrypoint")
	}
}
