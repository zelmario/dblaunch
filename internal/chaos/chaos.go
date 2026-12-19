// Package chaos injects network and process faults into the nodes of a
// namespace: netem links between pairs of nodes, partitions, pauses and
// kills. Shaping runs in a helper container that shares a node's network
// namespace with NET_ADMIN, so nothing is installed in the nodes.
package chaos

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	mrand "math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zelmario/dblaunch/internal/docker"
)

// ToolsImage is the helper image: Alpine with iproute2, tc and ping,
// built once on the host.
const ToolsImage = "dblaunch/chaos-tools:1"

const toolsDockerfile = "FROM alpine:3.20\nRUN apk add --no-cache iproute2 iproute2-tc iputils-ping\n"

// LabelHelper marks helper containers.
const LabelHelper = "dblaunch.chaos"

// maxPeers is what one prio qdisc can shape: 16 bands, one kept for the
// rest of the traffic.
const maxPeers = 15

// Link is the shaping between two nodes, applied on both sides.
type Link struct {
	A      string `json:"a"`
	B      string `json:"b"`
	Params Params `json:"params"`
}

// State is what chaos keeps between commands for one namespace.
type State struct {
	Links []Link `json:"links"`
	// The dead-man that clears everything when the TTL expires. A new
	// command replaces it, so the latest TTL wins for the whole set.
	Token   string    `json:"token,omitempty"`
	PID     int       `json:"pid,omitempty"`
	Expires time.Time `json:"expires,omitempty"`
}

// Chaos acts on one namespace.
type Chaos struct {
	Scope   docker.Scope
	DataDir string
	mu      sync.Mutex
	rnd     *mrand.Rand
}

// New returns a Chaos for a namespace, keeping state under dataDir.
func New(s docker.Scope, dataDir string) *Chaos {
	return &Chaos{Scope: s, DataDir: dataDir, rnd: mrand.New(mrand.NewSource(time.Now().UnixNano()))}
}

func (c *Chaos) statePath() string {
	return filepath.Join(c.DataDir, "chaos", c.Scope.User+"-"+c.Scope.Namespace+".json")
}

// Load reads the state; a missing file is an empty state.
func (c *Chaos) Load() (State, error) {
	var st State
	b, err := os.ReadFile(c.statePath())
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	return st, json.Unmarshal(b, &st)
}

