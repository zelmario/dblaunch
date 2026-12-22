package recipes

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/catalog"
	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/plan"
)

// LDAP, as in anydbver: `ldap` runs OpenLDAP with the directory
// dc=percona,dc=local, admin cn=ldapadm, users dba (uid 9999), perconaro
// (9998) and postgres (26), all with the ldap password (default secret),
// and groups dbas and developers. `ldap-master:nodeN` makes the node an
// LDAP client (sssd: getent and logins see the directory users) and, on
// a PSMDB node, enables LDAP logins through saslauthd: perconaro reads
// the percona database with the PLAIN mechanism.
func init() {
	register("ldap", Recipe{Image: ldapServerImage, Steps: ldapServerSteps, Checks: ldapServerChecks})
	register("ldap-master", Recipe{Image: ldapClientImage, Steps: ldapClientSteps, Checks: ldapClientChecks})
}

const ldapBase = "dc=percona,dc=local"

func ldapServerImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	switch {
	case o.Family == images.FamilyDebian:
		return images.Install{Packages: []string{"slapd", "ldap-utils"},
			Post: []string{"systemctl disable slapd 2>/dev/null || true"}}, nil
	case o.Name == "el8":
		// EL8 has no OpenLDAP server; Symas publishes one.
		return images.Install{Repo: catalogRepo("rpm", "symas-sofl", "https://repo.symas.com/repo/rpm/SOFL/rhel8/", "https://repo.symas.com/repo/gpg/RPM-GPG-KEY-symas-com-signing-key"),
			Packages: []string{"symas-openldap-clients", "symas-openldap-servers"},
			Post:     []string{disableUnits("slapd", "symas-openldap-servers")}}, nil
	case o.Family == images.FamilyEL && o.Name != "el7":
		return images.Install{Packages: []string{"openldap-servers", "openldap-clients"}, EPEL: true,
			Post: []string{"systemctl disable slapd 2>/dev/null || true"}}, nil
	case o.Family == images.FamilyEL:
		return images.Install{Packages: []string{"openldap-servers", "openldap-clients"},
			Post: []string{"systemctl disable slapd 2>/dev/null || true"}}, nil
	}
	return images.Install{}, fmt.Errorf("ldap is not supported on %s", o.Name)
}

func catalogRepo(kind, name, url, key string) catalog.Repo {
	return catalog.Repo{Kind: kind, Name: name, BaseURL: url, GPGKey: key}
}

// ssha returns an OpenLDAP {SSHA} hash of a password.
func ssha(pass string) string {
	salt := make([]byte, 8)
	_, _ = rand.Read(salt)
	h := sha1.New()
	h.Write([]byte(pass))
	h.Write(salt)
	return "{SSHA}" + base64.StdEncoding.EncodeToString(append(h.Sum(nil), salt...))
}

func ldapData(pass string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "dn: %[1]s\nobjectClass: dcObject\nobjectClass: organization\ndc: percona\no: Percona\n\n", ldapBase)
	fmt.Fprintf(&b, "dn: cn=ldapadm,%s\nobjectClass: organizationalRole\ncn: ldapadm\ndescription: LDAP Manager\n\n", ldapBase)
	fmt.Fprintf(&b, "dn: ou=People,%s\nobjectClass: organizationalUnit\nou: People\n\n", ldapBase)
	fmt.Fprintf(&b, "dn: ou=Group,%s\nobjectClass: organizationalUnit\nou: Group\n\n", ldapBase)
	for _, u := range []struct {
		uid, cn string
		id, gid int
		home    string
	}{{"dba", "dba", 9999, 678, "/home/dba"}, {"perconaro", "perconaro", 9998, 679, "/home/perconaro"}, {"postgres", "postgres", 26, 26, "/var/lib/pgsql"}} {
		fmt.Fprintf(&b, "dn: uid=%[1]s,ou=People,%[2]s\nobjectClass: top\nobjectClass: account\nobjectClass: posixAccount\nobjectClass: shadowAccount\n"+
			"cn: %[3]s\nuid: %[1]s\nuidNumber: %[4]d\ngidNumber: %[5]d\nhomeDirectory: %[6]s\nloginShell: /bin/bash\nuserPassword: %[7]s\nshadowLastChange: 17058\nshadowMin: 0\nshadowMax: 99999\nshadowWarning: 7\n\n",
			u.uid, ldapBase, u.cn, u.id, u.gid, u.home, ssha(pass))
	}
	fmt.Fprintf(&b, "dn: cn=dbas,ou=Group,%[1]s\nobjectClass: top\nobjectClass: posixGroup\ngidNumber: 678\ncn: dbas\nmemberUid: dba\n\n", ldapBase)
	fmt.Fprintf(&b, "dn: cn=developers,ou=Group,%[1]s\nobjectClass: top\nobjectClass: posixGroup\ngidNumber: 679\ncn: developers\nmemberUid: perconaro\n", ldapBase)
	return b.String()
}

func ldapServerSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	pass := c.Get("password")
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "configure"), Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 2 * time.Minute,
		Run: func(ctx context.Context) error {
			// A plain slapd.conf and an offline load: the same on every OS,
			// whatever cn=config layout its package ships.
			script := fmt.Sprintf(`systemctl stop slapd 2>/dev/null || true
SLAPD=$(command -v slapd || ls /usr/sbin/slapd /opt/symas/lib/slapd /opt/symas/sbin/slapd 2>/dev/null | head -1 || true)
SLAPADD=$(command -v slapadd || ls /usr/sbin/slapadd /opt/symas/sbin/slapadd /opt/symas/bin/slapadd 2>/dev/null | head -1 || true)
SCHEMA=$(ls -d /etc/openldap/schema /etc/ldap/schema /opt/symas/etc/openldap/schema 2>/dev/null | head -1 || true)
MOD=""
for d in /usr/lib/ldap /usr/lib64/openldap /opt/symas/lib/openldap /usr/lib/x86_64-linux-gnu/ldap; do
  if [ -e $d/back_mdb.la ] || [ -e $d/back_mdb.so ]; then MOD="modulepath $d
moduleload back_mdb"; break; fi
done
mkdir -p /etc/dblaunch /var/lib/dblaunch-ldap; rm -rf /var/lib/dblaunch-ldap/*
cat > /etc/dblaunch/slapd.conf <<DBLAUNCH_CONF
include $SCHEMA/core.schema
include $SCHEMA/cosine.schema
include $SCHEMA/inetorgperson.schema
include $SCHEMA/nis.schema
$MOD
pidfile /run/dblaunch-slapd.pid
database mdb
maxsize 1073741824
suffix "%[1]s"
rootdn "cn=ldapadm,%[1]s"
rootpw %[2]s
directory /var/lib/dblaunch-ldap
index objectClass eq
index uid eq
access to attrs=userPassword by self write by anonymous auth by * none
access to * by * read
DBLAUNCH_CONF
cat > /tmp/dblaunch-ldap.ldif <<'DBLAUNCH_LDIF'
%[3]s
DBLAUNCH_LDIF
$SLAPADD -f /etc/dblaunch/slapd.conf -l /tmp/dblaunch-ldap.ldif >/tmp/dblaunch-slapadd.log 2>&1 || { cat /tmp/dblaunch-slapadd.log; exit 1; }
cat > /etc/systemd/system/slapd.service <<DBLAUNCH_UNIT
[Unit]
Description=OpenLDAP (dblaunch)
After=network.target
[Service]
Type=simple
# Debian's slapd puts its ldapi socket in /run/slapd.
RuntimeDirectory=slapd
ExecStart=$SLAPD -d 0 -h "ldap:/// ldapi:///" -f /etc/dblaunch/slapd.conf
Restart=on-failure
[Install]
WantedBy=multi-user.target
DBLAUNCH_UNIT
systemctl daemon-reload
systemctl enable --now slapd >/dev/null 2>&1 || { journalctl -u slapd --no-pager | tail -15; exit 1; }
for i in $(seq 1 100); do (exec 3<>/dev/tcp/127.0.0.1/389) 2>/dev/null && exit 0; sleep 0.1; done
journalctl -u slapd --no-pager | tail -15; exit 1
`, ldapBase, ssha(pass), ldapData(pass))
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
}

func ldapServerChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	return []Check{{Name: "dba binds with the ldap password", Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, fmt.Sprintf(`W=$(command -v ldapwhoami || echo /opt/symas/bin/ldapwhoami)
$W -x -H ldap://127.0.0.1 -D uid=dba,ou=People,%s -w %s >/dev/null`, ldapBase, shellQuote(c.Get("password"))))
		return err
	}}}
}

func ldapClientImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	in := images.Install{}
	switch o.Family {
	case images.FamilyDebian:
		in.Packages = []string{"sssd-ldap", "libnss-sss", "libpam-sss", "ldap-utils"}
	default:
		in.Packages = []string{"sssd-ldap", "sssd-client", "openldap-clients", "oddjob-mkhomedir"}
		if o.Name == "el7" {
			in.Packages = append(in.Packages, "authconfig")
		} else {
			in.Packages = append(in.Packages, "authselect")
		}
	}
	if componentOf(n, isMongo) != nil {
		if o.Family == images.FamilyDebian {
			in.Packages = append(in.Packages, "sasl2-bin", "libsasl2-modules-ldap", "libsasl2-modules")
		} else {
			in.Packages = append(in.Packages, "cyrus-sasl", "cyrus-sasl-plain", "cyrus-sasl-ldap")
		}
	}
	return in, nil
}

func ldapServerOf(x *Ctx, c *plan.Component) (string, *plan.Component) {
	if len(c.Nodes) == 0 {
		return "", nil
	}
	s := c.Nodes[0]
	return s, componentOf(x.Node(s), func(kw string) bool { return kw == "ldap" })
}

func ldapClientSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	configure := StepID(n.Name, c.Keyword, "configure")
	srv, sc := ldapServerOf(x, c)
	if sc == nil {
		g.Add(engine.Step{ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)},
			Run: func(context.Context) error { return fmt.Errorf("ldap-master: %q runs no ldap server", srv) }})
		return
	}
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name), StepID(srv, "ldap", "configure")}, Timeout: 2 * time.Minute,
		Run: func(ctx context.Context) error {
			script := fmt.Sprintf(`mkdir -p /etc/sssd
cat > /etc/sssd/sssd.conf <<'DBLAUNCH_SSSD'
[sssd]
services = nss, pam
domains = percona
[domain/percona]
id_provider = ldap
auth_provider = ldap
ldap_uri = ldap://%[1]s
ldap_search_base = %[2]s
ldap_auth_disable_tls_never_use_in_production = true
ldap_id_use_start_tls = false
cache_credentials = false
enumerate = false
DBLAUNCH_SSSD
chmod 600 /etc/sssd/sssd.conf
if command -v authselect >/dev/null; then authselect select sssd with-mkhomedir --force >/dev/null
elif command -v authconfig >/dev/null; then authconfig --enablesssd --enablesssdauth --enablemkhomedir --update >/dev/null 2>&1 || true
else
  grep -q 'sss' /etc/nsswitch.conf || sed -i -e 's/^passwd:.*/& sss/' -e 's/^group:.*/& sss/' /etc/nsswitch.conf
fi
systemctl enable sssd >/dev/null 2>&1; systemctl restart sssd || { journalctl -u sssd --no-pager | tail -15; exit 1; }
for i in $(seq 1 100); do getent passwd dba >/dev/null && exit 0; sleep 0.1; done
echo "getent passwd dba does not see the directory"; exit 1
`, srv, ldapBase)
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
	ldapSQLSteps(g, x, n, c, srv, sc, configure)
	mongo := mongoComponent(n)
	if mongo == nil || mongo.Get("start-db") == "0" {
		return
	}
	// PSMDB: LDAP logins with PLAIN through saslauthd.
	member := StepID(n.Name, mongo.Keyword, "initiate")
	if mongo.Get("replica-set") != "" && mongo.Get("master") != "" {
		member = StepID(n.Name, mongo.Keyword, "join")
	}
	primary := mongo.Get("replica-set") == "" || mongo.Get("master") == ""
	if c.Has("native") {
		mongoNativeLDAPStep(g, x, n, c, mongo, srv, sc, configure, member, primary)
		return
	}
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "mongodb"), Node: n.Name, Deps: []string{configure, member}, Timeout: 3 * time.Minute,
		Run: func(ctx context.Context) error {
			script := fmt.Sprintf(`mkdir -p /etc/sasl2
cat > /etc/saslauthd.conf <<'DBLAUNCH_SASL'
ldap_servers: ldap://%[1]s:389
ldap_search_base: ou=People,%[2]s
ldap_filter: (uid=%%u)
DBLAUNCH_SASL
printf 'pwcheck_method: saslauthd\nsaslauthd_path: /var/run/saslauthd/mux\nlog_level: 5\nmech_list: plain\n' > /etc/sasl2/mongodb.conf
[ -f /etc/sysconfig/saslauthd ] && sed -i 's/^MECH=.*/MECH=ldap/' /etc/sysconfig/saslauthd
if [ -f /etc/default/saslauthd ]; then sed -i -e 's/^MECHANISMS=.*/MECHANISMS="ldap"/' -e 's/^START=.*/START=yes/' -e 's#^OPTIONS=.*#OPTIONS="-c -m /var/run/saslauthd"#' /etc/default/saslauthd
  # Ubuntu 22.04 ships the file without START, and the init script then
  # exits 0 without starting the daemon.
  grep -q '^START=' /etc/default/saslauthd || echo START=yes >> /etc/default/saslauthd
  grep -q '^OPTIONS=' /etc/default/saslauthd || echo 'OPTIONS="-c -m /var/run/saslauthd"' >> /etc/default/saslauthd
fi
systemctl enable saslauthd >/dev/null 2>&1; systemctl restart saslauthd || { journalctl -u saslauthd --no-pager | tail -10; exit 1; }
chmod 755 /var/run/saslauthd
grep -q 'authenticationMechanisms' /etc/mongod.conf || printf 'setParameter:\n  authenticationMechanisms: PLAIN,SCRAM-SHA-1,SCRAM-SHA-256\n' >> /etc/mongod.conf
systemctl restart mongod
for i in $(seq 1 300); do mongosh --quiet --norc "mongodb://127.0.0.1:27017/?directConnection=true" --eval 'db.hello().ok' >/dev/null 2>&1 && break; sleep 0.1; done
`, srv, ldapBase)
			if primary {
				user, pass := mongo.Get("user"), mongo.Get("password")
				uri := mongoURI(user, pass)
				if rs := mongo.Get("replica-set"); rs != "" {
					// The restart above steps this primary down: write
					// through the replica set, to whichever member leads.
					uri = fmt.Sprintf("mongodb://%s:%s@%s:27017/admin?authSource=admin&replicaSet=%s", urlEscape(user), urlEscape(pass), n.Name, rs)
				}
				js := `for (let i = 0; i < 300 && !db.hello().isWritablePrimary; i++) sleep(100);
const ext = db.getSiblingDB("$external");
if (!ext.getUser("perconaro")) ext.createUser({user: "perconaro", roles: [{role: "read", db: "percona"}]});`
				script += mongosh(uri, js)
			}
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
}

