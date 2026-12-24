package recipes

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/keywords"
	"github.com/zelmario/dblaunch/internal/plan"
)

// Kerberos, as in anydbver: `kerberos` provisions a Samba Active Directory
// domain controller (realm EXAMPLE.NET, domain EXAMPLE, administrator
// password secret) with users dbauser01..03 and devuser01..03, password
// secret. It needs a Debian or Ubuntu node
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
		Post: []string{disableUnits("smbd", "nmbd", "winbind", "samba-ad-dc"), sambaProvision(n.Name, c.Get("password"))}}, nil
}

// sambaProvision provisions the domain and its users in the image: 9 s of
// a deploy's critical path. The DC is named after the node, which is the
// container's hostname at run time. The domain SID and keys are the same
// in every deploy from this image, which a throwaway KDC does not mind.
// Provisioning requires a complex password, so the domain is provisioned
// with one, then complexity is turned off and every account gets pass.
// An image build has no CAP_SYS_ADMIN for security.* xattrs, so the NT
// ACLs of sysvol live in tdb files instead.
func sambaProvision(node, pass string) string {
	return fmt.Sprintf(`rm -f /etc/samba/smb.conf && \
samba-tool domain provision --realm=%[1]s --domain=EXAMPLE --server-role=dc --dns-backend=SAMBA_INTERNAL \
  --host-name=%[2]s --option="netbios name = %[3]s" --adminpass=Provision-Only-1 \
  --option="posix:eadb = /var/lib/samba/private/eadb.tdb" --option="vfs objects = dfs_samba4 acl_xattr xattr_tdb" \
  --option="xattr_tdb:file = /var/lib/samba/private/xattr.tdb" \
  --option="ldap server require strong auth = No" --option="dns forwarder = 127.0.0.11" >/tmp/provision.log 2>&1 || { tail -20 /tmp/provision.log; exit 1; }; \
samba-tool domain passwordsettings set --complexity=off --min-pwd-length=0 --history-length=0 --min-pwd-age=0 --max-pwd-age=0 >/dev/null && \
samba-tool user setpassword Administrator --newpassword=%[4]s >/dev/null && \
for i in 1 2 3; do samba-tool user create dbauser0$i %[5]s >/dev/null && samba-tool user create devuser0$i %[5]s >/dev/null || exit 1; done; \
rm -f /tmp/provision.log`, krbRealm, node, strings.ToUpper(node), shellQuote(pass), shellQuote(krbUserPassword))
}

func kerberosSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "configure"), Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 5 * time.Minute,
		Run: func(ctx context.Context) error {
			// The image holds the provisioned domain and its users.
			script := fmt.Sprintf(`systemctl stop smbd nmbd winbind 2>/dev/null || true
[ -f /var/lib/samba/private/sam.ldb ] || { echo "the image has no provisioned domain"; exit 1; }
cat > /etc/krb5.conf <<'DBLAUNCH_KRB5'
%[1]sDBLAUNCH_KRB5
systemctl unmask samba-ad-dc >/dev/null 2>&1; systemctl enable samba-ad-dc >/dev/null 2>&1
systemctl restart samba-ad-dc || { journalctl -u samba-ad-dc --no-pager | tail -15; exit 1; }
for i in $(seq 1 300); do (exec 3<>/dev/tcp/127.0.0.1/88) 2>/dev/null && break; sleep 0.1; done
samba-tool user list | grep -q dbauser01
touch /root/kerberos-samba.configured
`, krb5Conf(n.Name, n.Name))
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
	// Service principals for the nodes that use this KDC. MongoDB nodes
	// add their own (mongoSteps), so a node added with deploy --keep gets
	// one from a KDC that is already deployed.
	for _, m := range x.Plan.Nodes {
		if pg := componentOf(m, isPostgres); pg != nil && pg.Get("kerberos-server") == n.Name {
			kerberosPGSteps(g, x, m, pg, n.Name)
		}
		if my := mysqlComponent(m); my != nil && my.Get("kerberos-server") == n.Name {
			kerberosMySQLSteps(g, x, m, my, n.Name)
		}
	}
}

// krbUserPassword is the password of every domain user: the database
// users and the services' accounts.
const krbUserPassword = keywords.DefaultPassword

