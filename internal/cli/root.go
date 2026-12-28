// Package cli implements the dblaunch command line. Commands, flags and the
// deploy syntax are compatible with anydbver; output is dbLaunch's own.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/zelmario/dblaunch/internal/keywords"
	"github.com/zelmario/dblaunch/internal/windows"
	"io"
	"os"
	"runtime"
	"strings"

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
	pf.StringVarP(&g.memory, "memory", "m", "", "memory limit for each node, for example 2g")
	pf.StringVar(&g.cpus, "cpus", "", "CPU limit for each node, for example 2 or 1.5")
	pf.BoolVar(&g.verbose, "verbose", false, "print every step and its output")
	pf.BoolVar(&g.json, "json", false, "print machine-readable JSON")

	root.AddCommand(
		deployCmd(g), planCmd(g), verifyCmd(g), destroyCmd(g), listCmd(g), execCmd(g), shellCmd(g),
		namespaceCmd(g), containerCmd(g), updateCmd(g), versionsCmd(g), testCmd(g),
		playbookCmd(g), everestCmd(g), chaosCmd(g), mcpCmd(g), infoCmd(g), doctorCmd(g), imagesCmd(g),
	)
	root.SetHelpCommand(helpCmd(g, root))
	return root
}

// helpCmd is cobra's help command, plus the topics deploy help shows:
// "help keywords" and "help <keyword>" print the keyword help, so the
// commands in deploy help's banner all work.
func helpCmd(g *globals, root *cobra.Command) *cobra.Command {
	return &cobra.Command{
		Use:   "help [command | keywords | keyword]",
		Short: "Help about any command, keyword or deploy example",
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) > 0 {
				if args[0] == "keywords" {
					return deployHelp(g, args)
				}
				if _, ok := keywords.Lookup(args[0]); ok {
					if cmd, _, err := root.Find(args); err != nil || cmd == root {
						return deployHelp(g, args)
					}
				}
			}
			cmd, _, err := root.Find(args)
			if err != nil || cmd == nil {
				return exitf(plan.CodeError, "unknown help topic %q, run 'dblaunch deploy help keywords'", strings.Join(args, " "))
			}
			return cmd.Help()
		},
	}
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
// invoked holds the arguments of the running command: the MCP server runs
// commands in process, where os.Args is "dblaunch mcp".
var invoked []string

// commandLine is the command a user would type to repeat this one.
func commandLine() []string {
	out := []string{"dblaunch"}
	for _, a := range invoked {
		if a != "--json" { // the MCP server adds it for itself
			out = append(out, a)
		}
	}
	return out
}

func Main(args []string, stdout, stderr io.Writer) int {
	invoked = args
	windows.DataDir = dataDir()
	root := NewRoot(stdout, stderr)
	root.SetArgs(args)
	err := root.Execute()
	if err == nil {
		return 0
	}
	code, msg := plan.CodeError, err.Error()
	var ee *ExitError
	switch {
	case errors.As(err, &ee):
		code, msg = ee.Code, ""
		if ee.Err != nil {
			msg = ee.Err.Error()
		}
	case errors.Is(err, docker.ErrNotUsable):
		code, msg = plan.CodeNotConfigured, "Error: "+msg
	default:
		msg = "Error: " + msg
	}
	if msg == "" {
		return code // already reported, as JSON or text
	}
	if asJSON, _ := root.PersistentFlags().GetBool("json"); asJSON {
		// Agents read stdout: an error is JSON there too.
		text := strings.TrimPrefix(msg, "Error: ")
		_ = json.NewEncoder(stdout).Encode(map[string]any{"ok": false, "code": code, "error": text})
		return code
	}
	fmt.Fprintln(stderr, msg)
	return code
}

// needDocker stops a command that drives containers with exit code 2
// when Docker is missing or its daemon does not answer, instead of
// letting each check or wait fail on its own.
func needDocker(ctx context.Context) error {
	if err := docker.Usable(ctx); err != nil {
		return &ExitError{Code: plan.CodeNotConfigured, Err: fmt.Errorf("Error: %v", err)}
	}
	return nil
}
