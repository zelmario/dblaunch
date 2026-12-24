package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/plan"
)

// PMM Server of k8s-pmm: the namespace and service the pmm chart makes.
const (
	PMMNamespace = "monitoring"
	// PMMHost is where the operators' pmm-client sidecars find PMM Server.
	PMMHost = "monitoring-service." + PMMNamespace + ".svc.cluster.local"
	// DefaultPMM3 is the PMM Server k8s-pmm deploys, without a version,
	// for an operator that no longer supports PMM 2: the one Percona's
	// operators of late 2026 (pg 3.1.0, psmdb 1.23.1) are tested with.
	DefaultPMM3 = "3.9.1"
)

// pmmOperators are the operators that wire a pmm-client sidecar, with the
// service type each cluster registers in PMM.
var pmmOperators = map[string]string{
	"percona-xtradb-cluster-operator": "mysql",
	"percona-server-mongodb-operator": "mongodb",
	"percona-postgresql-operator":     "postgresql",
	"percona-server-mysql-operator":   "mysql",
}

// PMMMonitored reports whether a component gets PMM when its node has
// k8s-pmm.
func PMMMonitored(c *plan.Component) bool {
	_, ok := pmmOperators[c.Keyword]
	return ok
}

// The keys an operator's deploy/secrets.yaml names tell which PMM majors
// that operator release supports: PMM 3 takes a service account token,
// PMM 2 a password or an API key. Each operator dropped PMM 2 at some
// release (pg 3.1.0, psmdb 1.24.0) and added PMM 3 at another (pxc
// 1.18.0, psmdb 1.21.0, pg 2.7.0, ps 0.10.0).
var (
	pmm2Keys = regexp.MustCompile(`pmmserverkey|pmmserver:|PMM_SERVER_KEY|PMM_SERVER_API_KEY|PMM_SERVER_USER`)
	pmm3Keys = regexp.MustCompile(`pmmservertoken|PMM_SERVER_TOKEN`)
)

// pmmMajors returns the PMM majors an operator release supports, from
// its deploy/secrets.yaml.
func pmmMajors(secretsYAML string) []int {
	var out []int
	if pmm2Keys.MatchString(secretsYAML) {
		out = append(out, 2)
	}
	if pmm3Keys.MatchString(secretsYAML) {
		out = append(out, 3)
	}
	return out
}

// operatorPMMMajors fetches an operator release's secrets.yaml and
// returns the PMM majors it supports.
func operatorPMMMajors(ctx context.Context, c *plan.Component) ([]int, error) {
	op := Operators[c.Keyword]
	ver := version(c, op.Default)
	s, err := fetch(ctx, raw(op.Repo, ver, "deploy/secrets.yaml"))
	if err != nil {
		return nil, fmt.Errorf("%s %s: read which PMM versions it supports: %w", c.Keyword, ver, err)
	}
	m := pmmMajors(s)
	if len(m) == 0 {
		return nil, fmt.Errorf("%s %s: its deploy/secrets.yaml names no PMM credential, so dbLaunch cannot wire PMM", c.Keyword, ver)
	}
	return m, nil
}

func hasMajor(m []int, major int) bool {
	for _, x := range m {
		if x == major {
			return true
		}
	}
	return false
}

// majorOf is the major of a version: 2 for 2.42.0.
func majorOf(v string) int {
	n, _ := strconv.Atoi(strings.SplitN(strings.TrimPrefix(v, "v"), ".", 2)[0])
	return n
}

// pmmMonitored is one operator cluster to monitor, with the PMM majors
// its operator supports.
type pmmMonitored struct {
	what   string // keyword and version, for messages
	majors []int
}

// pickPMMVersion chooses the PMM Server of k8s-pmm. A version given on
// the command line is kept, and every operator must support its major.
// Without one, anydbver's PMM 2 default is kept while every operator
// supports PMM 2; an operator that dropped PMM 2 moves the node to PMM 3.
func pickPMMVersion(given string, ops []pmmMonitored) (string, error) {
	check := func(v string) error {
		for _, o := range ops {
			if !hasMajor(o.majors, majorOf(v)) {
				return fmt.Errorf("%s supports PMM %s only, not PMM Server %s: use k8s-pmm:%s", o.what, joinInts(o.majors), v, defaultFor(o.majors))
			}
		}
		return nil
	}
	if given != "" {
		return given, check(given)
	}
	if err := check(DefaultPMM); err == nil {
		return DefaultPMM, nil
	}
	if err := check(DefaultPMM3); err != nil {
		return "", fmt.Errorf("the operators on this node share no PMM version: %w", err)
	}
	return DefaultPMM3, nil
}

func defaultFor(majors []int) string {
	if hasMajor(majors, 3) {
		return DefaultPMM3
	}
	return DefaultPMM
}

