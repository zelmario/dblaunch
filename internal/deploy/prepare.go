package deploy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/node"
	"github.com/zelmario/dblaunch/internal/recipes"
)

// preparedTag names the prepared image of a vendor image and settings.
func preparedTag(keyword, ref string, p *recipes.Prepare) string {
	h := sha256.New()
	fmt.Fprintf(h, "v1\n%s\n%s\n%s\n%s\n%s\n%s\n%s\n", ref, p.Dir, p.Owner,
		strings.Join(p.Env, "\x00"), strings.Join(p.Cmd, "\x00"), p.Ready, p.Clean)
	tag := ref
	if i := strings.LastIndex(ref, ":"); i >= 0 && !strings.Contains(ref[i:], "/") {
		tag = ref[i+1:]
	} else {
		tag = "latest"
	}
	return "dblaunch/fast-" + keyword + ":" + clean(tag) + "-" + hex.EncodeToString(h.Sum(nil))[:12]
}

func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-' {
			return r
		}
		return '-'
	}, s)
}

// prepareImage makes the prepared image: it adds the data directory to
// the vendor image, runs the entrypoint once so it initializes it, waits
// until the server is ready, stops it cleanly and commits the container.
func prepareImage(ctx context.Context, ref, tag string, p *recipes.Prepare) error {
	if images.Exists(ctx, tag) {
		return nil
	}
	user, err := docker.Run(ctx, "image", "inspect", "-f", "{{.Config.User}}", ref)
	if err != nil {
		return err
	}
	user = strings.TrimSpace(user)
	df := fmt.Sprintf("FROM %s\nUSER root\nRUN mkdir -p %s && chown %s %s\n", ref, p.Dir, p.Owner, p.Dir)
	if user != "" {
		df += "USER " + user + "\n"
	}
	base := tag + "-base"
	if err := images.Build(ctx, base, df, nil); err != nil {
		return err
	}
	name := "dbl-prepare-" + strings.NewReplacer("/", "-", ":", "-").Replace(strings.TrimPrefix(tag, "dblaunch/"))
	_, _ = docker.Run(ctx, "rm", "-f", "-v", name)
	args := []string{"run", "-d", "--name", name, "--label", docker.LabelUser + "=dblaunch-prepare"}
	for _, e := range p.Env {
		args = append(args, "-e", e)
	}
	args = append(append(args, base), p.Cmd...)
	if _, err := docker.Run(ctx, args...); err != nil {
		return err
	}
	defer docker.Run(context.Background(), "rm", "-f", "-v", name)
	deadline := time.Now().Add(10 * time.Minute)
	for {
		if _, err := node.Exec(ctx, name, p.Ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			logs, _ := docker.Run(ctx, "logs", "--tail", "20", name)
			return fmt.Errorf("preparing %s: not ready after 10 minutes\n%s", ref, logs)
		}
		state, _ := docker.Run(ctx, "inspect", "-f", "{{.State.Running}}", name)
		if strings.TrimSpace(state) != "true" {
			logs, _ := docker.Run(ctx, "logs", "--tail", "20", name)
			return fmt.Errorf("preparing %s: the container stopped\n%s", ref, logs)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if p.Clean != "" {
		if _, err := node.Exec(ctx, name, p.Clean); err != nil {
			return err
		}
	}
	if _, err := docker.Run(ctx, "stop", "-t", "120", name); err != nil {
		return err
	}
	if _, err := docker.Run(ctx, "commit", name, tag); err != nil {
		return err
	}
	_, _ = docker.Run(ctx, "rm", "-f", "-v", name)
	_, _ = docker.Run(ctx, "rmi", base) // the committed image keeps its layers
	return nil
}
