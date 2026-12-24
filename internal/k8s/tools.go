// Package k8s deploys the Kubernetes side of dbLaunch: k3d clusters on
// the namespace network, cert-manager, MinIO and the database operators.
// It drives pinned k3d, kubectl and helm binaries that it downloads into
// its data directory on first use, checked against known SHA-256 sums.
package k8s

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// Pinned tool versions and their SHA-256 sums, per architecture.
const (
	K3dVersion = "v5.9.0"
	// K3sCgroupV1 is the k3s image for hosts on cgroup v1, where newer
	// kubelets refuse to start.
	K3sCgroupV1    = "v1.31.5-k3s1"
	KubectlVersion = "v1.38.0"
	HelmVersion    = "v3.22.2"
)

type tool struct {
	name string
	url  func(arch string) string
	sum  map[string]string
	// inTar is the path of the binary inside a .tar.gz download; empty for
	// a plain binary.
	inTar func(arch string) string
}

var tools = []tool{
	{
		name: "k3d",
		url: func(a string) string {
			return "https://github.com/k3d-io/k3d/releases/download/" + K3dVersion + "/k3d-linux-" + a
		},
		sum: map[string]string{
			"amd64": "06d8f25bc3a971c4eb29e0ff08429b180402db0f4dec838c9eac427e296800a0",
			"arm64": "03cde5cf23e6e8e67de5a039ecf26e5b85aca82fba3e5d13dadf904cd218a250",
		},
	},
	{
		name: "kubectl",
		url: func(a string) string {
			return "https://dl.k8s.io/release/" + KubectlVersion + "/bin/linux/" + a + "/kubectl"
		},
		sum: map[string]string{
			"amd64": "1926169e7cc6b4db41157ea544fb523ef2bf610602d2685839e5628fea9c6cdd",
			"arm64": "221b7e17e75568a6b65f8c73e8c2db5392784c0083328b83e9c80e603817eee0",
		},
	},
	{
		name: "helm",
		url: func(a string) string {
			return "https://get.helm.sh/helm-" + HelmVersion + "-linux-" + a + ".tar.gz"
		},
		sum: map[string]string{
			"amd64": "ceb5ab7ba9f8e973a79c23fe68b5932dbf4f943cb2de0679aaf54e68794a9ffd",
			"arm64": "1206981b10ab2ec836a94c9b9041712baf465d58bf89841d57366d4e04c80e7d",
		},
		inTar: func(a string) string { return "linux-" + a + "/helm" },
	},
}

// DataDir is dbLaunch's data directory (the same rules as the CLI's).
func DataDir() string {
	if d := os.Getenv("DBLAUNCH_HOME"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "dblaunch")
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return ".dblaunch"
	}
	return filepath.Join(h, ".local", "share", "dblaunch")
}

// BinDir holds the downloaded tools.
func BinDir() string { return filepath.Join(DataDir(), "bin") }

// Bin returns the path of a pinned tool. The file name carries the
// version, so a new pin downloads a new binary.
func Bin(name string) string {
	v := map[string]string{"k3d": K3dVersion, "kubectl": KubectlVersion, "helm": HelmVersion}[name]
	return filepath.Join(BinDir(), name+"-"+v)
}

var ensureMu sync.Mutex

// EnsureTools downloads the pinned tools that are missing.
func EnsureTools(ctx context.Context) error {
	ensureMu.Lock()
	defer ensureMu.Unlock()
	arch := runtime.GOARCH
	if err := os.MkdirAll(BinDir(), 0o755); err != nil {
		return err
	}
	for _, t := range tools {
		dst := Bin(t.name)
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		sum, ok := t.sum[arch]
		if !ok {
			return fmt.Errorf("%s: no pinned build for %s", t.name, arch)
		}
		if err := download(ctx, t, arch, sum, dst); err != nil {
			return fmt.Errorf("downloading %s: %w", t.name, err)
		}
	}
	// Stable names, so users find them: ~/.local/share/dblaunch/bin/kubectl.
	for _, t := range tools {
		link := filepath.Join(BinDir(), t.name)
		_ = os.Remove(link)
		_ = os.Symlink(filepath.Base(Bin(t.name)), link)
	}
	return nil
}

func download(ctx context.Context, t tool, arch, sum, dst string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.url(arch), nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", t.url(arch), resp.Status)
	}
	tmp, err := os.CreateTemp(BinDir(), "."+t.name+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), resp.Body); err != nil {
		tmp.Close()
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		tmp.Close()
		return fmt.Errorf("SHA-256 mismatch: got %s, want %s", got, sum)
	}
	if t.inTar == nil {
		if err := tmp.Close(); err != nil {
			return err
		}
		if err := os.Chmod(tmp.Name(), 0o755); err != nil {
			return err
		}
		return os.Rename(tmp.Name(), dst)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		tmp.Close()
		return err
	}
	defer tmp.Close()
	gz, err := gzip.NewReader(tmp)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	want := t.inTar(arch)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return fmt.Errorf("%s not found in the archive", want)
		}
		if err != nil {
			return err
		}
		if hdr.Name != want {
			continue
		}
		out, err := os.CreateTemp(BinDir(), "."+t.name+"-bin-*")
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, tr); err != nil {
			out.Close()
			os.Remove(out.Name())
			return err
		}
		out.Close()
		if err := os.Chmod(out.Name(), 0o755); err != nil {
			return err
		}
		return os.Rename(out.Name(), dst)
	}
}

// run runs a pinned tool and returns its combined output.
func run(ctx context.Context, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, Bin(name), args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		tail := strings.TrimSpace(string(out))
		if len(tail) > 2000 {
			tail = "..." + tail[len(tail)-2000:]
		}
		return string(out), fmt.Errorf("%s %s: %v\n%s", name, strings.Join(firstArgs(args, 4), " "), err, tail)
	}
	return string(out), nil
}

func firstArgs(a []string, n int) []string {
	if len(a) > n {
		return a[:n]
	}
	return a
}

// runIn runs a tool with stdin.
func runIn(ctx context.Context, env []string, stdin, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, Bin(name), args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		tail := strings.TrimSpace(string(out))
		if len(tail) > 2000 {
			tail = "..." + tail[len(tail)-2000:]
		}
		return string(out), fmt.Errorf("%s %s: %v\n%s", name, strings.Join(firstArgs(args, 4), " "), err, tail)
	}
	return string(out), nil
}