func joinInts(m []int) string {
	s := make([]string, len(m))
	for i, x := range m {
		s[i] = strconv.Itoa(x)
	}
	return strings.Join(s, " or ")
}

// PMMVersion returns the PMM Server version k8s-pmm deploys on a node
// with the given components.
func PMMVersion(ctx context.Context, pmm *plan.Component, comps []*plan.Component) (string, error) {
	var ops []pmmMonitored
	for _, c := range comps {
		if !PMMMonitored(c) {
			continue
		}
		m, err := operatorPMMMajors(ctx, c)
		if err != nil {
			return "", err
		}
		ops = append(ops, pmmMonitored{fmt.Sprintf("%s %s", c.Keyword, version(c, Operators[c.Keyword].Default)), m})
	}
	return pickPMMVersion(version(pmm, ""), ops)
}

// pmmServerVersion reads the PMM Server version that runs, from the image
// of its StatefulSet.
func pmmServerVersion(ctx context.Context, kc string) (string, error) {
	out, err := Kubectl(ctx, kc, "-n", PMMNamespace, "get", "sts", "pmm", "-o", "jsonpath={.spec.template.spec.containers[0].image}")
	if err != nil {
		return "", err
	}
	img := strings.TrimSpace(out)
	i := strings.LastIndex(img, ":")
	if i < 0 || majorOf(img[i+1:]) < 2 {
		return "", fmt.Errorf("PMM Server image %q has no version tag", img)
	}
	return img[i+1:], nil
}

// pmmAPI calls PMM Server's API from inside its pod as admin and returns
// the body and HTTP status. PMM 3 serves HTTPS on 8443, PMM 2 on 443.
func pmmAPI(ctx context.Context, kc string, major int, method, path, body string) (string, int, error) {
	base := "https://127.0.0.1"
	if major >= 3 {
		base += ":8443"
	}
	args := []string{"-n", PMMNamespace, "exec", "-i", "pmm-0", "--", "curl", "-sk", "-u", "admin:" + PMMPassword,
		"-X", method, "-H", "Content-Type: application/json", "-w", `\n%{http_code}`}
	if body != "" {
		args = append(args, "--data-binary", "@-")
	}
	out, err := KubectlIn(ctx, kc, body, append(args, base+path)...)
	if err != nil {
		return "", 0, fmt.Errorf("PMM API %s %s: %w", method, path, err)
	}
	out = strings.TrimRight(out, "\n")
	i := strings.LastIndex(out, "\n")
	code, _ := strconv.Atoi(strings.TrimSpace(out[i+1:]))
	if i < 0 {
		return "", code, nil
	}
	return out[:i], code, nil
}

// pmmCredentialName names the service account or API key of a cluster.
func pmmCredentialName(c *plan.Component) string {
	return "dblaunch-" + Namespace(c) + "-" + ClusterNameOf(c)
}

// pmmToken creates a PMM 3 service account token with the Admin role, the
// credential PMM 3 clients authenticate with.
func pmmToken(ctx context.Context, kc string, name string) (string, error) {
	body, _ := json.Marshal(map[string]any{"name": name, "role": "Admin"})
	out, code, err := pmmAPI(ctx, kc, 3, "POST", "/graph/api/serviceaccounts", string(body))
	if err != nil {
		return "", err
	}
	var sa struct {
		ID int `json:"id"`
	}
	switch {
	case code == 201 || code == 200:
		if err := json.Unmarshal([]byte(out), &sa); err != nil {
			return "", fmt.Errorf("PMM service account %s: %w: %s", name, err, out)
		}
	default:
		// A deploy run again finds the account it made: reuse it.
		out2, code2, err := pmmAPI(ctx, kc, 3, "GET", "/graph/api/serviceaccounts/search?query="+url.QueryEscape(name), "")
		if err != nil {
			return "", err
		}
		var found struct {
			ServiceAccounts []struct {
				ID   int    `json:"id"`
				Name string `json:"name"`
			} `json:"serviceAccounts"`
		}
		if code2 == 200 && json.Unmarshal([]byte(out2), &found) == nil {
			for _, a := range found.ServiceAccounts {
				if a.Name == name {
					sa.ID = a.ID
				}
			}
		}
		if sa.ID == 0 {
			return "", fmt.Errorf("create PMM service account %s: HTTP %d: %s", name, code, out)
		}
	}
	tb, _ := json.Marshal(map[string]any{"name": fmt.Sprintf("%s-%d", name, time.Now().UnixNano())})
	out, code, err = pmmAPI(ctx, kc, 3, "POST", fmt.Sprintf("/graph/api/serviceaccounts/%d/tokens", sa.ID), string(tb))
	if err != nil {
		return "", err
	}
	var tok struct {
		Key string `json:"key"`
	}
	if code != 200 || json.Unmarshal([]byte(out), &tok) != nil || tok.Key == "" {
		return "", fmt.Errorf("create a token for PMM service account %s: HTTP %d: %s", name, code, out)
	}
	return tok.Key, nil
}

