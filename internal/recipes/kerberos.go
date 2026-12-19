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

// Kerberos, as in anydbver: `kerberos` provisions a Samba Active Directory
// domain controller (realm EXAMPLE.NET, domain EXAMPLE, administrator
// password MyPassword2026) with users dbauser01..03 (DbaPassword1..3) and
// devuser01..03 (DevPassword1..3). It needs a Debian or Ubuntu node
// (os:jammy). psmdb,kerberos-server=nodeN gets a service principal and
// keytab from that KDC, enables GSSAPI, and creates the $external user
// dbauser01@EXAMPLE.NET with the root role. Unlike anydbver, the node's
// DNS is left alone and samba runs as its systemd unit.
func init() {
	register("kerberos", Recipe{Image: kerberosImage, Steps: kerberosSteps, Checks: kerberosChecks})
}

const krbRealm = "EXAMPLE.NET"

func kerberosImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	if o.Family != images.FamilyDebian {
		return images.Install{}, fmt.Errorf("kerberos (Samba AD) needs a Debian or Ubuntu node: add os:jammy to %s", n.Name)
	}
	return images.Install{Packages: []string{"samba", "winbind", "krb5-user", "ldap-utils", "bind9-dnsutils"},
		Post: []string{"systemctl disable smbd nmbd winbind samba-ad-dc 2>/dev/null || true"}}, nil
}

func kerberosSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	pass := c.Get("password")
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "configure"), Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 5 * time.Minute,
		Run: func(ctx context.Context) error {
			script := fmt.Sprintf(`systemctl stop smbd nmbd winbind samba-ad-dc 2>/dev/null || true
rm -f /etc/samba/smb.conf; rm -rf /var/lib/samba/private/* /var/lib/samba/sysvol 2>/dev/null || true
samba-tool domain provision --realm=%[1]s --domain=EXAMPLE --server-role=dc --dns-backend=SAMBA_INTERNAL \
  --adminpass=%[2]s --option="ldap server require strong auth = No" --option="dns forwarder = 127.0.0.11" >/tmp/dblaunch-provision.log 2>&1 || { tail -20 /tmp/dblaunch-provision.log; exit 1; }
cat > /etc/krb5.conf <<'DBLAUNCH_KRB5'
%[3]sDBLAUNCH_KRB5
systemctl unmask samba-ad-dc >/dev/null 2>&1; systemctl enable samba-ad-dc >/dev/null 2>&1
systemctl restart samba-ad-dc || { journalctl -u samba-ad-dc --no-pager | tail -15; exit 1; }
for i in $(seq 1 300); do (exec 3<>/dev/tcp/127.0.0.1/88) 2>/dev/null && break; sleep 0.1; done
for i in 1 2 3; do
  samba-tool user create dbauser0$i DbaPassword$i >/dev/null 2>&1 || true
  samba-tool user create devuser0$i DevPassword$i >/dev/null 2>&1 || true
done
samba-tool user list | grep -q dbauser01
touch /root/kerberos-samba.configured
`, krbRealm, shellQuote(pass), krb5Conf(n.Name, n.Name))
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
	// Service principals for the nodes that use this KDC.
	for _, m := range x.Plan.Nodes {
		mongo := mongoComponent(m)
		if mongo == nil || mongo.Get("kerberos-server") != n.Name {
			continue
		}
		kerberosMongoSteps(g, x, m, mongo, n.Name)
	}
}

func kerberosChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	return []Check{{Name: "dbauser01 gets a Kerberos ticket", Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, "echo DbaPassword1 | kinit dbauser01@"+krbRealm+" >/dev/null && klist -s && kdestroy")
		return err
	}}}
}

// krb5Conf is the client configuration for a KDC node.
func krb5Conf(kdc, host string) string {
	return fmt.Sprintf(`[libdefaults]
    default_realm = %[1]s
    dns_lookup_realm = false
    dns_lookup_kdc = false
    rdns = false
[realms]
    %[1]s = {
        kdc = %[2]s
        admin_server = %[2]s
    }
[domain_realm]
    %[3]s = %[1]s
`, krbRealm, kdc, host)
}

