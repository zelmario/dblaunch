package images

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/zelmario/dblaunch/internal/engine"
)

// A first image build installs packages for a minute or more. These turn
// the build and pull output into one short line for the progress display:
// which build step runs, and the last thing the package manager said
// ("(12/58): percona-server-mongodb-server-8.0.40-17.el9.x86_64.rpm 41 MB/s").

// lineWriter calls fn with every complete line written to it.
type lineWriter struct {
	mu  sync.Mutex
	buf []byte
	fn  func(string)
}

func (w *lineWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, b...)
	for {
		i := strings.IndexAny(string(w.buf), "\r\n")
		if i < 0 {
			break
		}
		if line := strings.TrimSpace(string(w.buf[:i])); line != "" {
			w.fn(line)
		}
		w.buf = w.buf[i+1:]
	}
	return len(b), nil
}

var (
	// "#7 12.34 text": a BuildKit plain progress line with its time.
	bkLine = regexp.MustCompile(`^#\d+ (?:\d+\.\d+ )?(.*)$`)
	// "#7 [3/5] RUN ...": a Dockerfile step starts.
	bkStep = regexp.MustCompile(`^#\d+ \[(?:[^\]]* )?(\d+/\d+)\] (.*)$`)
	spaces = regexp.MustCompile(`\s+`)
)

// buildReporter returns the line handler of an image build.
func buildReporter(ctx context.Context) func(string) {
	step := ""
	return func(line string) {
		if m := bkStep.FindStringSubmatch(line); m != nil {
			step = "step " + m[1]
			engine.Report(ctx, "building the image, "+step+": "+stepName(m[2]))
			return
		}
		m := bkLine.FindStringSubmatch(line)
		if m == nil || step == "" {
			return
		}
		text := strings.TrimSpace(spaces.ReplaceAllString(m[1], " "))
		if skipBuildLine(text) {
			return
		}
		switch text {
		case "Downloading Packages:":
			// dnf prints nothing more until a package is complete.
			text = "downloading packages from the vendor repository (each one is listed when complete)"
		case "Running transaction":
			text = "installing the packages"
		}
		engine.Report(ctx, "building the image, "+step+": "+text)
	}
}

// stepName shortens a Dockerfile instruction: package installs say what
// they install.
func stepName(s string) string {
	s = strings.TrimPrefix(s, "RUN ")
	switch {
	case strings.HasPrefix(s, "FROM "):
		return "starting from the base image"
	case strings.Contains(s, "dnf ") || strings.Contains(s, "yum "):
		return "installing packages with dnf"
	case strings.Contains(s, "apt-get "):
		return "installing packages with apt"
	}
	return s
}

func skipBuildLine(s string) bool {
	switch {
	case s == "DONE" || strings.HasPrefix(s, "DONE "), strings.HasPrefix(s, "CACHED"),
		strings.HasPrefix(s, "sha256:"), strings.HasPrefix(s, "writing image"),
		strings.HasPrefix(s, "naming to"), strings.HasPrefix(s, "exporting"),
		strings.HasPrefix(s, "transferring"), strings.HasPrefix(s, "[internal]"):
		return true
	}
	return false
}

// pullReporter counts the layers of a docker pull.
func pullReporter(ctx context.Context) func(string) {
	total, done := map[string]bool{}, map[string]bool{}
	return func(line string) {
		id, what, ok := strings.Cut(line, ": ")
		if !ok || strings.Contains(id, " ") {
			return
		}
		switch what {
		case "Pulling fs layer", "Waiting", "Already exists":
			total[id] = true
			if what == "Already exists" {
				done[id] = true
			}
		case "Pull complete":
			total[id], done[id] = true, true
		default:
			return
		}
		engine.Report(ctx, "downloading the prebuilt image, "+strconv.Itoa(len(done))+" of "+strconv.Itoa(len(total))+" layers")
	}
}
