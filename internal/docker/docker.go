// Package docker is a thin wrapper over the docker CLI, and the place
// where dbLaunch names and labels the objects it creates.
package docker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Labels on every object dbLaunch creates.
const (
	LabelUser      = "dblaunch.user"
	LabelNamespace = "dblaunch.namespace"
	LabelNode      = "dblaunch.node"
	LabelProvider  = "dblaunch.provider"
	LabelOS        = "dblaunch.os"
)

// DefaultNamespace is used when -n is not given.
const DefaultNamespace = "default"

var unsafe = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)

func clean(s string) string { return strings.ToLower(unsafe.ReplaceAllString(s, "-")) }

// Scope is one user's namespace on this host.
type Scope struct {
	User      string
	Namespace string
}

// NewScope returns the scope for a namespace (empty means the default).
func NewScope(user, namespace string) Scope {
	if namespace == "" {
		namespace = DefaultNamespace
	}
	return Scope{User: clean(user), Namespace: clean(namespace)}
}

// prefix names the namespace's containers as anydbver does: user-node0
// in the default namespace, ns-user-node0 in another.
func (s Scope) prefix() string {
	if s.Namespace == DefaultNamespace {
		return s.User
	}
	return s.Namespace + "-" + s.User
}

// Network is the namespace network name. anydbver's ends in -anydbver;
// this one never takes over an anydbver network of the same namespace.
func (s Scope) Network() string { return s.prefix() + "-dblaunch" }

// NameFree fails when a container that dbLaunch does not own holds name.
// Names follow anydbver's, so an anydbver environment of the same
// namespace can hold it; dbLaunch never removes what it did not create.
// The namespace's own containers are gone by then (namespace/clean).
func NameFree(ctx context.Context, name string) error {
	out, err := Run(ctx, "ps", "-a", "--filter", "name=^"+name+"$", "--format", `owner={{.Label "`+LabelUser+`"}}`)
	if err != nil || strings.TrimSpace(out) != "owner=" {
		return nil // free, or a dbLaunch node
	}
	return fmt.Errorf("container %s already exists and is not a dbLaunch node (an anydbver environment?): deploy with another namespace (-n), or remove it with the tool that created it", name)
}

// legacyNetwork is the network name of dbLaunch 0.3 and earlier.
func (s Scope) legacyNetwork() string { return "dbl-" + s.User + "-" + s.Namespace }

// Container is the container name of a node.
func (s Scope) Container(node string) string {
	return s.prefix() + "-" + clean(node)
}

// Labels returns the labels of a node container.
func (s Scope) Labels(node, provider, osName string) map[string]string {
	l := map[string]string{LabelUser: s.User, LabelNamespace: s.Namespace}
	if node != "" {
		l[LabelNode] = node
	}
	if provider != "" {
		l[LabelProvider] = provider
	}
	if osName != "" {
		l[LabelOS] = osName
	}
	return l
}

// ErrNotUsable means the docker CLI is missing or this user cannot use it.
var ErrNotUsable = errors.New("docker is not usable by this user")

// Run runs docker with args and returns its stdout.
func Run(ctx context.Context, args ...string) (string, error) {
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if strings.Contains(msg, "permission denied") || errors.Is(err, exec.ErrNotFound) ||
			strings.Contains(msg, "Cannot connect to the Docker daemon") || strings.Contains(msg, "Is the docker daemon running") {
			return "", fmt.Errorf("%w: %s", ErrNotUsable, msg)
		}
		return out.String(), fmt.Errorf("docker %s: %s", strings.Join(args, " "), msg)
	}
	return out.String(), nil
}

// Usable reports ErrNotUsable when the docker CLI is missing, this user
// may not use it, or no daemon answers.
func Usable(ctx context.Context) error {
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, "docker", "version", "--format", "{{.Server.Version}}")
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%w: %s", ErrNotUsable, msg)
	}
	return nil
}