func kerberosMongoSteps(g *engine.Graph, x *Ctx, n *plan.Node, mongo *plan.Component, kdc string) {
	primary := mongo.Get("replica-set") == "" || mongo.Get("master") == ""
	g.Add(engine.Step{
		ID: StepID(n.Name, mongo.Keyword, "kerberos"), Node: n.Name, Timeout: 3 * time.Minute,
		Deps: []string{StepID(n.Name, mongo.Keyword, "configure"), StepID(kdc, "kerberos", "configure")},
		Run: func(ctx context.Context) error {
			svc := "mongodbsvc_" + n.Name
			// The keytab is made on the KDC and copied through dblaunch.
			kt, err := x.Exec(ctx, kdc, fmt.Sprintf(`samba-tool user show %[1]s >/dev/null 2>&1 || samba-tool user create %[1]s 'SvcPassword2026' >/dev/null
samba-tool spn list %[1]s 2>/dev/null | grep -q 'mongodb/%[2]s' || samba-tool spn add mongodb/%[2]s %[1]s >/dev/null
rm -f /tmp/%[2]s.keytab
samba-tool domain exportkeytab /tmp/%[2]s.keytab --principal=mongodb/%[2]s >/dev/null
echo; base64 -w0 /tmp/%[2]s.keytab`, svc, n.Name))
			if err != nil {
				return err
			}
			// The keytab is the last line: samba-tool may print warnings.
			kt = strings.TrimSpace(kt)
			kt = kt[strings.LastIndex(kt, "\n")+1:]
			script := fmt.Sprintf(`cat > /etc/krb5.conf <<'DBLAUNCH_KRB5'
%[1]sDBLAUNCH_KRB5
echo %[2]s | base64 -d > /etc/mongodb.keytab
u=mongod; id mongod >/dev/null 2>&1 || u=mongodb
chown $u: /etc/mongodb.keytab; chmod 600 /etc/mongodb.keytab
mkdir -p /etc/systemd/system/mongod.service.d
printf '[Service]\nEnvironment="KRB5_KTNAME=/etc/mongodb.keytab"\n' > /etc/systemd/system/mongod.service.d/krb5.conf
grep -q 'authenticationMechanisms' /etc/mongod.conf || printf 'setParameter:\n  authenticationMechanisms: SCRAM-SHA-1,SCRAM-SHA-256,GSSAPI\n' >> /etc/mongod.conf
grep -q 'GSSAPI' /etc/mongod.conf || sed -i 's/^\(  authenticationMechanisms: .*\)$/\1,GSSAPI/' /etc/mongod.conf
systemctl daemon-reload; systemctl restart mongod
for i in $(seq 1 300); do mongosh --quiet --norc "mongodb://127.0.0.1:27017/?directConnection=true" --eval 'db.hello().ok' >/dev/null 2>&1 && break; sleep 0.1; done
`, krb5Conf(kdc, n.Name), shellQuote(kt))
			_, err = x.Exec(ctx, n.Name, script)
			return err
		},
	})
	if !primary {
		return
	}
	g.Add(engine.Step{
		ID: StepID(n.Name, mongo.Keyword, "kerberos-user"), Node: n.Name, Timeout: time.Minute,
		Deps: []string{StepID(n.Name, mongo.Keyword, "initiate")},
		Run: func(ctx context.Context) error {
			js := `for (let i = 0; i < 300 && !db.hello().isWritablePrimary; i++) sleep(100);
const ext = db.getSiblingDB("$external");
if (!ext.getUser("dbauser01@` + krbRealm + `")) ext.createUser({user: "dbauser01@` + krbRealm + `", roles: [{role: "root", db: "admin"}]});`
			_, err := x.Exec(ctx, n.Name, mongosh(mongoURI(mongo.Get("user"), mongo.Get("password")), js))
			return err
		},
	})
}

// kerberosMongoCheck proves dbauser01 logs in to mongod with GSSAPI.
func kerberosMongoCheck(x *Ctx, n *plan.Node) Check {
	return Check{Name: "dbauser01@" + krbRealm + " logs in to MongoDB with Kerberos", Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, fmt.Sprintf(`export KRB5CCNAME=/tmp/dblaunch-krb5cc
echo DbaPassword1 | kinit dbauser01@%[1]s >/dev/null
mongosh --quiet --norc "mongodb://dbauser01%%40%[1]s@%[2]s:27017/?authMechanism=GSSAPI&authSource=%%24external&directConnection=true" --eval 'db.runCommand({connectionStatus: 1}).authInfo.authenticatedUsers[0].user' | grep -q dbauser01
kdestroy`, krbRealm, n.Name))
		return err
	}}
}
