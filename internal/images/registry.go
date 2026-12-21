package images

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
)

// Prebuilt images. Every image tag is a hash of its Dockerfile, so an image
// with the same tag built elsewhere is the image this host would build.
// Before building, dbLaunch pulls it from a registry where a nightly job
// publishes the common combinations, which turns a first deploy of minutes
// of package installs into one image download. Anything not published is
// built as before.
//
// DBLAUNCH_IMAGE_REGISTRY names the registry (default ghcr.io/zelmario);
// "off" turns pulling off.

// DefaultRegistry is where the nightly job publishes images.
const DefaultRegistry = "ghcr.io/zelmario"

// Registry returns the registry prebuilt images come from, or "".
func Registry() string {
	r := os.Getenv("DBLAUNCH_IMAGE_REGISTRY")
	switch r {
	case "":
		return DefaultRegistry
	case "off", "none":
		return ""
	}
	return strings.TrimSuffix(r, "/")
}

var (
	archOnce sync.Once
	arch     string
)

// serverArch returns the Docker server's architecture as amd64 or arm64.
// Images are published per architecture with it in the tag: one Dockerfile
// gives the same tag on both, and a single-arch image of the other kind
// would pull and then fail to run.
func serverArch(ctx context.Context) string {
	archOnce.Do(func() {
		out, err := exec.CommandContext(ctx, "docker", "info", "-f", "{{.Architecture}}").Output()
		if err != nil {
			return
		}
		switch strings.TrimSpace(string(out)) {
		case "x86_64", "amd64":
			arch = "amd64"
		case "aarch64", "arm64":
			arch = "arm64"
		}
	})
	return arch
}

// RemoteRef returns the registry reference of a local tag for this
// host's architecture: dblaunch/node:el8-abc becomes
// ghcr.io/zelmario/dblaunch/node:el8-abc-amd64. Empty when there is no
// registry or the architecture is unknown.
func RemoteRef(ctx context.Context, tag string) string {
	reg, a := Registry(), serverArch(ctx)
	if reg == "" || a == "" || !strings.HasPrefix(tag, "dblaunch/") {
		return ""
	}
	return reg + "/" + tag + "-" + a
}

// Have reports whether an image is here, pulling it from the registry
// when it is published.
func Have(ctx context.Context, tag string) bool { return Exists(ctx, tag) || pull(ctx, tag) }

// pull fetches a prebuilt image and gives it the local tag. A missing
// image answers in about a second, so trying costs little.
func pull(ctx context.Context, tag string) bool {
	ref := RemoteRef(ctx, tag)
	if ref == "" {
		return false
	}
	// Ask first: a missing image answers in a second, and a published one
	// gets a download line in the progress display.
	if exec.CommandContext(ctx, "docker", "manifest", "inspect", ref).Run() != nil {
		return false
	}
	engine.Report(ctx, "downloading the prebuilt image "+ref)
	cmd := exec.CommandContext(ctx, "docker", "pull", ref)
	lw := &lineWriter{fn: pullReporter(ctx)}
	cmd.Stdout, cmd.Stderr = lw, lw
	if cmd.Run() != nil {
		return false
	}
	if exec.CommandContext(ctx, "docker", "tag", ref, tag).Run() != nil {
		return false
	}
	// Drop the registry name; the image stays under the local tag.
	_ = exec.CommandContext(ctx, "docker", "rmi", ref).Run()
	return true
}

// Push publishes a local image under its registry reference.
func Push(ctx context.Context, tag string) (string, error) {
	ref := RemoteRef(ctx, tag)
	if ref == "" {
		return "", nil
	}
	if out, err := exec.CommandContext(ctx, "docker", "tag", tag, ref).CombinedOutput(); err != nil {
		return "", wrapOut(err, out)
	}
	defer exec.CommandContext(ctx, "docker", "rmi", ref).Run()
	// ghcr.io answers "denied" while two runners create the same package,
	// and "unknown blob" now and then: both pass on a retry.
	var err error
	for try := 0; try < 4; try++ {
		if try > 0 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(time.Duration(try*10) * time.Second):
			}
		}
		var out []byte
		if out, err = exec.CommandContext(ctx, "docker", "push", "-q", ref).CombinedOutput(); err == nil {
			return ref, nil
		}
		err = wrapOut(err, out)
	}
	return "", err
}

type outError struct {
	err error
	out string
}

func (e *outError) Error() string { return e.err.Error() + ": " + e.out }
func (e *outError) Unwrap() error { return e.err }

func wrapOut(err error, out []byte) error {
	return &outError{err, strings.TrimSpace(string(out))}
}