// Interactive runs docker attached to this terminal and returns its exit code.
func Interactive(args ...string) (int, error) {
	cmd := exec.Command("docker", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

// Container is one dbLaunch container as listed by docker.
type Container struct {
	Name      string `json:"container"`
	Namespace string `json:"namespace"`
	Node      string `json:"node"`
	Provider  string `json:"provider,omitempty"`
	OS        string `json:"os,omitempty"`
	State     string `json:"state"`
	IP        string `json:"ip,omitempty"`
}

// List returns this user's containers, in one namespace or all ("").
func List(ctx context.Context, user, namespace string) ([]Container, error) {
	args := []string{"ps", "-a", "--filter", "label=" + LabelUser + "=" + clean(user)}
	if namespace != "" {
		args = append(args, "--filter", "label="+LabelNamespace+"="+clean(namespace))
	}
	args = append(args, "--format", `{{.Names}}|{{.Label "`+LabelNamespace+`"}}|{{.Label "`+LabelNode+
		`"}}|{{.Label "`+LabelProvider+`"}}|{{.Label "`+LabelOS+`"}}|{{.State}}`)
	out, err := Run(ctx, args...)
	if err != nil {
		return nil, err
	}
	var cs []Container
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(line, "|")
		if len(f) != 6 {
			continue
		}
		cs = append(cs, Container{Name: f[0], Namespace: f[1], Node: f[2], Provider: f[3], OS: f[4], State: f[5]})
	}
	sort.Slice(cs, func(i, j int) bool {
		if cs[i].Namespace != cs[j].Namespace {
			return cs[i].Namespace < cs[j].Namespace
		}
		return nodeLess(cs[i].Node, cs[j].Node)
	})
	return cs, nil
}

func nodeLess(a, b string) bool {
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}

// Destroy removes every container and the network of a namespace.
func Destroy(ctx context.Context, s Scope) error {
	out, err := Run(ctx, "ps", "-aq", "--filter", "label="+LabelUser+"="+s.User,
		"--filter", "label="+LabelNamespace+"="+s.Namespace)
	if err != nil {
		return err
	}
	if ids := strings.Fields(out); len(ids) > 0 {
		if clients := releaseNFS(ctx, ids); len(clients) > 0 {
			// NFS clients go first, while their servers still answer.
			if _, err := Run(ctx, append([]string{"rm", "-f", "-v"}, clients...)...); err != nil {
				return err
			}
			ids = without(ids, clients)
		}
		if len(ids) == 0 {
			// only NFS clients
		} else if _, err := Run(ctx, append([]string{"rm", "-f", "-v"}, ids...)...); err != nil {
			return err
		}
	}
	// Volumes the namespace's nodes share (<network>-*).
	for _, net := range []string{s.Network(), s.legacyNetwork()} {
		if vols, err := Run(ctx, "volume", "ls", "-q", "--filter", "name="+net+"-"); err == nil {
			if v := strings.Fields(vols); len(v) > 0 {
				_, _ = Run(ctx, append([]string{"volume", "rm", "-f"}, v...)...)
			}
		}
	}
	for _, name := range []string{s.Network(), s.legacyNetwork()} {
		nets, err := Run(ctx, "network", "ls", "-q", "--filter", "name=^"+name+"$")
		if err != nil {
			return err
		}
		if strings.TrimSpace(nets) != "" {
			// k3d cluster delete leaves its helper (k3d-<cluster>-tools,
			// without dbLaunch's labels) on the network, which then cannot
			// be removed. The network is dbLaunch's: its k3d leftovers go.
			if left, err := Run(ctx, "ps", "-aq", "--filter", "network="+name, "--filter", "label=app=k3d"); err == nil {
				if ids := strings.Fields(left); len(ids) > 0 {
					_, _ = Run(ctx, append([]string{"rm", "-f", "-v"}, ids...)...)
				}
			}
			if _, err := Run(ctx, "network", "rm", name); err != nil {
				return err
			}
		}
	}
	return nil
}

// releaseNFS unmounts NFS shares inside the containers about to be
// removed and returns the containers that had some. Removing an NFS server
// first would leave its clients' processes stuck in the kernel until the
// mount times out, and Docker cannot kill such a container.
func releaseNFS(ctx context.Context, ids []string) []string {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var mu sync.Mutex
	var clients []string
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			out, _ := Run(ctx, "exec", id, "sh", "-c",
				"if grep -qs ' nfs' /proc/mounts; then umount -a -f -l -t nfs,nfs4 2>/dev/null; echo nfs; fi")
			if strings.TrimSpace(out) == "nfs" {
				mu.Lock()
				clients = append(clients, id)
				mu.Unlock()
			}
		}(id)
	}
	wg.Wait()
	return clients
}

func without(all, drop []string) []string {
	d := map[string]bool{}
	for _, x := range drop {
		d[x] = true
	}
	var out []string
	for _, x := range all {
		if !d[x] {
			out = append(out, x)
		}
	}
	return out
}