// krbUsers are the domain users the databases accept through GSSAPI.
const krbUsers = "dbauser01,dbauser02,dbauser03,devuser01,devuser02,devuser03"

// kerberosKeytab creates service user svc with the SPN and returns the
// keytab, base64 encoded.
func kerberosKeytab(ctx context.Context, x *Ctx, kdc, svc, spn string) (string, error) {
	kt, err := x.Exec(ctx, kdc, fmt.Sprintf(`samba-tool user show %[1]s >/dev/null 2>&1 || samba-tool user create %[1]s %[3]s >/dev/null
samba-tool spn list %[1]s 2>/dev/null | grep -q '%[2]s' || samba-tool spn add %[2]s %[1]s >/dev/null
rm -f /tmp/%[1]s.keytab
samba-tool domain exportkeytab /tmp/%[1]s.keytab --principal=%[2]s >/dev/null
echo; base64 -w0 /tmp/%[1]s.keytab`, svc, spn, shellQuote(krbUserPassword)))
	if err != nil {
		return "", err
	}
	// The keytab is the last line: samba-tool may print warnings.
	kt = strings.TrimSpace(kt)
	return kt[strings.LastIndex(kt, "\n")+1:], nil
}

// kerberosPGSteps sets up GSSAPI on a PostgreSQL node. It runs after the
// base backup on replicas, so the setup is not wiped as in anydbver, and
// after Patroni starts the server on a Patroni member: Patroni writes
// pg_hba.conf and postgresql.conf itself, so the settings go through
// patroni.yml there. dbauser01 is created where writes go (the primary,
// the current Patroni leader), and reaches replicas by replication.
func kerberosPGSteps(g *engine.Graph, x *Ctx, n *plan.Node, pg *plan.Component, kdc string) {
	patroni := hasKeyword(n, "patroni")
	after := StepID(n.Name, pg.Keyword, "configure")
	switch {
	case patroni:
		after = StepID(n.Name, "patroni", "start")
	case pg.Get("master") != "":
		after = StepID(n.Name, pg.Keyword, "replicate")
	}
	deps := []string{after, StepID(kdc, "kerberos", "configure")}
	if top := pgStaticWriter(x, n.Name); top != n.Name {
		// dbauser01 is created on the writer: not while its own Kerberos
		// step restarts it.
		if tc := pgComponent(x.Node(top)); tc != nil && hasKeyword(x.Node(tc.Get("kerberos-server")), "kerberos") {
			deps = append(deps, StepID(top, tc.Keyword, "kerberos"))
		}
	}
	maj := pgMajor(pg)
	hba := fmt.Sprintf("host all %s 0.0.0.0/0 gss include_realm=0 krb_realm=%s", krbUsers, krbRealm)
	g.Add(engine.Step{
		ID: StepID(n.Name, pg.Keyword, "kerberos"), Node: n.Name, Timeout: 3 * time.Minute,
		Deps: deps,
		Run: func(ctx context.Context) error {
			kt, err := kerberosKeytab(ctx, x, kdc, "postgressvc_"+n.Name, "postgres/"+n.Name)
			if err != nil {
				return err
			}
			script := pgEnv(maj) + fmt.Sprintf(`cat > /etc/krb5.conf <<'DBLAUNCH_KRB5'
%[1]sDBLAUNCH_KRB5
echo %[2]s | base64 -d > /etc/postgres.keytab
chown postgres: /etc/postgres.keytab; chmod 600 /etc/postgres.keytab
`, krb5Conf(kdc, n.Name), shellQuote(kt))
			if patroni {
				// krb_server_keyfile takes effect on reload.
				script += patroniConfScript(hba, []string{"krb_server_keyfile: /etc/postgres.keytab"})
			} else {
				script += fmt.Sprintf(`grep -q 'dblaunch kerberos' "$CONF/pg_hba.conf" || sed -i '1i %s # dblaunch kerberos' "$CONF/pg_hba.conf"
grep -q '^krb_server_keyfile' "$CONF/postgresql.conf" || echo "krb_server_keyfile = '/etc/postgres.keytab'" >> "$CONF/postgresql.conf"
systemctl restart "$SVC"
for i in $(seq 1 600); do pg $BIN/pg_isready -q -h /var/run/postgresql && break; sleep 0.05; done
`, hba)
			}
			if _, err = x.Exec(ctx, n.Name, script); err != nil {
				return err
			}
			writer, err := pgWriter(ctx, x, n.Name)
			if err != nil {
				return err
			}
			wc := pgComponent(x.Node(writer))
			if wc == nil {
				return fmt.Errorf("%s runs no PostgreSQL server", writer)
			}
			_, err = x.Exec(ctx, writer, pgEnv(pgMajor(wc))+psql(`DO $$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'dbauser01') THEN CREATE ROLE dbauser01 LOGIN SUPERUSER; END IF;
END $$;`))
			return err
		},
	})
}

