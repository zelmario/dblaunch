package images

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/zelmario/dblaunch/internal/engine"
)

// Exists reports whether an image tag is present locally.
func Exists(ctx context.Context, tag string) bool {
	return exec.CommandContext(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", tag).Run() == nil
}

// Build builds a Dockerfile (with no build context) into tag, unless the
// tag already exists. Output goes to log when it is not nil.
func Build(ctx context.Context, tag, dockerfile string, log *bytes.Buffer) error {
	if Exists(ctx, tag) || pull(ctx, tag) {
		return nil
	}
	// The source label links images published to ghcr.io to the repository.
	cmd := exec.CommandContext(ctx, "docker", "build", "--progress=plain", "-t", tag,
		"--label", "org.opencontainers.image.source=https://github.com/zelmario/dblaunch", "-")
	cmd.Env = append(os.Environ(), "DOCKER_BUILDKIT=1")
	cmd.Stdin = strings.NewReader(dockerfile)
	var out bytes.Buffer
	lw := &lineWriter{fn: buildReporter(ctx)}
	w := io.MultiWriter(&out, lw)
	cmd.Stdout, cmd.Stderr = w, w
	engine.Report(ctx, "building the image")
	err := cmd.Run()
	if log != nil {
		log.Write(out.Bytes())
	}
	if err != nil {
		tail := out.String()
		if len(tail) > 4000 {
			tail = tail[len(tail)-4000:]
		}
		return fmt.Errorf("building %s: %w\n%s", tag, err, tail)
	}
	return nil
}
