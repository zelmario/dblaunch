package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/zelmario/dblaunch/internal/deploy"
	"github.com/zelmario/dblaunch/internal/plan"
	"github.com/zelmario/dblaunch/internal/state"
)

func verifyCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "verify",
		Short: "Prove the namespace works: services, logins, replication",
		Long: `Run every check of the deployed namespace: systemd on each node, the
database client as root without a password, replication running and a
write reaching each replica, replica set membership. Exit code 4 when a
check fails.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := needDocker(cmd.Context()); err != nil {
				return err
			}
			ns, err := state.Load(dataDir(), g.scope())
			if errors.Is(err, state.ErrNone) {
				return exitf(plan.CodeError, "Error: nothing was deployed in namespace %s from this host", g.scope().Namespace)
			}
			if err != nil {
				return err
			}
			res := deploy.Verify(context.Background(), ns.Plan, g.scope())
			failed := 0
			for _, r := range res {
				if !r.OK {
					failed++
				}
			}
			if g.json {
				code := 0
				if failed > 0 {
					code = plan.CodeDeployFailed
				}
				_ = g.printJSON(map[string]any{"namespace": ns.Namespace, "ok": failed == 0, "code": code, "checks": res})
				if failed > 0 {
					// The document above reports the failure: one JSON document.
					return &ExitError{Code: code, Err: fmt.Errorf("")}
				}
			} else {
				tw := tabwriter.NewWriter(g.stdout, 0, 4, 2, ' ', 0)
				for _, r := range res {
					mark := "ok"
					if !r.OK {
						mark = "FAILED"
					}
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%.1fs\n", r.Node, r.Component, r.Check, mark, r.Duration.Seconds())
					if !r.OK {
						fmt.Fprintf(tw, "\t\t  %s\t\t\n", lastLine(r.Error))
					}
				}
				tw.Flush()
			}
			if failed > 0 {
				return exitf(plan.CodeDeployFailed, "Error: %d of %d checks failed", failed, len(res))
			}
			if !g.json {
				fmt.Fprintf(g.stdout, "All %d checks passed.\n", len(res))
			}
			return nil
		},
	}
}

// lastLine returns the last non-empty line, where the cause usually is.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