// kerberosPGCheck proves dbauser01 logs in to PostgreSQL with GSSAPI.
func kerberosPGCheck(x *Ctx, n *plan.Node, pg *plan.Component) Check {
	return Check{Name: "dbauser01@" + krbRealm + " logs in to PostgreSQL with Kerberos", Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, pgEnv(pgMajor(pg))+fmt.Sprintf(`export KRB5CCNAME=/tmp/dblaunch-krb5cc
echo `+krbUserPassword+` | kinit dbauser01@%[1]s >/dev/null
for i in $(seq 1 100); do
  u=$(cd /tmp && $BIN/psql -X -w -At "host=%[2]s user=dbauser01 dbname=postgres" -c 'SELECT current_user' 2>/tmp/dblaunch-krb.err) && break; sleep 0.1
done
kdestroy
[ "$u" = dbauser01 ] || { cat /tmp/dblaunch-krb.err; exit 1; }`, krbRealm, n.Name))
		return err
	}}
}

func kerberosChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	return []Check{{Name: "dbauser01 gets a Kerberos ticket", Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, "echo "+krbUserPassword+" | kinit dbauser01@"+krbRealm+" >/dev/null && klist -s && kdestroy")
		return err
	}}}
}

// withKerberosClient adds kinit and the GSSAPI libraries to a database
// node's packages when it has kerberos-server=.
func withKerberosClient(c *plan.Component, o images.OS, pkgs []string) []string {
	if c.Get("kerberos-server") == "" {
		return pkgs
	}
	krb := "krb5-workstation"
	if o.Family == images.FamilyDebian {
		krb = "krb5-user"
	}
	return append(append([]string(nil), pkgs...), krb)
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
	step := StepID(n.Name, mongo.Keyword, "kerberos")
	fail := func(err error) {
		g.Add(engine.Step{ID: step, Node: n.Name, Deps: []string{StepID(n.Name, mongo.Keyword, "configure")},
			Run: func(context.Context) error { return err }})
	}
	if mongo.Keyword == "mongodb" {
		fail(mongoCommunityAuth("Kerberos (GSSAPI)"))
		return
	}
	if !hasKeyword(x.Node(kdc), "kerberos") {
		fail(fmt.Errorf("kerberos-server=%s: %s runs no kerberos", kdc, kdc))
		return
	}
	// Without a running mongod (start-db=0, mongos) the node still gets
	// the keytab and the configuration, for the user to start mongod.
	runs := mongodRuns(n, mongo)
	rs := mongo.Get("replica-set")
	g.Add(engine.Step{
		ID: step, Node: n.Name, Timeout: 3 * time.Minute,
		Deps: []string{StepID(n.Name, mongo.Keyword, "configure"), StepID(kdc, "kerberos", "configure")},
		Run: func(ctx context.Context) error {
			kt, err := kerberosKeytab(ctx, x, kdc, "mongodbsvc_"+n.Name, "mongodb/"+n.Name)
			if err != nil {
				return err
			}
			if err := editMongoConf(ctx, x, n.Name, func(conf map[string]any) { addMongoAuthMechanisms(conf, "GSSAPI") }); err != nil {
				return err
			}
			script := fmt.Sprintf(`cat > /etc/krb5.conf <<'DBLAUNCH_KRB5'
%[1]sDBLAUNCH_KRB5
echo %[2]s | base64 -d > /etc/mongodb.keytab
u=mongod; id mongod >/dev/null 2>&1 || u=mongodb
chown $u: /etc/mongodb.keytab; chmod 600 /etc/mongodb.keytab
mkdir -p /etc/systemd/system/mongod.service.d
printf '[Service]\nEnvironment="KRB5_KTNAME=/etc/mongodb.keytab"\n' > /etc/systemd/system/mongod.service.d/krb5.conf
systemctl daemon-reload
`, krb5Conf(kdc, n.Name), shellQuote(kt))
			if runs {
				script += mongoRestartScript
			}
			_, err = x.Exec(ctx, n.Name, script)
			return err
		},
	})
	if !runs || (rs != "" && mongo.Get("master") != "") {
		return
	}
	userDeps := []string{StepID(n.Name, mongo.Keyword, "initiate")}
	if mongoLDAPStep(n, mongo) {
		// The LDAP step restarts mongod after this node's Kerberos step.
		userDeps = append(userDeps, StepID(n.Name, "ldap-master", "mongodb"))
	}
	g.Add(engine.Step{
		ID: StepID(n.Name, mongo.Keyword, "kerberos-user"), Node: n.Name, Timeout: time.Minute,
		Deps: userDeps,
		Run: func(ctx context.Context) error {
			// Through the replica set: after a failover (playbook) another
			// member is primary.
			js := `for (let i = 0; i < 300 && !db.hello().isWritablePrimary; i++) sleep(100);
const ext = db.getSiblingDB("$external");
if (!ext.getUser("dbauser01@` + krbRealm + `")) ext.createUser({user: "dbauser01@` + krbRealm + `", roles: [{role: "root", db: "admin"}]});`
			_, err := x.Exec(ctx, n.Name, mongosh(mongoRSURI(mongo.Get("user"), mongo.Get("password"), n.Name, rs), js))
			return err
		},
	})
}

