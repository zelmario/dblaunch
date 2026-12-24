package cli

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zelmario/dblaunch/internal/deploy"
	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/plan"
)

func imagesCmd(g *globals) *cobra.Command {
	c := &cobra.Command{
		Use:   "images",
		Short: "Build or publish the node images of a deploy, without deploying",
		// images ps:8.4 printed help and exited 0: say what was meant.
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return exitf(plan.CodeError, "Error: unknown images command %q: did you mean dblaunch images build %s?", args[0], strings.Join(args, " "))
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	var push bool
	build := &cobra.Command{
		Use:   "build <deploy arguments>",
		Short: "Build the OS node images a deploy needs, without creating containers",
		Long: `Build every OS node image the deploy arguments need, as deploy would, and
create no container. Run it before a session so the deploys during it take
seconds. Images published to the prebuilt registry are pulled instead of
built (DBLAUNCH_IMAGE_REGISTRY, default ` + images.DefaultRegistry + `; off to disable).
--push publishes the images to that registry, as the nightly job does.`,
		Example: "  dblaunch images build ps:8.4 node1 ps:8.4,master=node0",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := buildPlan(g, args, false, false)
			if err != nil {
				return err
			}
			full, err := deploy.Build(p, deploy.Options{Scope: g.scope()})
			if err != nil {
				return exitf(plan.CodeUnknownOption, "Error: %v", err)
			}
			sub, tags := imageSteps(full)
			if len(tags) == 0 {
				fmt.Fprintln(g.stdout, "No OS node images: every node runs from a vendor image or on k3d.")
				return nil
			}
			var events func(engine.Event)
			if !g.json {
				prog := newProgress(g.stdout, g.verbose)
				defer prog.Close()
				events = prog.Event
			}
			if _, err := sub.Run(context.Background(), 0, events); err != nil {
				return exitf(plan.CodeDeployFailed, "Error: %v", err)
			}
			var pushed []string
			if push {
				for _, t := range tags {
					if !images.Exists(context.Background(), t) {
						continue // a base or stage that prebuilt images made unnecessary
					}
					ref, err := images.Push(context.Background(), t)
					if err != nil {
						return exitf(plan.CodeBackend, "Error: pushing %s: %v", t, err)
					}
					if ref != "" {
						pushed = append(pushed, ref)
					}
				}
			}
			if g.json {
				return g.printJSON(map[string]any{"images": tags, "pushed": pushed})
			}
			for _, r := range pushed {
				fmt.Fprintln(g.stdout, "pushed", r)
			}
			fmt.Fprintf(g.stdout, "%d images ready.\n", len(tags))
			return nil
		},
	}
	build.Flags().BoolVar(&push, "push", false, "publish the images to the prebuilt registry")
	c.AddCommand(build)
	return c
}

// imageSteps returns the image build steps of a deploy graph as a graph of
// their own, and the image tags they produce.
func imageSteps(full *engine.Graph) (*engine.Graph, []string) {
	sub := engine.NewGraph()
	var tags []string
	keep := map[string]bool{}
	full.Each(func(s *engine.Step) {
		if strings.HasPrefix(s.ID, "image/dblaunch/") {
			keep[s.ID] = true
		}
	})
	full.Each(func(s *engine.Step) {
		if !keep[s.ID] {
			return
		}
		st := *s
		st.Deps = nil
		for _, d := range s.Deps {
			if keep[d] {
				st.Deps = append(st.Deps, d)
			}
		}
		sub.Add(st)
		tags = append(tags, strings.TrimPrefix(s.ID, "image/"))
	})
	sort.Strings(tags)
	return sub, tags
}