// mongoNativeLDAPStep sets up PSMDB's own LDAP support
// (ldap-master:nodeN,native): mongod binds to the LDAP server itself, maps
// a login to uid=<login>,ou=People and takes its roles from the posix
// groups that list it. Group dbas (dba) is root, group developers
// (perconaro) reads the percona database.
func mongoNativeLDAPStep(g *engine.Graph, x *Ctx, n *plan.Node, c, mongo *plan.Component, srv string, sc *plan.Component, configure, member string, primary bool) {
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "mongodb"), Node: n.Name, Deps: []string{configure, member}, Timeout: 3 * time.Minute,
		Run: func(ctx context.Context) error {
			script := fmt.Sprintf(`if ! grep -q '^  ldap:' /etc/mongod.conf; then
cat > /tmp/dblaunch-ldap.yaml <<'DBLAUNCH_LDAP'
  ldap:
    servers: "%[1]s"
    transportSecurity: none
    bind:
      method: simple
      queryUser: "cn=ldapadm,%[2]s"
      queryPassword: %[3]s
    userToDNMapping: '[{match: "(.+)", substitution: "uid={0},ou=People,%[2]s"}]'
    authz:
      queryTemplate: "ou=Group,%[2]s??one?(memberUid={PROVIDED_USER})"
DBLAUNCH_LDAP
  awk '{print} /^security:/ {while ((getline l < "/tmp/dblaunch-ldap.yaml") > 0) print l}' /etc/mongod.conf > /tmp/mongod.conf.new
  cat /tmp/mongod.conf.new > /etc/mongod.conf; rm -f /tmp/mongod.conf.new /tmp/dblaunch-ldap.yaml
fi
grep -q 'authenticationMechanisms' /etc/mongod.conf || printf 'setParameter:\n  authenticationMechanisms: PLAIN,SCRAM-SHA-1,SCRAM-SHA-256\n' >> /etc/mongod.conf
systemctl restart mongod || { journalctl -u mongod --no-pager | tail -15; tail -20 /var/log/mongo/mongod.log /var/log/mongodb/mongod.log 2>/dev/null; exit 1; }
for i in $(seq 1 300); do mongosh --quiet --norc "mongodb://127.0.0.1:27017/?directConnection=true" --eval 'db.hello().ok' >/dev/null 2>&1 && break; sleep 0.1; done
`, srv, ldapBase, yamlQuote(sc.Get("password")))
			if primary {
				user, pass := mongo.Get("user"), mongo.Get("password")
				uri := mongoURI(user, pass)
				if rs := mongo.Get("replica-set"); rs != "" {
					uri = fmt.Sprintf("mongodb://%s:%s@%s:27017/admin?authSource=admin&replicaSet=%s", urlEscape(user), urlEscape(pass), n.Name, rs)
				}
				js := fmt.Sprintf(`for (let i = 0; i < 300 && !db.hello().isWritablePrimary; i++) sleep(100);
const a = db.getSiblingDB("admin");
const roles = {"cn=dbas,ou=Group,%[1]s": [{role: "root", db: "admin"}], "cn=developers,ou=Group,%[1]s": [{role: "read", db: "percona"}]};
for (const [r, inherit] of Object.entries(roles)) if (!a.getRole(r)) a.createRole({role: r, privileges: [], roles: inherit});`, ldapBase)
				script += mongosh(uri, js)
			}
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
}

func isPSOrPXC(kw string) bool { return kw == "percona-server" || isPXC(kw) }

// ldapSQLSteps lets dba log in to Percona Server, PXC and PostgreSQL with
// its LDAP password. Percona Server and PXC use the auth_pam plugin through
// sssd, as anydbver does; PostgreSQL uses its ldap method in pg_hba.conf.
func ldapSQLSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component, srv string, sc *plan.Component, configure string) {
	if my := componentOf(n, isPSOrPXC); my != nil && my.Get("start-db") != "0" {
		ready := StepID(n.Name, my.Keyword, "configure")
		if isPXC(my.Keyword) {
			// A joiner refuses SQL until Galera syncs it: verify waits.
			ready = StepID(n.Name, my.Keyword, "verify")
		}
		g.Add(engine.Step{
			ID: StepID(n.Name, c.Keyword, "mysql"), Node: n.Name, Timeout: 2 * time.Minute,
			Deps: []string{configure, ready},
			Run: func(ctx context.Context) error {
				_, err := x.Exec(ctx, n.Name, `printf 'auth required pam_sss.so\naccount required pam_sss.so\n' > /etc/pam.d/mysqld
mysql <<'DBLAUNCH_SQL'
SET sql_log_bin=0;
SET @have = (SELECT COUNT(*) FROM information_schema.PLUGINS WHERE PLUGIN_NAME = 'auth_pam');
SET @sql = IF(@have = 0, "INSTALL PLUGIN auth_pam SONAME 'auth_pam.so'", 'DO 0');
PREPARE s FROM @sql; EXECUTE s; DEALLOCATE PREPARE s;
CREATE USER IF NOT EXISTS 'dba'@'%' IDENTIFIED WITH auth_pam;
GRANT ALL PRIVILEGES ON *.* TO 'dba'@'%';
DBLAUNCH_SQL
`)
				return err
			},
		})
	}
	pg := componentOf(n, isPostgres)
	if pg == nil || pg.Get("start-db") == "0" || hasKeyword(n, "patroni") {
		return
	}
	writable := pg.Get("master") == "" || pg.Get("logical-db") != ""
	after := StepID(n.Name, pg.Keyword, "configure")
	if !writable {
		after = StepID(n.Name, pg.Keyword, "replicate")
	}
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "postgresql"), Node: n.Name, Timeout: 2 * time.Minute,
		Deps: []string{configure, after},
		Run: func(ctx context.Context) error {
			line := fmt.Sprintf(`host all dba 0.0.0.0/0 ldap ldapserver=%s ldapbasedn="ou=People,%s" ldapsearchattribute=uid`, srv, ldapBase)
			script := pgEnv(pgMajor(pg)) + fmt.Sprintf(`grep -qF %[1]s "$CONF/pg_hba.conf" || sed -i '1i %[2]s' "$CONF/pg_hba.conf"
`, shellQuote(line), strings.ReplaceAll(line, `"`, `\"`))
			if writable {
				script += psql(`SELECT 'CREATE ROLE dba LOGIN' WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'dba')\gexec
GRANT ALL ON DATABASE postgres TO dba;`)
			}
			script += psql("SELECT pg_reload_conf();")
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
}

func ldapClientChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	srv, sc := ldapServerOf(x, c)
	checks := []Check{{Name: "getent sees the LDAP users of " + srv, Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, "getent passwd dba | grep -q ':9999:' && getent passwd perconaro >/dev/null")
		return err
	}}}
	if my := componentOf(n, isPSOrPXC); my != nil && sc != nil && my.Get("start-db") != "0" {
		checks = append(checks, Check{Name: "dba logs in to MySQL with its LDAP password (auth_pam)", Run: func(ctx context.Context) error {
			_, err := x.Exec(ctx, n.Name, fmt.Sprintf(`mysql --no-defaults -h127.0.0.1 -udba -p%s --enable-cleartext-plugin -NBe 'SELECT CURRENT_USER()' 2>/dev/null | grep -qx 'dba@%%'`, shellQuote(sc.Get("password"))))
			return err
		}})
	}
	if pg := componentOf(n, isPostgres); pg != nil && sc != nil && pg.Get("start-db") != "0" && !hasKeyword(n, "patroni") {
		checks = append(checks, Check{Name: "dba logs in to PostgreSQL with its LDAP password", Run: func(ctx context.Context) error {
			_, err := x.Exec(ctx, n.Name, pgEnv(pgMajor(pg))+fmt.Sprintf(`PGPASSWORD=%s "$BIN/psql" -X -h 127.0.0.1 -U dba -d postgres -tAc 'SELECT current_user' | grep -qx dba`, shellQuote(sc.Get("password"))))
			return err
		}})
	}
	if mongo := mongoComponent(n); mongo != nil && sc != nil {
		checks = append(checks, Check{Name: "perconaro logs in to MongoDB with its LDAP password", Run: func(ctx context.Context) error {
			_, err := x.Exec(ctx, n.Name, fmt.Sprintf(`mongosh --quiet --norc "mongodb://127.0.0.1:27017/?directConnection=true" --authenticationMechanism PLAIN --authenticationDatabase '$external' -u perconaro -p %s --eval 'db.runCommand({connectionStatus: 1}).authInfo.authenticatedUsers[0].user' | grep -q perconaro`,
				shellQuote(sc.Get("password"))))
			return err
		}})
		if c.Has("native") {
			checks = append(checks, Check{Name: "dba logs in to MongoDB through native LDAP and is root through group dbas", Run: func(ctx context.Context) error {
				out, err := x.Exec(ctx, n.Name, fmt.Sprintf(`mongosh --quiet --norc "mongodb://127.0.0.1:27017/?directConnection=true" --authenticationMechanism PLAIN --authenticationDatabase '$external' -u dba -p %s --eval 'JSON.stringify(db.runCommand({connectionStatus: 1}).authInfo.authenticatedUserRoles) + " getCmdLineOpts=" + db.adminCommand({getCmdLineOpts: 1}).ok' 2>&1`,
					shellQuote(sc.Get("password"))))
				if err != nil {
					return err
				}
				if !strings.Contains(out, "cn=dbas,ou=Group") || !strings.Contains(out, "getCmdLineOpts=1") {
					return fmt.Errorf("dba is not root through group dbas: %s", strings.TrimSpace(out))
				}
				return nil
			}})
		}
	}
	return checks
}

// yamlQuote quotes s as a single-quoted YAML scalar.
func yamlQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
