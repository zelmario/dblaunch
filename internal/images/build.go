package images

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"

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
	// A download from a vendor mirror can hang: once on the test box,
	// dnf stalled on the last package of 71 for the whole 30 minute
	// limit, and the same file took 6 s right after. A build that prints
	// nothing for 10 minutes is stopped and started again, twice at most.
	var err error
	for try := 1; try <= 3; try++ {
		var stalled bool
		stalled, err = buildOnce(ctx, tag, dockerfile, log, stallLimit)
		if err == nil || !stalled || ctx.Err() != nil {
			break
		}
		engine.Report(ctx, fmt.Sprintf("the build printed nothing for %s, starting it again", stallLimit))
	}
	return err
}

// stallLimit is how long a build may print nothing before it is restarted.
var stallLimit = 10 * time.Minute

func buildOnce(ctx context.Context, tag, dockerfile string, log *bytes.Buffer, stall time.Duration) (bool, error) {
	bctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The source label links images published to ghcr.io to the repository.
	cmd := exec.CommandContext(bctx, "docker", "build", "--progress=plain", "-t", tag,
		"--label", "org.opencontainers.image.source=https://github.com/zelmario/dblaunch", "-")
	cmd.Env = append(os.Environ(), "DOCKER_BUILDKIT=1")
	cmd.Stdin = strings.NewReader(dockerfile)
	// After a stop, do not wait for a child that still holds the output.
	cmd.WaitDelay = 5 * time.Second
	var out bytes.Buffer
	var last atomic.Int64
	last.Store(time.Now().UnixNano())
	report := buildReporter(ctx)
	lw := &lineWriter{fn: func(line string) { last.Store(time.Now().UnixNano()); report(line) }}
	w := io.MultiWriter(&out, lw)
	cmd.Stdout, cmd.Stderr = w, w
	engine.Report(ctx, "building the image")
	var stalled atomic.Bool
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(stall / 60)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if time.Since(time.Unix(0, last.Load())) > stall {
					stalled.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	err := cmd.Run()
	close(done)
	if log != nil {
		log.Write(out.Bytes())
	}
	if err != nil {
		tail := out.String()
		if len(tail) > 4000 {
			tail = tail[len(tail)-4000:]
		}
		if stalled.Load() {
			return true, fmt.Errorf("building %s: no output for %s, stopped\n%s", tag, stall, tail)
		}
		return false, fmt.Errorf("building %s: %w\n%s", tag, err, tail)
	}
	return false, nil
}
