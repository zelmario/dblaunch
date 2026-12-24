package recipes

import (
	"context"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// Steps that add to mongod.conf after configure (LDAP, Kerberos) read
// the file, change it as YAML and write it back. Text edits with sed and
// awk depended on the file's indentation and on which sections it
// already had: an opts-file, or another step, changed both.

const mongoConfPath = "/etc/mongod.conf"

// editMongoConfText applies edit to a mongod.conf and returns the result.
func editMongoConfText(text string, edit func(conf map[string]any)) (string, error) {
	var conf map[string]any
	if err := yaml.Unmarshal([]byte(text), &conf); err != nil {
		return "", fmt.Errorf("%s: %w", mongoConfPath, err)
	}
	if conf == nil {
		conf = map[string]any{}
	}
	edit(conf)
	return marshalMongoYAML(conf)
}

// editMongoConf applies edit to a node's mongod.conf. It does not restart
// mongod.
func editMongoConf(ctx context.Context, x *Ctx, node string, edit func(conf map[string]any)) error {
	text, err := x.Exec(ctx, node, "cat "+mongoConfPath)
	if err != nil {
		return err
	}
	out, err := editMongoConfText(text, edit)
	if err != nil {
		return err
	}
	_, err = x.Exec(ctx, node, "cat > "+mongoConfPath+" <<'DBLAUNCH_CONF'\n"+out+"DBLAUNCH_CONF\n")
	return err
}

// mongoSection returns conf[key] as a map, adding it when it is missing.
func mongoSection(conf map[string]any, key string) map[string]any {
	if m, ok := conf[key].(map[string]any); ok {
		return m
	}
	m := map[string]any{}
	conf[key] = m
	return m
}

// addMongoAuthMechanisms adds mechanisms to
// setParameter.authenticationMechanisms. Without the parameter, mongod
// allows SCRAM, which dba needs, so the list starts from SCRAM.
func addMongoAuthMechanisms(conf map[string]any, mechs ...string) {
	sp := mongoSection(conf, "setParameter")
	var list []string
	if v, ok := sp["authenticationMechanisms"]; ok && v != nil {
		for _, m := range strings.Split(fmt.Sprint(v), ",") {
			if m = strings.TrimSpace(m); m != "" {
				list = append(list, m)
			}
		}
	} else {
		list = []string{"SCRAM-SHA-1", "SCRAM-SHA-256"}
	}
	for _, m := range mechs {
		have := false
		for _, l := range list {
			if l == m {
				have = true
			}
		}
		if !have {
			list = append(list, m)
		}
	}
	sp["authenticationMechanisms"] = strings.Join(list, ",")
}

// mongoShellFunc defines dblaunch_msh URI ARGS...: mongosh, or the legacy
// mongo shell where the server ships no mongosh (PSMDB 4.4 and 5.0 on
// some systems). mongosh gets directConnection, so it stays on this
// member; the legacy shell rejects the option and connects directly
// anyway.
const mongoShellFunc = `dblaunch_msh() {
  local u=$1; shift
  if command -v mongosh >/dev/null; then
    case $u in *\?*) u="$u&directConnection=true" ;; *) u="$u?directConnection=true" ;; esac
    mongosh --quiet --norc "$u" "$@"
  else
    mongo --quiet --norc "$u" "$@"
  fi
}
`

// mongoRestartScript restarts mongod and waits until it answers.
const mongoRestartScript = mongoShellFunc + `systemctl daemon-reload
systemctl restart mongod || { journalctl -u mongod --no-pager | tail -15; tail -20 /var/log/mongo/mongod.log /var/log/mongodb/mongod.log 2>/dev/null; exit 1; }
for i in $(seq 1 300); do dblaunch_msh mongodb://127.0.0.1:27017/ --eval 'db.hello().ok' >/dev/null 2>&1 && break; sleep 0.1; done
dblaunch_msh mongodb://127.0.0.1:27017/ --eval 'db.hello().ok' >/dev/null 2>&1 || { echo "mongod does not answer after the restart"; tail -20 /var/log/mongo/mongod.log /var/log/mongodb/mongod.log 2>/dev/null; exit 1; }
`

// mongoCommunityAuth is the error for LDAP or Kerberos on MongoDB
// Community: LDAP (PLAIN through saslauthd, or native) and Kerberos
// (GSSAPI) are MongoDB Enterprise features, which PSMDB includes.
func mongoCommunityAuth(feature string) error {
	return fmt.Errorf("MongoDB Community has no %s authentication: use psmdb (Percona Server for MongoDB) for it", feature)
}
