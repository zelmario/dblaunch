package cli

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/plan"
)

// Finding is one result of doctor.
type Finding struct {
	Check  string `json:"check"`
	Status string `json:"status"` // ok, warn or fail
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

func doctorCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check this host: Docker, disk, kernel settings, network, catalogue and release",
		Long: `Check what deploys depend on before one fails half way: Docker access,
free disk where Docker keeps images, the kernel settings k3d and NFS need,
access to the vendor repositories and registries, the age of the version
catalogue, and whether a newer dblaunch exists. Each problem comes with the
command that fixes it. Exit code 2 when Docker is not usable, 1 when another
check fails.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			fs := runDoctor(cmd.Context())
			if g.json {
				if err := g.printJSON(fs); err != nil {
					return err
				}
			} else {
				printFindings(g, fs)
			}
			for _, f := range fs {
				if f.Status == "fail" && f.Check == "Docker" {
					return &ExitError{Code: plan.CodeNotConfigured, Err: fmt.Errorf("")}
				}
			}
			for _, f := range fs {
				if f.Status == "fail" {
					return &ExitError{Code: plan.CodeError, Err: fmt.Errorf("")}
				}
			}
			return nil
		},
	}
}

func printFindings(g *globals, fs []Finding) {
	w := 0
	for _, f := range fs {
		w = max(w, len(f.Check))
	}
	for _, f := range fs {
		fmt.Fprintf(g.stdout, "%-4s  %-*s  %s\n", f.Status, w, f.Check, f.Detail)
		if f.Fix != "" {
			fmt.Fprintf(g.stdout, "      %-*s  fix: %s\n", w, "", f.Fix)
		}
	}
}

func runDoctor(ctx context.Context) []Finding {
	if ctx == nil {
		ctx = context.Background()
	}
	var fs []Finding
	add := func(f Finding) { fs = append(fs, f) }

	info, err := dockerInfo(ctx)
	if err != nil {
		add(Finding{Check: "Docker", Status: "fail", Detail: oneLine(err.Error()),
			Fix: "start Docker, and add your user to the docker group: sudo usermod -aG docker $USER, then log in again"})
		// Without Docker the other host checks mean nothing; the network,
		// catalogue and release checks still help.
	} else {
		desktop := strings.Contains(info["os"], "Docker Desktop")
		add(Finding{Check: "Docker", Status: "ok",
			Detail: fmt.Sprintf("%s %s, cgroup v%s (%s driver), %s CPUs, %s memory", info["os"], info["version"], info["cgroup"], info["driver"], info["cpus"], gib(info["mem"]))})
		if info["cgroup"] == "1" {
			add(Finding{Check: "cgroup", Status: "warn", Detail: "cgroup v1: systemd nodes of newer OSes (el9, el10, noble) may not boot",
				Fix: "boot the host with cgroup v2 (systemd.unified_cgroup_hierarchy=1)"})
		}
		if desktop {
			add(Finding{Check: "Addresses", Status: "warn", Detail: "Docker Desktop: node addresses are not reachable from this host, only between nodes",
				Fix: "use dblaunch exec, or publish ports with expose= (pmm: port=)"})
		} else {
			add(diskFinding(info["root"]))
		}
		add(imagesFinding(ctx))
		if runtime.GOOS == "linux" && !desktop {
			fs = append(fs, kernelFindings()...)
		}
	}
	add(catalogFinding())
	add(releaseFinding(ctx))
	fs = append(fs, networkFindings(ctx)...)
	return fs
}

// dockerInfo returns the facts doctor reports, from one docker info call.
func dockerInfo(ctx context.Context) (map[string]string, error) {
	keys := []string{"os", "version", "cgroup", "driver", "cpus", "mem", "root"}
	out, err := docker.Run(ctx, "info", "-f",
		"{{.OperatingSystem}}|{{.ServerVersion}}|{{.CgroupVersion}}|{{.CgroupDriver}}|{{.NCPU}}|{{.MemTotal}}|{{.DockerRootDir}}")
	if err != nil {
		return nil, err
	}
	f := strings.Split(strings.TrimSpace(out), "|")
	if len(f) != len(keys) || f[1] == "" {
		return nil, fmt.Errorf("docker info: %s", strings.TrimSpace(out))
	}
	m := map[string]string{}
	for i, k := range keys {
		m[k] = f[i]
	}
	return m, nil
}

func gib(bytes string) string {
	n, err := strconv.ParseFloat(bytes, 64)
	if err != nil {
		return bytes
	}
	return fmt.Sprintf("%.0f GB", n/(1<<30))
}

// diskFinding checks the space where Docker keeps images. A first deploy
// of a new combination builds an image of 1 to 3 GB, and k3d clusters pull
// several GB of operator and database images.
func diskFinding(root string) Finding {
	free, ok := freeBytes(root)
	if !ok {
		return Finding{Check: "Disk", Status: "ok", Detail: "cannot read the free space of " + root + " (not readable by this user)"}
	}
	gb := float64(free) / (1 << 30)
	f := Finding{Check: "Disk", Status: "ok", Detail: fmt.Sprintf("%.0f GB free in %s", gb, root)}
	switch {
	case gb < 10:
		f.Status, f.Fix = "fail", "free space: dblaunch destroy --remove-cache, docker system prune"
	case gb < 30:
		f.Status, f.Fix = "warn", "a new combination needs up to 3 GB and a k3d cluster several GB: dblaunch destroy --remove-cache --dry-run shows what dbLaunch can free"
	}
	return f
}

func imagesFinding(ctx context.Context) Finding {
	out, err := docker.Run(ctx, "images", "--filter", "reference=dblaunch/*", "--format", "{{.Repository}}")
	if err != nil {
		return Finding{Check: "Image cache", Status: "warn", Detail: oneLine(err.Error())}
	}
	n := len(strings.Fields(out))
	return Finding{Check: "Image cache", Status: "ok",
		Detail: fmt.Sprintf("%d dbLaunch images; combinations built before deploy in seconds", n)}
}

// kernelFindings checks the host settings some keywords need.
func kernelFindings() []Finding {
	var fs []Finding
	read := func(p string) int {
		b, err := os.ReadFile(p)
		if err != nil {
			return -1
		}
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return n
	}
	// k3d runs k3s, whose nodes and pods share root's inotify instances; with
	// the common default of 128, k3s 1.35 agents exit at start. A k3d deploy
	// raises the limits itself (k8s.raiseInotify) when Docker lets it.
	inst, watches := read("/proc/sys/fs/inotify/max_user_instances"), read("/proc/sys/fs/inotify/max_user_watches")
	var raise []string
	if inst >= 0 && inst < 512 {
		raise = append(raise, "fs.inotify.max_user_instances=512")
	}
	if watches >= 0 && watches < 524288 {
		raise = append(raise, "fs.inotify.max_user_watches=524288")
	}
	if len(raise) > 0 {
		fs = append(fs, Finding{Check: "inotify", Status: "warn",
			Detail: fmt.Sprintf("max_user_instances %d, max_user_watches %d: k3d deploys raise them to 512 and 524288, as k3s nodes fail with \"too many open files\" below that", inst, watches),
			Fix:    "sudo sysctl " + strings.Join(raise, " ")})
	} else if inst >= 0 {
		fs = append(fs, Finding{Check: "inotify", Status: "ok", Detail: fmt.Sprintf("max_user_instances %d, max_user_watches %d", inst, watches)})
	}
	if _, err := os.Stat("/dev/kvm"); err == nil {
		fs = append(fs, Finding{Check: "KVM", Status: "ok", Detail: "/dev/kvm exists, Windows nodes (os:win2022) work"})
	} else {
		fs = append(fs, Finding{Check: "KVM", Status: "warn", Detail: "no /dev/kvm: Windows nodes (os:win2022) run as virtual machines and need it",
			Fix: "enable virtualization in the BIOS, or nested virtualization in a VM (only if you deploy os:win2022)"})
	}
	if _, err := os.Stat("/sys/module/nfsd"); err == nil {
		fs = append(fs, Finding{Check: "NFS", Status: "ok", Detail: "the nfsd module is loaded, nfs-server works"})
	} else {
		fs = append(fs, Finding{Check: "NFS", Status: "warn", Detail: "the nfsd module is not loaded: nfs-server needs it",
			Fix: "sudo modprobe nfsd (only if you deploy nfs-server)"})
	}
	return fs
}

func catalogFinding() Finding {
	cat, err := loadCatalog()
	if err != nil {
		return Finding{Check: "Catalogue", Status: "fail", Detail: oneLine(err.Error()), Fix: "dblaunch update"}
	}
	age := time.Since(cat.Generated)
	f := Finding{Check: "Catalogue", Status: "ok",
		Detail: fmt.Sprintf("generated %s, %d days ago", cat.Generated.Format("2006-01-02"), int(age.Hours()/24))}
	if age > 7*24*time.Hour {
		f.Status, f.Fix = "warn", "dblaunch update (releases from the last days are missing)"
	}
	return f
}

func releaseFinding(ctx context.Context) Finding {
	tag, url, err := latestRelease(ctx)
	if err != nil {
		return Finding{Check: "Release", Status: "warn", Detail: "cannot read the latest release: " + oneLine(err.Error())}
	}
	if Version == "dev" {
		return Finding{Check: "Release", Status: "ok", Detail: "development build; the latest release is " + tag}
	}
	if newerVersion(tag, Version) {
		return Finding{Check: "Release", Status: "warn", Detail: fmt.Sprintf("dblaunch %s is available, this is %s", strings.TrimPrefix(tag, "v"), strings.TrimPrefix(Version, "v")),
			Fix: "dblaunch update  (" + url + ")"}
	}
	return Finding{Check: "Release", Status: "ok", Detail: "dblaunch " + strings.TrimPrefix(Version, "v") + " is the latest release"}
}

// networkFindings checks the hosts deploys download from. Any HTTP answer
// counts: a registry answers 401 to an anonymous request.
func networkFindings(ctx context.Context) []Finding {
	targets := []struct{ name, url string }{
		{"Percona repositories", "https://repo.percona.com/"},
		{"PGDG repositories", "https://download.postgresql.org/pub/repos/"},
		{"Docker Hub", "https://registry-1.docker.io/v2/"},
		{"GitHub", "https://github.com/"},
	}
	fs := make([]Finding, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func(i int, name, url string) {
			defer wg.Done()
			c, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			t0 := time.Now()
			req, _ := http.NewRequestWithContext(c, http.MethodHead, url, nil)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				fs[i] = Finding{Check: name, Status: "warn", Detail: "unreachable: " + oneLine(err.Error()),
					Fix: "check the proxy and DNS settings: deploys that need it will fail"}
				return
			}
			resp.Body.Close()
			fs[i] = Finding{Check: name, Status: "ok", Detail: fmt.Sprintf("%s answers in %d ms", hostOf(url), time.Since(t0).Milliseconds())}
		}(i, t.name, t.url)
	}
	wg.Wait()
	return fs
}

func hostOf(url string) string {
	s := strings.TrimPrefix(url, "https://")
	h, _, _ := strings.Cut(s, "/")
	return h
}

func oneLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}
