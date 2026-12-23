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

// Barman, as in anydbver: `barman:source=nodeN` backs up the PostgreSQL
// server on nodeN, under the server name nodeN. method=rsync (default)
// takes rsync backups over SSH and receives WAL through archive_command;
// method=streaming-only uses pg_basebackup and pg_receivewal with a slot.
// Unlike anydbver, dblaunch hands out the SSH keys itself, keeps
// streaming_conninfo, and proves the setup with barman check and a backup.
func init() {
	register("barman", Recipe{Image: barmanImage, Steps: barmanSteps, Checks: barmanChecks})
}

func barmanSource(c *plan.Component) (string, *plan.Component) {
	src := c.Get("source")
	if src == "" || currentPlan == nil {
		return src, nil
	}
	return src, planPG(currentPlan, []string{src})
}

func barmanImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	if o.Family == images.FamilySUSE {
		return images.Install{}, fmt.Errorf("barman is not packaged for SUSE: use an EL, Debian or Ubuntu node")
	}
	pg := componentOf(n, isPostgres)
	if pg == nil {
		_, pg = barmanSource(c)
	}
	if pg == nil || pg.Release == nil {
		return images.Install{}, fmt.Errorf("barman needs source=nodeN pointing at a pg or ppg node")
	}
	maj := pgMajor(pg)
	// Client binaries of the server's major: pg_basebackup, pg_receivewal.
	client := "postgresql" + maj
	switch {
	case o.Family == images.FamilyDebian && pg.Keyword == "percona-postgresql":
		client = "percona-postgresql-client-" + maj
	case o.Family == images.FamilyDebian:
		client = "postgresql-client-" + maj
	case pg.Keyword == "percona-postgresql":
		client = "percona-postgresql" + maj
	}
	pkgs, repos := toolInstall(c, "barman", "barman-cli")
	in := images.Install{Repo: pg.Release.Repo, Repos: repos, Packages: append(pkgs, "file", client), EPEL: true,
		Post: []string{"mkdir -p /etc/barman.d"}}
	if o.Family == images.FamilyDebian {
		in.EPEL = false
	}
	return in, nil
}

func barmanSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	configure := StepID(n.Name, c.Keyword, "configure")
	src, pg := barmanSource(c)
	if src == "" {
		g.Add(engine.Step{ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)},
			Run: func(context.Context) error { return nil }}) // installed only, as anydbver does
		return
	}
	if pg == nil {
		g.Add(engine.Step{ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)},
			Run: func(context.Context) error { return fmt.Errorf("barman: no pg or ppg on %s", src) }})
		return
	}
	user, pass := c.Get("user"), c.Get("password")
	streaming := c.Get("method") == "streaming-only"
	maj := pgMajor(pg)
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Timeout: 5 * time.Minute,
		Deps: append([]string{BootStep(n.Name)}, readySteps(x, src)...),
		Run: func(ctx context.Context) error {
			conninfo := fmt.Sprintf("host=%s user=%s dbname=postgres password=%s", src, user, pass)
			conf := fmt.Sprintf("[%s]\ndescription = PostgreSQL on %s\nconninfo = %s\nimmediate_checkpoint = true\n", src, src, conninfo)
			bin := "$(ls -d /usr/pgsql-" + maj + "/bin /usr/lib/postgresql/" + maj + "/bin 2>/dev/null | head -1 || true)"
			if streaming {
				conf += fmt.Sprintf("streaming_conninfo = %s\nbackup_method = postgres\nstreaming_archiver = on\nslot_name = barman\ncreate_slot = auto\npath_prefix = DBLAUNCH_BIN\n", conninfo)
			} else {
				conf += fmt.Sprintf("ssh_command = ssh -o StrictHostKeyChecking=no postgres@%s\nbackup_method = rsync\nreuse_backup = link\narchiver = on\npath_prefix = DBLAUNCH_BIN\n", src)
			}
			script := fmt.Sprintf(`cat > /etc/barman.d/%[1]s.conf <<'DBLAUNCH_BARMAN'
%[2]sDBLAUNCH_BARMAN
sed -i "s#DBLAUNCH_BIN#%[3]s#" /etc/barman.d/%[1]s.conf
grep -qs '^\[barman\]' /etc/barman.conf || cat > /etc/barman.conf <<'DBLAUNCH_BARMAN_MAIN'
[barman]
barman_user = barman
configuration_files_directory = /etc/barman.d
barman_home = /var/lib/barman
log_file = /var/log/barman/barman.log
log_level = INFO
compression = gzip
DBLAUNCH_BARMAN_MAIN
mkdir -p /var/log/barman /var/lib/barman; chown barman: /var/log/barman /var/lib/barman
H=$(getent passwd barman | cut -d: -f6)
printf '*:*:*:%%s:%%s\n' %[4]s %[5]s > $H/.pgpass; chown barman: $H/.pgpass; chmod 600 $H/.pgpass
mkdir -p $H/.ssh; [ -f $H/.ssh/id_ed25519 ] || ssh-keygen -q -t ed25519 -N '' -f $H/.ssh/id_ed25519
printf 'Host *\n  StrictHostKeyChecking no\n  UserKnownHostsFile /dev/null\n  LogLevel ERROR\n' > $H/.ssh/config
chown -R barman: $H/.ssh; chmod 700 $H/.ssh; chmod 600 $H/.ssh/config
systemctl enable --now sshd 2>/dev/null || systemctl enable --now ssh
systemctl enable --now crond 2>/dev/null || systemctl enable --now cron 2>/dev/null || true
cat $H/.ssh/id_ed25519.pub
`, src, conf, bin, shellQuote(pgpassEsc(user)), shellQuote(pgpassEsc(pass)))
			barmanKey, err := x.Exec(ctx, n.Name, script)
			if err != nil {
				return err
			}
			barmanKey = strings.TrimSpace(barmanKey)
			if streaming {
				_, err = x.Exec(ctx, n.Name, fmt.Sprintf(`runuser -u barman -- barman receive-wal --create-slot %[1]s >/dev/null 2>&1 || true
runuser -u barman -- barman cron >/dev/null 2>&1`, src))
				return err
			}
			// rsync: barman reaches postgres@source over SSH, and the
			// source archives WAL to barman's incoming directory.
			pgKey, err := x.Exec(ctx, src, pgEnv(maj)+fmt.Sprintf(`H=$(getent passwd postgres | cut -d: -f6)
mkdir -p $H/.ssh
grep -qxF %[1]s $H/.ssh/authorized_keys 2>/dev/null || echo %[1]s >> $H/.ssh/authorized_keys
[ -f $H/.ssh/id_ed25519 ] || ssh-keygen -q -t ed25519 -N '' -f $H/.ssh/id_ed25519
printf 'Host *\n  StrictHostKeyChecking no\n  UserKnownHostsFile /dev/null\n  LogLevel ERROR\n' > $H/.ssh/config
chown -R postgres: $H/.ssh; chmod 700 $H/.ssh; chmod 600 $H/.ssh/authorized_keys $H/.ssh/config
systemctl enable --now sshd 2>/dev/null || systemctl enable --now ssh
cat $H/.ssh/id_ed25519.pub
`, shellQuote(barmanKey)))
			if err != nil {
				return err
			}
			pgKey = strings.TrimSpace(pgKey[strings.LastIndex(strings.TrimSpace(pgKey), "\n")+1:])
			incoming, err := x.Exec(ctx, n.Name, fmt.Sprintf(`H=$(getent passwd barman | cut -d: -f6)
grep -qxF %[1]s $H/.ssh/authorized_keys 2>/dev/null || echo %[1]s >> $H/.ssh/authorized_keys
chown barman: $H/.ssh/authorized_keys; chmod 600 $H/.ssh/authorized_keys
runuser -u barman -- barman cron >/dev/null 2>&1 || true
runuser -u barman -- barman show-server %[2]s | awk '$1=="incoming_wals_directory:"{print $2}'`, shellQuote(pgKey), src))
			if err != nil {
				return err
			}
			incoming = strings.TrimSpace(incoming)
			incoming = incoming[strings.LastIndex(incoming, "\n")+1:]
			if incoming == "" {
				return fmt.Errorf("barman show-server %s: no incoming_wals_directory", src)
			}
			if _, err := x.Exec(ctx, n.Name, "runuser -u barman -- mkdir -p "+shellQuote(incoming)); err != nil {
				return err
			}
			archive := fmt.Sprintf("rsync -a %%p barman@%s:%s/%%f", n.Name, incoming)
			restart := `systemctl restart "$SVC"`
			if sn := x.Node(src); sn != nil && hasKeyword(sn, "patroni") {
				// Patroni runs PostgreSQL there, not its systemd unit.
				restart = "patronictl -c /etc/patroni/patroni.yml restart " + shellQuote(patroniComponent(sn).Get("cluster")) + " " + shellQuote(src) + " --force >/dev/null"
			}
			_, err = x.Exec(ctx, src, pgEnv(maj)+psql(fmt.Sprintf("ALTER SYSTEM SET archive_mode = on;\nALTER SYSTEM SET archive_command = %s;", sqlString(archive)))+
				restart+`
for i in $(seq 1 600); do pg $BIN/pg_isready -q -h /var/run/postgresql && break; sleep 0.05; done
`)
			return err
		},
	})
}

func barmanChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	src := c.Get("source")
	if src == "" {
		return []Check{{Name: "barman is installed", Run: func(ctx context.Context) error {
			_, err := x.Exec(ctx, n.Name, "barman --version >/dev/null 2>&1")
			return err
		}}}
	}
	return []Check{{Name: "barman check passes and a backup of " + src + " completes", Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, fmt.Sprintf(`b() { runuser -u barman -- barman "$@"; }
b cron >/dev/null 2>&1 || true
# The system cron runs barman cron once a minute. Run it every second
# while the check waits for WAL, so archiving does not wait for the tick.
( while :; do b cron; sleep 1; done ) >/dev/null 2>&1 & cronloop=$!
trap 'kill $cronloop 2>/dev/null' EXIT
b switch-wal --force --archive --archive-timeout 60 %[1]s >/tmp/dblaunch-barman.log 2>&1 || { cat /tmp/dblaunch-barman.log; exit 1; }
b check %[1]s >/tmp/dblaunch-barman.log 2>&1 || { grep -i failed /tmp/dblaunch-barman.log; exit 1; }
b backup %[1]s >/tmp/dblaunch-barman.log 2>&1 || { tail -15 /tmp/dblaunch-barman.log; exit 1; }
# The backup ends in a WAL segment that only completes when WAL switches:
# with streaming, nothing else switches it.
for i in $(seq 1 60); do
  b show-backup %[1]s latest 2>/dev/null | grep -Eq 'Status *: *DONE' && break
  b switch-wal --force --archive --archive-timeout 20 %[1]s >/dev/null 2>&1 || true
  sleep 1
done
b show-backup %[1]s latest | grep -E 'Status *:' | grep -q DONE || { b list-backups %[1]s; exit 1; }`, src))
		return err
	}}}
}

// pgpassEsc escapes a .pgpass field.
func pgpassEsc(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), ":", `\:`)
}