// pmmAPIKey creates a PMM 2 API key with the Admin role, which the pg and
// ps operators take instead of a password on PMM 2.
func pmmAPIKey(ctx context.Context, kc string, name string) (string, error) {
	body, _ := json.Marshal(map[string]any{"name": fmt.Sprintf("%s-%d", name, time.Now().UnixNano()), "role": "Admin"})
	out, code, err := pmmAPI(ctx, kc, 2, "POST", "/graph/api/auth/keys", string(body))
	if err != nil {
		return "", err
	}
	var k struct {
		Key string `json:"key"`
	}
	if code != 200 || json.Unmarshal([]byte(out), &k) != nil || k.Key == "" {
		return "", fmt.Errorf("create PMM API key %s: HTTP %d: %s", name, code, out)
	}
	return k.Key, nil
}

// pmmCredentialKey is the secret key that holds a cluster's PMM
// credential: a PMM 3 token, or on PMM 2 a password or API key. All but
// the pxc and psmdb passwords must be created through PMM's API.
func pmmCredentialKey(keyword string, major int) (key string, created bool) {
	switch keyword {
	case "percona-xtradb-cluster-operator", "percona-server-mysql-operator":
		if major >= 3 {
			return "pmmservertoken", true
		}
		if keyword == "percona-server-mysql-operator" {
			return "pmmserverkey", true
		}
		return "pmmserver", false
	case "percona-server-mongodb-operator":
		if major >= 3 {
			return "PMM_SERVER_TOKEN", true
		}
		return "PMM_SERVER_PASSWORD", false
	case "percona-postgresql-operator":
		if major >= 3 {
			return "PMM_SERVER_TOKEN", true
		}
		return "PMM_SERVER_KEY", true
	}
	return "", false
}

// pmmSecretName is the secret the operator reads the PMM credential from:
// the users secret, or for pg the PMM secret the CR names.
func pmmSecretName(keyword, name string, cr map[string]any) string {
	spec, _ := cr["spec"].(map[string]any)
	str := func(m map[string]any, k string) string {
		s, _ := m[k].(string)
		return s
	}
	switch keyword {
	case "percona-postgresql-operator":
		if pmm, ok := spec["pmm"].(map[string]any); ok && str(pmm, "secret") != "" {
			return str(pmm, "secret")
		}
		return name + "-pmm-secret"
	case "percona-server-mongodb-operator":
		if s, ok := spec["secrets"].(map[string]any); ok && str(s, "users") != "" {
			return str(s, "users")
		}
	default:
		if s := str(spec, "secretsName"); s != "" {
			return s
		}
	}
	return name + "-secrets"
}

// pmmSecretData is what goes in that secret.
func pmmSecretData(keyword string, major int, credential string) map[string]any {
	key, _ := pmmCredentialKey(keyword, major)
	d := map[string]any{key: credential}
	if keyword == "percona-server-mongodb-operator" && major < 3 {
		d["PMM_SERVER_USER"] = "admin"
	}
	return d
}

// pmmClientImage keeps the operator's pmm-client image when it speaks the
// server's major and is not newer than the server (PMM requires a client
// no newer than its server); else it uses the client of the server's
// version.
func pmmClientImage(vendor, server string) string {
	if i := strings.LastIndex(vendor, ":"); i > 0 {
		tag := vendor[i+1:]
		if majorOf(tag) == majorOf(server) && compareVersions(tag, server) <= 0 {
			return vendor
		}
	}
	return "percona/pmm-client:" + server
}