// kerberosMongoCheck proves dbauser01 logs in to mongod with GSSAPI.
func kerberosMongoCheck(x *Ctx, n *plan.Node) Check {
	return Check{Name: "dbauser01@" + krbRealm + " logs in to MongoDB with Kerberos", Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, mongoShellFunc+fmt.Sprintf(`export KRB5CCNAME=/tmp/dblaunch-krb5cc
echo `+krbUserPassword+` | kinit dbauser01@%[1]s >/dev/null
dblaunch_msh "mongodb://dbauser01%%40%[1]s@%[2]s:27017/?authMechanism=GSSAPI&authSource=%%24external" --eval 'db.runCommand({connectionStatus: 1}).authInfo.authenticatedUsers[0].user' | grep -q dbauser01
kdestroy`, krbRealm, n.Name))
		return err
	}}
}

// kerberosMySQLSteps makes a Percona Server node a Kerberos client of the
// KDC, as anydbver does: krb5.conf, kinit and the client plugin, so a
// ticket for the realm's users works from the node. Percona Server has no
// server-side Kerberos authentication plugin (authentication_kerberos is
// MySQL Enterprise only), so MySQL logins still use passwords.
func kerberosMySQLSteps(g *engine.Graph, x *Ctx, n *plan.Node, my *plan.Component, kdc string) {
	g.Add(engine.Step{
		ID: StepID(n.Name, my.Keyword, "kerberos"), Node: n.Name, Timeout: time.Minute,
		Deps: []string{BootStep(n.Name), StepID(kdc, "kerberos", "configure")},
		Run: func(ctx context.Context) error {
			_, err := x.Exec(ctx, n.Name, fmt.Sprintf("cat > /etc/krb5.conf <<'DBLAUNCH_KRB5'\n%sDBLAUNCH_KRB5\n", krb5Conf(kdc, n.Name)))
			return err
		},
	})
}

// kerberosMySQLCheck proves dbauser01 gets a ticket from the node.
func kerberosMySQLCheck(x *Ctx, n *plan.Node) Check {
	return Check{Name: "dbauser01@" + krbRealm + " gets a Kerberos ticket here", Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, "export KRB5CCNAME=/tmp/dblaunch-krb5cc\necho "+krbUserPassword+" | kinit dbauser01@"+krbRealm+" >/dev/null && klist -s && kdestroy")
		return err
	}}
}
