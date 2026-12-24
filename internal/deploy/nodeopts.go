package deploy

import (
	"fmt"
	"os"
	"strings"

	"github.com/zelmario/dblaunch/internal/node"
	"github.com/zelmario/dblaunch/internal/plan"
)

// exposeArgs publishes the ports a node's keywords ask for with expose=,
// as docker run -p does.
func exposeArgs(ports []string) []string {
	var args []string
	for _, p := range ports {
		args = append(args, "-p", p)
	}
	return args
}

// applyImageOptions applies the per-node options of a vendor image
// keyword to its container, as anydbver does:
//
//   - expose=PORT publishes a port (docker run -p).
//   - cpus=, cpuset= and memory= limit the container.
//   - args= appends arguments to the server command, split like a shell.
//   - entrypoint=FILE runs the file's contents with /bin/sh -c instead of
//     the image entrypoint. "$@" holds the command dbLaunch would give the
//     image, args= included, so a script that ends with
//     exec docker-entrypoint.sh "$@" starts the server as usual.
func applyImageOptions(sp *node.Spec, c *plan.Component) error {
	if p := c.Get("expose"); p != "" {
		sp.Args = append(sp.Args, exposeArgs([]string{p})...)
	}
	if v := c.Get("cpus"); v != "" {
		sp.CPUs = v
	}
	if v := c.Get("cpuset"); v != "" {
		sp.Args = append(sp.Args, "--cpuset-cpus="+v)
	}
	if v := c.Get("memory"); v != "" {
		sp.Memory = v
	}
	if a := c.Get("args"); a != "" {
		words, err := splitShell(a)
		if err != nil {
			return fmt.Errorf("%s: args=%s: %w", c.Keyword, a, err)
		}
		if len(sp.Cmd) > 0 && sp.Cmd[0] == "-c" {
			// dbLaunch's own sh -c script runs the server with "$@": the
			// word after the script is $0, the args follow.
			if len(sp.Cmd) == 2 {
				sp.Cmd = append(sp.Cmd, "dblaunch-entrypoint")
			}
		}
		sp.Cmd = append(sp.Cmd, words...)
	}
	if f := c.Get("entrypoint"); f != "" {
		for _, a := range sp.Args {
			if strings.HasPrefix(a, "--entrypoint") {
				return fmt.Errorf("%s: entrypoint= does not work on this node: it runs dbLaunch's own entrypoint (a replica copies its source first)", c.Keyword)
			}
		}
		script, err := os.ReadFile(f)
		if err != nil {
			return fmt.Errorf("%s: entrypoint: %w", c.Keyword, err)
		}
		sp.Args = append(sp.Args, "--entrypoint=/bin/sh")
		sp.Cmd = append([]string{"-c", string(script), "dblaunch-entrypoint"}, sp.Cmd...)
	}
	return nil
}

// splitShell splits s into words like a shell: blanks separate words,
// and single or double quotes keep blanks inside one word.
func splitShell(s string) ([]string, error) {
	var words []string
	var w strings.Builder
	inWord := false
	var quote rune
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				w.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == ' ' || r == '\t' || r == '\n':
			if inWord {
				words = append(words, w.String())
				w.Reset()
				inWord = false
			}
		default:
			w.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated %c quote", quote)
	}
	if inWord {
		words = append(words, w.String())
	}
	return words, nil
}