// compareVersions compares dotted versions; a -N build suffix counts as
// the same release.
func compareVersions(a, b string) int {
	cut := func(s string) []string {
		s, _, _ = strings.Cut(s, "-")
		return strings.Split(s, ".")
	}
	pa, pb := cut(a), cut(b)
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// enablePMM turns PMM on in a Percona operator CR: the sidecar points at
// PMM Server and speaks its major.
func enablePMM(keyword, name string, cr map[string]any, server string) {
	pmm := path(cr, "spec", "pmm")
	pmm["enabled"] = true
	pmm["serverHost"] = PMMHost
	vendor, _ := pmm["image"].(string)
	pmm["image"] = pmmClientImage(vendor, server)
	switch keyword {
	case "percona-xtradb-cluster-operator":
		if majorOf(server) < 3 {
			// PMM 2 with the pmmserver password logs in as this user.
			pmm["serverUser"] = "admin"
		}
	case "percona-postgresql-operator":
		// The vendor CR names cluster1-pmm-secret whatever the cluster's
		// name: each cluster gets its own.
		pmm["secret"] = name + "-pmm-secret"
	}
}

// wirePMM enables PMM in a CR and returns the secret with the credential,
// to apply before the CR. An existing credential is kept, so a deploy run
// again does not restart the database pods.
func wirePMM(ctx context.Context, kc string, c *plan.Component, ver string, cr map[string]any) (map[string]any, error) {
	server, err := pmmServerVersion(ctx, kc)
	if err != nil {
		return nil, err
	}
	major := majorOf(server)
	m, err := operatorPMMMajors(ctx, c)
	if err != nil {
		return nil, err
	}
	if !hasMajor(m, major) {
		return nil, fmt.Errorf("%s %s supports PMM %s only, not PMM Server %s: use k8s-pmm:%s", c.Keyword, ver, joinInts(m), server, defaultFor(m))
	}
	name := ClusterNameOf(c)
	enablePMM(c.Keyword, name, cr, server)
	sec := pmmSecretName(c.Keyword, name, cr)
	key, created := pmmCredentialKey(c.Keyword, major)
	cred := PMMPassword
	if created {
		cred, _ = secret(ctx, kc, Namespace(c), sec, key)
		if cred == "" {
			err := waitUntil(ctx, 2*time.Minute, 3*time.Second, func(ctx context.Context) (bool, string, error) {
				var err error
				if major >= 3 {
					cred, err = pmmToken(ctx, kc, pmmCredentialName(c))
				} else {
					cred, err = pmmAPIKey(ctx, kc, pmmCredentialName(c))
				}
				return err == nil, "", err
			})
			if err != nil {
				return nil, err
			}
		}
	}
	// The operator fills in the other users of a users secret that exists.
	return map[string]any{"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
		"metadata": map[string]any{"name": sec}, "stringData": pmmSecretData(c.Keyword, major, cred)}, nil
}

// applyPMMSecret adds the PMM credential to a secret that may exist, made
// by the operator or a Helm chart, without touching its other keys.
func applyPMMSecret(ctx context.Context, kc, ns string, sec map[string]any) error {
	name, _ := path(sec, "metadata")["name"].(string)
	if _, err := Kubectl(ctx, kc, "-n", ns, "get", "secret", name); err != nil {
		return applyObjects(ctx, kc, ns, []map[string]any{sec})
	}
	b, _ := json.Marshal(map[string]any{"stringData": sec["stringData"]})
	_, err := Kubectl(ctx, kc, "-n", ns, "patch", "secret", name, "--type", "merge", "-p", string(b))
	return err
}

// PMMServices proves PMM Server lists services of an operator cluster: a
// service of the cluster's database type named after one of its pods.
// Every Percona operator names services <namespace>-<pod>.
func PMMServices(ctx context.Context, kc string, c *plan.Component) error {
	server, err := pmmServerVersion(ctx, kc)
	if err != nil {
		return err
	}
	major := majorOf(server)
	method, p, body := "POST", "/v1/inventory/Services/List", "{}"
	if major >= 3 {
		method, p, body = "GET", "/v1/inventory/services", ""
	}
	out, code, err := pmmAPI(ctx, kc, major, method, p, body)
	if err != nil {
		return err
	}
	if code != 200 {
		return fmt.Errorf("PMM %s %s: HTTP %d: %s", method, p, code, out)
	}
	names, all, err := matchPMMServices(out, pmmOperators[c.Keyword], Namespace(c), ClusterNameOf(c))
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return fmt.Errorf("PMM Server %s lists no %s service of %s in %s (it lists: %s)", server, pmmOperators[c.Keyword], ClusterNameOf(c), Namespace(c), strings.Join(all, ", "))
	}
	return nil
}

// matchPMMServices reads PMM's inventory and returns the services of type
// typ that belong to cluster name in namespace ns, and every service name.
// The pods of a cluster are named <cluster>-<component>-<n>.
func matchPMMServices(inventory, typ, ns, name string) (match, all []string, err error) {
	var inv map[string][]struct {
		ServiceName string `json:"service_name"`
	}
	if err := json.Unmarshal([]byte(inventory), &inv); err != nil {
		return nil, nil, fmt.Errorf("PMM inventory: %w", err)
	}
	for t, list := range inv {
		for _, s := range list {
			all = append(all, s.ServiceName)
			if t == typ && strings.HasPrefix(s.ServiceName, ns+"-"+name+"-") {
				match = append(match, s.ServiceName)
			}
		}
	}
	sort.Strings(match)
	sort.Strings(all)
	return match, all, nil
}

// WaitPMMServices waits until PMM lists the cluster's services: the
// sidecars register a moment after the pods are ready.
func WaitPMMServices(ctx context.Context, kc string, c *plan.Component, timeout time.Duration) error {
	return waitUntil(ctx, timeout, 5*time.Second, func(ctx context.Context) (bool, string, error) {
		err := PMMServices(ctx, kc, c)
		return err == nil, "", err
	})
}
