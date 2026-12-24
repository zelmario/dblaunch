package recipes

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/plan"
)

// NFS, as in anydbver: nfs-server exports /srv/nfs (NFSv4 only, on a
// tmpfs), and nfs-client:server=nodeN[,mount=/mnt/nfs] mounts it before
// the node's databases and tools are configured, so pgbackrest:repo=
// under the mount works. The server needs the host kernel's nfsd module.
func init() {
	register("nfs-server", Recipe{Image: nfsImage, Steps: nfsServerSteps, Checks: nfsServerChecks})
	register("nfs-client", Recipe{Image: nfsImage, Steps: nfsClientSteps, Checks: nfsClientChecks})
}

func nfsImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	switch o.Family {
	case images.FamilyEL:
		return images.Install{Packages: []string{"nfs-utils"}}, nil
	case images.FamilyDebian:
		if c.Keyword == "nfs-server" {
			return images.Install{Packages: []string{"nfs-kernel-server"}}, nil
		}
		return images.Install{Packages: []string{"nfs-common"}}, nil
	}
	return images.Install{Packages: []string{"nfs-utils"}}, nil
}

func nfsServerSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "configure"), Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 2 * time.Minute,
		Run: func(ctx context.Context) error {
			_, err := x.Exec(ctx, n.Name, `mkdir -p /srv/nfs; chmod 777 /srv/nfs
mountpoint -q /srv/nfs || mount -t tmpfs -o size=512m,mode=0777 tmpfs /srv/nfs
if [ -f /etc/nfs.conf ]; then
  grep -q '^\[nfsd\]' /etc/nfs.conf || echo '[nfsd]' >> /etc/nfs.conf
  sed -i '/^\[nfsd\]/a vers2=n\nvers3=n' /etc/nfs.conf
fi
[ -f /etc/default/nfs-kernel-server ] && sed -i 's/^RPCNFSDOPTS=.*/RPCNFSDOPTS="-N 2 -N 3"/' /etc/default/nfs-kernel-server
echo '/srv/nfs *(rw,sync,no_subtree_check,no_root_squash,fsid=0)' > /etc/exports
svc=nfs-server; systemctl cat nfs-server.service >/dev/null 2>&1 || svc=nfs-kernel-server
systemctl enable --now $svc >/dev/null 2>&1 || { systemctl status $svc --no-pager | tail -10; echo "NFS needs the nfsd kernel module on the Docker host (modprobe nfsd)"; exit 1; }
exportfs -ra
for i in $(seq 1 100); do (exec 3<>/dev/tcp/127.0.0.1/2049) 2>/dev/null && exit 0; sleep 0.1; done
echo "nfsd does not listen on 2049"; exit 1
`)
			return err
		},
	})
}

func nfsServerChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	return []Check{{Name: "exports /srv/nfs", Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, "exportfs | grep -q /srv/nfs")
		return err
	}}}
}

// nfsMountStep is the step after which a node's NFS share is mounted, or
// "" when it has none.
func nfsMountStep(n *plan.Node) string {
	if hasKeyword(n, "nfs-client") {
		return StepID(n.Name, "nfs-client", "mount")
	}
	return ""
}

func nfsClientSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	srv := serverNode(c)
	mount := StepID(n.Name, c.Keyword, "mount")
	if srv == "" || !hasKeyword(x.Node(srv), "nfs-server") {
		g.Add(engine.Step{ID: mount, Node: n.Name, Deps: []string{BootStep(n.Name)},
			Run: func(context.Context) error { return fmt.Errorf("nfs-client: server=%q runs no nfs-server", srv) }})
		return
	}
	dir := c.Get("mount")
	g.Add(engine.Step{
		ID: mount, Node: n.Name, Deps: []string{BootStep(n.Name), StepID(srv, "nfs-server", "configure")}, Timeout: 3 * time.Minute,
		Run: func(ctx context.Context) error {
			_, err := x.Exec(ctx, n.Name, fmt.Sprintf(`mkdir -p %[2]s
grep -q ' %[2]s ' /etc/fstab || echo '%[1]s:/ %[2]s nfs4 vers=4,soft,_netdev 0 0' >> /etc/fstab
mountpoint -q %[2]s || mount %[2]s
mountpoint -q %[2]s
`, srv, dir))
			return err
		},
	})
}

func nfsClientChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	dir := c.Get("mount")
	return []Check{{Name: dir + " is the NFS share of " + c.Get("server"), Run: func(ctx context.Context) error {
		f := dir + "/.dblaunch-" + n.Name
		_, err := x.Exec(ctx, n.Name, fmt.Sprintf("mountpoint -q %s && touch %s && rm -f %s", dir, f, f))
		return err
	}}}
}

// serverNode is the node of server=nodeN[:port]: the docs allow a port,
// and the node is what the client looks up.
func serverNode(c *plan.Component) string {
	n, _, _ := strings.Cut(c.Get("server"), ":")
	return n
}
