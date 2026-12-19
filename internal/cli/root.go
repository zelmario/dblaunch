// Package cli implements the dblaunch command line. Commands, flags and the
// deploy syntax are compatible with anydbver; output is dbLaunch's own.
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"

	"github.com/spf13/cobra"

	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/plan"
)

// Version information, set at build time with -ldflags.
var (
	Version = "dev"
	Commit  = ""
	Built   = ""
)

// ExitError carries an exit code to main.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string { return e.Err.Error() }
func (e *ExitError) Unwrap() error { return e.Err }

func exitf(code int, format string, a ...any) error {
	return &ExitError{Code: code, Err: fmt.Errorf(format, a...)}
}

// globals are the persistent flags shared by every command.
type globals struct {
	provider  string
	namespace string
	memory    string
	cpus      string
	verbose   bool
	json      bool
	stdout    io.Writer
	stderr    io.Writer
}

func (g *globals) user() string {
	for _, k := range []string{"DBLAUNCH_USER", "USER"} {
		if u := os.Getenv(k); u != "" {
			return u
		}
	}
	return "dblaunch"
}

func (g *globals) scope() docker.Scope { return docker.NewScope(g.user(), g.namespace) }

func (g *globals) arch() string {
	if runtime.GOARCH == "arm64" {
		return "aarch64"
	}
	return "x86_64"
}

func (g *globals) printJSON(v any) error {
	enc := json.NewEncoder(g.stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// NewRoot builds the command tree.
func NewRoot(stdout, stderr io.Writer) *cobra.Command {
	g := &globals{stdout: stdout, stderr: stderr}
	root := &cobra.Command{
		Use:   "dblaunch",
		Short: "Fast multi-node database environments for testing and bug reproduction",
		Long: `dblaunch deploys throwaway database environments: real OS nodes with
systemd and vendor packages, or vendor images with --fast, wired together
(replication, backups, monitoring, proxies). Its command syntax is the same
as anydbver's.`,
		Version:       versionString(),
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetVersionTemplate("dblaunch {{.Version}}\n")
	pf := root.PersistentFlags()
	pf.StringVarP(&g.provider, "provider", "p", "docker", "provider: docker, docker-image or kubectl")
	pf.StringVarP(&g.namespace, "namespace", "n", "", "namespace, so several environments can coexist")
	pf.StringVarP(&g.memory, "memory", "m", "", "memory limit for each OS node, for example 2g")
	pf.StringVar(&g.cpus, "cpus", "", "CPU limit for each node, for example 2 or 1.5")
	pf.BoolVar(&g.verbose, "verbose", false, "print every step and its output")
	pf.BoolVar(&g.json, "json", false, "print machine-readable JSON")

	root.AddCommand(
		deployCmd(g), planCmd(g), verifyCmd(g), destroyCmd(g), listCmd(g), execCmd(g), shellCmd(g),
		namespaceCmd(g), containerCmd(g), updateCmd(g), versionsCmd(g), testCmd(g),
		playbookCmd(g), everestCmd(g), chaosCmd(g), mcpCmd(g),
	)
	return root
}

func versionString() string {
	s := Version
	if Commit != "" {
		s += " (" + Commit + ")"
	}
	if Built != "" {
		s += " built " + Built
	}
	return s
}

// Main runs the CLI and returns the process exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	root := NewRoot(stdout, stderr)
	root.SetArgs(args)
	err := root.Execute()
	if err == nil {
		return 0
	}
	var ee *ExitError
	if errors.As(err, &ee) {
		if ee.Err != nil && ee.Err.Error() != "" {
			fmt.Fprintln(stderr, ee.Err)
		}
		return ee.Code
	}
	if errors.Is(err, docker.ErrNotUsable) {
		fmt.Fprintln(stderr, "Error:", err)
		return plan.CodeNotConfigured
	}
	fmt.Fprintln(stderr, "Error:", err)
	return plan.CodeError
}

// notYet marks commands whose engine lands in a later phase.
func notYet(what string) error {
	return exitf(plan.CodeError, "%s is not available yet in this dblaunch build", what)
}