func (c *Chaos) save(st State) error {
	if err := os.MkdirAll(filepath.Dir(c.statePath()), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(st, "", "  ")
	return os.WriteFile(c.statePath(), b, 0o644)
}

// Node is one node of the namespace as chaos sees it.
type Node struct {
	Name      string `json:"node"`
	Container string `json:"container"`
	IP        string `json:"ip"`
	State     string `json:"state"`
	Shaping   string `json:"shaping"` // active, none or unreachable
	Qdisc     string `json:"qdisc,omitempty"`
	Filter    string `json:"filter,omitempty"`
}

// Nodes lists the nodes of the namespace, without helpers.
func (c *Chaos) Nodes(ctx context.Context) ([]Node, error) {
	cs, err := docker.List(ctx, c.Scope.User, c.Scope.Namespace)
	if err != nil {
		return nil, err
	}
	var ns []Node
	for _, x := range cs {
		if x.Node == "" || x.Provider == "chaos" {
			continue
		}
		n := Node{Name: x.Node, Container: x.Name, State: x.State}
		ip, _ := docker.Run(ctx, "inspect", "-f", `{{with index .NetworkSettings.Networks "`+c.Scope.Network()+`"}}{{.IPAddress}}{{end}}`, x.Name)
		// A stopped container has no address (docker prints "invalid IP").
		if a := strings.TrimSpace(ip); net.ParseIP(a) != nil {
			n.IP = a
		}
		ns = append(ns, n)
	}
	return ns, nil
}

func (c *Chaos) node(ctx context.Context, name string) (Node, error) {
	ns, err := c.Nodes(ctx)
	if err != nil {
		return Node{}, err
	}
	for _, n := range ns {
		if n.Name == name {
			return n, nil
		}
	}
	return Node{}, fmt.Errorf("no node %s in namespace %s", name, c.Scope.Namespace)
}

func (c *Chaos) helperName(node string) string { return c.Scope.Container(node) + "-chaos" }

// ensureTools builds the helper image once.
func ensureTools(ctx context.Context) error {
	if _, err := docker.Run(ctx, "image", "inspect", ToolsImage); err == nil {
		return nil
	}
	cmd := exec.CommandContext(ctx, "docker", "build", "-q", "-t", ToolsImage, "-")
	cmd.Stdin = strings.NewReader(toolsDockerfile)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("build %s: %v: %s", ToolsImage, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ensureHelper starts the node's helper if it does not run.
func (c *Chaos) ensureHelper(ctx context.Context, node string) error {
	h := c.helperName(node)
	if out, err := docker.Run(ctx, "inspect", "-f", "{{.State.Running}}", h); err == nil && strings.TrimSpace(out) == "true" {
		return nil
	}
	if err := ensureTools(ctx); err != nil {
		return err
	}
	_, _ = docker.Run(ctx, "rm", "-f", h)
	args := []string{"run", "-d", "--name", h, "--net", "container:" + c.Scope.Container(node), "--cap-add", "NET_ADMIN", "--cap-add", "NET_RAW"}
	for k, v := range c.Scope.Labels(node+"-chaos", "chaos", "") {
		args = append(args, "--label", k+"="+v)
	}
	args = append(args, "--label", LabelHelper+"=helper", "--entrypoint", "sh", ToolsImage, "-c", "trap 'exit 0' TERM; while :; do sleep 3600 & wait $!; done")
	_, err := docker.Run(ctx, args...)
	return err
}

func (c *Chaos) helperRunning(ctx context.Context, node string) bool {
	out, err := docker.Run(ctx, "inspect", "-f", "{{.State.Running}}", c.helperName(node))
	return err == nil && strings.TrimSpace(out) == "true"
}

func (c *Chaos) helperExec(ctx context.Context, node, script string) (string, error) {
	return docker.Run(ctx, "exec", c.helperName(node), "sh", "-c", script)
}

func (c *Chaos) dropHelper(ctx context.Context, node string) {
	_, _ = docker.Run(ctx, "rm", "-f", c.helperName(node))
}

// pairKey names a link whatever the order of its nodes.
func pairKey(a, b string) string {
	if b < a {
		a, b = b, a
	}
	return a + "|" + b
}

// SetLink adds or replaces the link between a and b, and applies it.
func (c *Chaos) SetLink(ctx context.Context, a, b string, p Params, ttl time.Duration) error {
	if a == b {
		return fmt.Errorf("a link needs two different nodes")
	}
	for _, n := range []string{a, b} {
		if _, err := c.node(ctx, n); err != nil {
			return err
		}
	}
	return c.update(ctx, ttl, true, func(st *State) {
		k := pairKey(a, b)
		out := st.Links[:0]
		for _, l := range st.Links {
			if pairKey(l.A, l.B) != k {
				out = append(out, l)
			}
		}
		st.Links = append(out, Link{A: a, B: b, Params: p})
	})
}

// RemoveLink removes the link between a and b.
func (c *Chaos) RemoveLink(ctx context.Context, a, b string) error {
	return c.update(ctx, 0, false, func(st *State) {
		k := pairKey(a, b)
		out := st.Links[:0]
		for _, l := range st.Links {
			if pairKey(l.A, l.B) != k {
				out = append(out, l)
			}
		}
		st.Links = out
	})
}

// update changes the links and applies the result on every node. With
// rearm, the previous dead-man is replaced by one for ttl (none if 0), so
// the whole link set expires with the latest command's TTL.
func (c *Chaos) update(ctx context.Context, ttl time.Duration, rearm bool, f func(*State)) error {
	c.mu.Lock()
	st, err := c.Load()
	if err != nil {
		c.mu.Unlock()
		return err
	}
	f(&st)
	if rearm {
		c.disarm(&st)
	}
	if rearm && ttl > 0 {
		if err := c.arm(&st, ttl); err != nil {
			c.mu.Unlock()
			return err
		}
	}
	if err := c.save(st); err != nil {
		c.mu.Unlock()
		return err
	}
	c.mu.Unlock()
	return c.Reconcile(ctx)
}

// Reconcile rebuilds the shaping of every node from the state, in
// parallel. Ranges are drawn again.
func (c *Chaos) Reconcile(ctx context.Context) error {
	st, err := c.Load()
	if err != nil {
		return err
	}
	nodes, err := c.Nodes(ctx)
	if err != nil {
		return err
	}
	ip := map[string]string{}
	for _, n := range nodes {
		ip[n.Name] = n.IP
	}
	type peer struct {
		ip     string
		params Params
	}
	peers := map[string][]peer{}
	for _, l := range st.Links {
		if ip[l.A] == "" || ip[l.B] == "" {
			continue // a stopped node has no address; start re-applies
		}
		peers[l.A] = append(peers[l.A], peer{ip[l.B], l.Params})
		peers[l.B] = append(peers[l.B], peer{ip[l.A], l.Params})
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []string
	for _, n := range nodes {
		n := n
		if n.State != "running" && n.State != "paused" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			ps := peers[n.Name]
			var err error
			if len(ps) == 0 {
				if c.helperRunning(ctx, n.Name) {
					_, _ = c.helperExec(ctx, n.Name, "tc qdisc del dev eth0 root 2>/dev/null; true")
					c.dropHelper(ctx, n.Name)
				}
				return
			}
			if len(ps) > maxPeers {
				err = fmt.Errorf("%s: at most %d shaped peers per node", n.Name, maxPeers)
			} else if err = c.ensureHelper(ctx, n.Name); err == nil {
				var b strings.Builder
				fmt.Fprintf(&b, "dev=$(ip -o route get %s | sed -n 's/.* dev \\([^ ]*\\).*/\\1/p'); [ -n \"$dev\" ] || dev=eth0\n", ps[0].ip)
				b.WriteString("tc qdisc del dev $dev root 2>/dev/null; set -e\n")
				bands := len(ps) + 1
				prio := strings.TrimSpace(strings.Repeat(strconv.Itoa(bands-1)+" ", 16))
				fmt.Fprintf(&b, "tc qdisc add dev $dev root handle 1: prio bands %d priomap %s\n", bands, prio)
				for i, p := range ps {
					c.mu.Lock()
					netem := p.params.Netem(c.rnd)
					c.mu.Unlock()
					fmt.Fprintf(&b, "tc qdisc add dev $dev parent 1:%d handle %d: netem %s\n", i+1, 10+i, netem)
					fmt.Fprintf(&b, "tc filter add dev $dev parent 1: protocol ip prio 1 u32 match ip dst %s/32 flowid 1:%d\n", p.ip, i+1)
				}
				_, err = c.helperExec(ctx, n.Name, b.String())
			}
			if err != nil {
				mu.Lock()
				errs = append(errs, n.Name+": "+err.Error())
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(errs) > 0 {
		sort.Strings(errs)
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// Clear removes every link, the shaping, the helpers and the dead-man.
func (c *Chaos) Clear(ctx context.Context) error {
	c.mu.Lock()
	st, _ := c.Load()
	c.disarm(&st)
	_ = os.Remove(c.statePath())
	c.mu.Unlock()
	out, err := docker.Run(ctx, "ps", "-a", "-q", "--filter", "label="+LabelHelper+"=helper",
		"--filter", "label="+docker.LabelUser+"="+c.Scope.User, "--filter", "label="+docker.LabelNamespace+"="+c.Scope.Namespace)
	if err != nil {
		return err
	}
	ids := strings.Fields(out)
	var wg sync.WaitGroup
	for _, id := range ids {
		id := id
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = docker.Run(ctx, "exec", id, "sh", "-c", "tc qdisc del dev eth0 root 2>/dev/null; true")
		}()
	}
	wg.Wait()
	if len(ids) > 0 {
		_, err = docker.Run(ctx, append([]string{"rm", "-f"}, ids...)...)
	}
	return err
}

// Release is for destroy: it unpauses paused nodes, so they can be
// removed, and clears everything chaos holds for the namespace.
func Release(ctx context.Context, s docker.Scope, dataDir string) error {
	c := New(s, dataDir)
	if nodes, err := c.Nodes(ctx); err == nil {
		for _, n := range nodes {
			if n.State == "paused" {
				_, _ = docker.Run(ctx, "unpause", n.Container)
			}
		}
	}
	return c.Clear(ctx)
}

// Action runs pause, unpause, kill, start or stop on a node. A killed or
// stopped node loses its helper, and start applies its links again.
func (c *Chaos) Action(ctx context.Context, action, node string) error {
	n, err := c.node(ctx, node)
	if err != nil {
		return err
	}
	switch action {
	case "pause", "unpause":
		_, err = docker.Run(ctx, action, n.Container)
		return err
	case "kill", "stop":
		c.dropHelper(ctx, node)
		_, err = docker.Run(ctx, action, n.Container)
		return err
	case "start":
		if _, err = docker.Run(ctx, "start", n.Container); err != nil {
			return err
		}
		return c.Reconcile(ctx)
	}
	return fmt.Errorf("unknown action %q: want pause, unpause, kill or start", action)
}

// Measurement is the result of a ping from one node to another.
type Measurement struct {
	From        string  `json:"from"`
	To          string  `json:"to"`
	RTTms       float64 `json:"rtt_ms"`
	OneWayms    float64 `json:"one_way_ms"`
	LossPercent float64 `json:"loss_percent"`
	Reachable   bool    `json:"reachable"`
}

func (m Measurement) String() string {
	if !m.Reachable {
		return "unreachable (100% packet loss)"
	}
	s := fmt.Sprintf("RTT %.1fms (one-way ~%.1fms)", m.RTTms, m.OneWayms)
	if m.LossPercent > 0 {
		s += fmt.Sprintf(", %.0f%% loss", m.LossPercent)
	}
	return s
}

// Measure pings b from a's network namespace, through a's helper.
func (c *Chaos) Measure(ctx context.Context, a, b string) (Measurement, error) {
	m := Measurement{From: a, To: b}
	na, err := c.node(ctx, a)
	if err != nil {
		return m, err
	}
	nb, err := c.node(ctx, b)
	if err != nil {
		return m, err
	}
	if na.State != "running" && na.State != "paused" {
		return m, fmt.Errorf("%s is %s", a, na.State)
	}
	if nb.IP == "" {
		return m, nil // a stopped node is unreachable
	}
	if err := c.ensureHelper(ctx, a); err != nil {
		return m, err
	}
	out, _ := c.helperExec(ctx, a, "ping -c 5 -W 1 -w 8 "+nb.IP+" 2>&1; true")
	return parsePing(m, out), nil
}

// parsePing reads ping output. The first reply is left out of the
// average when there are three or more, as it pays for ARP.
func parsePing(m Measurement, out string) Measurement {
	var rtts []float64
	for _, line := range strings.Split(out, "\n") {
		if i := strings.Index(line, "time="); i >= 0 {
			f := strings.Fields(line[i+5:])
			if len(f) > 0 {
				if v, err := strconv.ParseFloat(strings.TrimSuffix(f[0], "ms"), 64); err == nil {
					rtts = append(rtts, v)
				}
			}
		}
		if i := strings.Index(line, "% packet loss"); i >= 0 {
			j := strings.LastIndexAny(line[:i], " ,")
			if v, err := strconv.ParseFloat(line[j+1:i], 64); err == nil {
				m.LossPercent = v
			}
		}
	}
	if len(rtts) == 0 {
		m.LossPercent = 100
		return m
	}
	if len(rtts) >= 3 {
		rtts = rtts[1:]
	}
	var sum float64
	for _, v := range rtts {
		sum += v
	}
	m.Reachable = true
	m.RTTms = sum / float64(len(rtts))
	m.OneWayms = m.RTTms / 2
	return m
}

// Status lists every node with its shaping.
func (c *Chaos) Status(ctx context.Context) ([]Node, error) {
	nodes, err := c.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	for i := range nodes {
		n := &nodes[i]
		switch {
		case n.State != "running" && n.State != "paused":
			n.Shaping = "unreachable"
		case !c.helperRunning(ctx, n.Name):
			n.Shaping = "none"
		default:
			q, _ := c.helperExec(ctx, n.Name, "tc qdisc show dev eth0")
			f, _ := c.helperExec(ctx, n.Name, "tc filter show dev eth0")
			n.Qdisc, n.Filter = strings.TrimSpace(q), strings.TrimSpace(f)
			n.Shaping = "none"
			if strings.Contains(n.Qdisc, "netem") {
				n.Shaping = "active"
			}
		}
	}
	return nodes, nil
}

// arm starts a detached dead-man that clears the namespace after ttl,
// unless a later command replaced it.
func (c *Chaos) arm(st *State, ttl time.Duration) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	tok := make([]byte, 8)
	_, _ = rand.Read(tok)
	st.Token = hex.EncodeToString(tok)
	cmd := exec.Command(self, "-n", c.Scope.Namespace, "chaos", "expire", "--after", strconv.Itoa(int(ttl.Seconds())), "--token", st.Token)
	cmd.Env = append(os.Environ(), "DBLAUNCH_USER="+c.Scope.User, "DBLAUNCH_HOME="+c.DataDir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	st.PID = cmd.Process.Pid
	st.Expires = time.Now().Add(ttl)
	return cmd.Process.Release()
}

// disarm ends the current dead-man, if it is still ours.
func (c *Chaos) disarm(st *State) {
	if st.PID > 1 {
		if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", st.PID)); err == nil && strings.Contains(string(b), st.Token) {
			_ = syscall.Kill(st.PID, syscall.SIGTERM)
		}
	}
	st.PID, st.Token, st.Expires = 0, "", time.Time{}
}

// Expire is the dead-man: it waits, then clears if its token is still
// the current one.
func (c *Chaos) Expire(ctx context.Context, after time.Duration, token string) error {
	time.Sleep(after)
	st, err := c.Load()
	if err != nil || st.Token != token {
		return err
	}
	st.PID = 0 // do not signal ourselves
	_ = c.save(st)
	return c.Clear(ctx)
}
