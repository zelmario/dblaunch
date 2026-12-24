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

// Transparent Data Encryption with pg_tde, Percona PostgreSQL 17 and later.
//
//	tde (or tde=file)  a global key provider in a keyring file
//	tde=vault          a global key provider in HashiCorp Vault on the node
//	tde-wal            WAL encryption as well (pg_tde.wal_encrypt = on)
//
// The extension exists in postgres and template1 and a default key is
// set, so CREATE TABLE ... USING tde_heap works right after the deploy.
// A replica with tde gets its source's keyring and copies it with
// pg_tde_basebackup, so encrypted replicas work too.

const (
	tdeProvider = "dblaunch-keys"
	tdeKey      = "dblaunch-key"
	tdeWALKey   = "dblaunch-wal-key"
	tdeDir      = "dblaunch-tde" // under the postgres home, outside the data directory
	tdeVaultVer = "1.21.1"
)

func pgTDE(c *plan.Component) string {
	if !c.Has("tde") {
		return ""
	}
	if v := c.Get("tde"); v != "" {
		return v
	}
	return "file"
}

// pgTDECheck rejects what pg_tde cannot do.
func pgTDECheck(c *plan.Component) error {
	mode := pgTDE(c)
	switch {
	case mode == "":
		return nil
	case c.Keyword != "percona-postgresql":
		return fmt.Errorf("tde needs Percona PostgreSQL (ppg): pg_tde is not in community PostgreSQL")
	case !atLeast(pgMajor(c), "17"):
		return fmt.Errorf("tde needs Percona PostgreSQL 17 or later, got %s", pgMajor(c))
	case mode != "file" && mode != "vault":
		return fmt.Errorf("tde=%s: use tde (a keyring file) or tde=vault", mode)
	}
	return nil
}

// pgTDEPackages returns the pg_tde packages, and Vault's tools, to install.
func pgTDEPackages(c *plan.Component, o images.OS) []string {
	if pgTDE(c) == "" {
		return nil
	}
	maj := pgMajor(c)
	pkgs := []string{"percona-pg_tde" + maj}
	if o.Family == images.FamilyDebian {
		pkgs = []string{"percona-pg-tde" + maj, "percona-pg-tde" + maj + "-client"}
	}
	if pgTDE(c) == "vault" {
		pkgs = append(pkgs, "unzip")
	}
	return pkgs
}

// pgTDEPost installs Vault in the image for tde=vault.
func pgTDEPost(c *plan.Component) []string {
	if pgTDE(c) != "vault" {
		return nil
	}
	return []string{fmt.Sprintf(`a=amd64; [ "$(uname -m)" = aarch64 ] && a=arm64; `+
		`curl -fsSL -o /tmp/vault.zip https://releases.hashicorp.com/vault/%[1]s/vault_%[1]s_linux_$a.zip && `+
		`unzip -oq /tmp/vault.zip vault -d /usr/local/bin && rm -f /tmp/vault.zip && /usr/local/bin/vault version`, tdeVaultVer)}
}

// pgTDEConf is the configuration the server needs from its first start.
func pgTDEConf(c *plan.Component) []string {
	if pgTDE(c) == "" {
		return nil
	}
	return []string{"pg_tde"}
}

// pgTDEVaultScript starts a Vault with file storage on the node, unsealed
// at every start by its unit, with a kv-v2 mount and a token for pg_tde.
const pgTDEVaultScript = `mkdir -p /etc/vault.d /var/lib/vault
cat > /etc/vault.d/vault.hcl <<'DBLAUNCH_VAULT'
storage "file" { path = "/var/lib/vault" }
listener "tcp" {
  address = "127.0.0.1:8200"
  tls_disable = 1
}
disable_mlock = true
ui = false
DBLAUNCH_VAULT
cat > /usr/local/bin/dblaunch-vault-unseal <<'DBLAUNCH_UNSEAL'
#!/bin/sh
export VAULT_ADDR=http://127.0.0.1:8200
for i in $(seq 1 100); do vault status >/dev/null 2>&1; [ $? -ne 1 ] && break; sleep 0.1; done
[ -f /etc/vault.d/unseal-key ] && vault operator unseal "$(cat /etc/vault.d/unseal-key)" >/dev/null
exit 0
DBLAUNCH_UNSEAL
chmod 755 /usr/local/bin/dblaunch-vault-unseal
cat > /etc/systemd/system/vault.service <<'DBLAUNCH_UNIT'
[Unit]
Description=HashiCorp Vault for pg_tde (dblaunch)
After=network.target
[Service]
ExecStart=/usr/local/bin/vault server -config=/etc/vault.d/vault.hcl
ExecStartPost=/usr/local/bin/dblaunch-vault-unseal
Restart=on-failure
[Install]
WantedBy=multi-user.target
DBLAUNCH_UNIT
systemctl daemon-reload
systemctl enable --now vault >/dev/null 2>&1 || { journalctl -u vault --no-pager | tail -20; exit 1; }
export VAULT_ADDR=http://127.0.0.1:8200
if [ ! -f /etc/vault.d/init.json ]; then
  # vault status exits 2 while sealed and 1 while it does not answer.
  for i in $(seq 1 100); do rc=0; vault status >/dev/null 2>&1 || rc=$?; [ $rc -ne 1 ] && break; sleep 0.1; done
  vault operator init -key-shares=1 -key-threshold=1 -format=json > /etc/vault.d/init.json
  sed -n 's/.*"unseal_keys_b64": *\[ *"\([^"]*\)".*/\1/p' /etc/vault.d/init.json | head -1 > /etc/vault.d/unseal-key
  [ -s /etc/vault.d/unseal-key ] || tr -d '\n ' < /etc/vault.d/init.json | sed -n 's/.*"unseal_keys_b64":\["\([^"]*\)".*/\1/p' > /etc/vault.d/unseal-key
  chmod 600 /etc/vault.d/init.json /etc/vault.d/unseal-key
  vault operator unseal "$(cat /etc/vault.d/unseal-key)" >/dev/null
  export VAULT_TOKEN=$(tr -d '\n ' < /etc/vault.d/init.json | sed -n 's/.*"root_token":"\([^"]*\)".*/\1/p')
  vault secrets enable -path=tde -version=2 kv >/dev/null
  printf 'path "tde/data/*" { capabilities = ["read", "create", "update", "list"] }\npath "tde/metadata/*" { capabilities = ["read", "list"] }\npath "sys/mounts/*" { capabilities = ["read"] }\n' | vault policy write tde-policy - >/dev/null
  vault token create -policy=tde-policy -period=768h -field=token > "$KEYS/vault-token"
  chown postgres: "$KEYS/vault-token"; chmod 600 "$KEYS/vault-token"
fi
`

// pgTDESetup returns the script that creates the extension, the key
// provider and the keys on a primary, and turns on WAL encryption.
func pgTDESetup(c *plan.Component, restart string) string {
	mode := pgTDE(c)
	var b strings.Builder
	b.WriteString(pgEnv(pgMajor(c)))
	b.WriteString("KEYS=\"$PGH/" + tdeDir + "\"; mkdir -p \"$KEYS\"; chown postgres: \"$KEYS\"; chmod 700 \"$KEYS\"\n")
	if mode == "vault" {
		b.WriteString(pgTDEVaultScript)
	}
	provider := fmt.Sprintf("SELECT pg_tde_add_global_key_provider_file('%s', '$KEYS/keyring.per')", tdeProvider)
	if mode == "vault" {
		provider = fmt.Sprintf("SELECT pg_tde_add_global_key_provider_vault_v2('%s', 'http://127.0.0.1:8200', 'tde', '$KEYS/vault-token', NULL)", tdeProvider)
	}
	fmt.Fprintf(&b, `if ! pg $BIN/psql -X -tAq -h /var/run/postgresql -c "SELECT 1 FROM pg_extension WHERE extname = 'pg_tde'" | grep -q 1; then
pg $BIN/psql -X -q -v ON_ERROR_STOP=1 -h /var/run/postgresql -d template1 -c 'CREATE EXTENSION IF NOT EXISTS pg_tde'
pg $BIN/psql -X -q -v ON_ERROR_STOP=1 -h /var/run/postgresql <<DBLAUNCH_SQL
CREATE EXTENSION IF NOT EXISTS pg_tde;
%s;
SELECT pg_tde_create_key_using_global_key_provider('%s', '%s');
SELECT pg_tde_set_default_key_using_global_key_provider('%s', '%s');
DBLAUNCH_SQL
fi
`, provider, tdeKey, tdeProvider, tdeKey, tdeProvider)
	if c.Has("tde-wal") {
		fmt.Fprintf(&b, `if [ "$(pg $BIN/psql -X -tAq -h /var/run/postgresql -c 'SHOW pg_tde.wal_encrypt')" != on ]; then
pg $BIN/psql -X -q -v ON_ERROR_STOP=1 -h /var/run/postgresql <<DBLAUNCH_SQL
SELECT pg_tde_create_key_using_global_key_provider('%s', '%s') WHERE NOT EXISTS (SELECT 1 FROM pg_tde_server_key_info() WHERE key_name = '%s');
SELECT pg_tde_set_server_key_using_global_key_provider('%s', '%s');
ALTER SYSTEM SET pg_tde.wal_encrypt = on;
DBLAUNCH_SQL
%s
for i in $(seq 1 600); do pg $BIN/pg_isready -q -h /var/run/postgresql && break; sleep 0.05; done
fi
`, tdeWALKey, tdeProvider, tdeWALKey, tdeWALKey, tdeProvider, restart)
	}
	return b.String()
}

// pgTDESteps adds the key setup of a writable server, after it starts: a
// primary, a logical subscriber (its own primary), or the first node of a
// Patroni cluster. Physical replicas get their source's keys instead.
func pgTDESteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component, after string) {
	if pgTDE(c) == "" || !pgWritable(x, n, c) {
		return
	}
	restart := `systemctl restart "$SVC" || { systemctl status "$SVC" --no-pager -l | tail -20; exit 1; }`
	patroni := hasKeyword(n, "patroni")
	if patroni {
		// Patroni owns the server: restart it through Patroni, and wait
		// until it leads again.
		restart = fmt.Sprintf(`runuser -u postgres -- patronictl -c /etc/patroni/patroni.yml restart %[1]s %[2]s --force >/dev/null
for i in $(seq 1 600); do curl -m 15 -sf -o /dev/null http://127.0.0.1:8008/primary && break; sleep 0.1; done`, shellQuote(patroniScope(x, n.Name)), n.Name)
	}
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "tde"), Node: n.Name, Deps: []string{after}, Timeout: 3 * time.Minute,
		Run: func(ctx context.Context) error {
			if patroni {
				leader, err := patroniLeader(ctx, x, n.Name)
				if err != nil {
					return err
				}
				if leader != n.Name {
					// A rerun after a failover: the keys were set up when
					// this node led, and it is a read-only standby now.
					// The leader takes the check table's write.
					return pgTDEVerify(ctx, x, leader, c, true)
				}
			}
			if _, err := x.Exec(ctx, n.Name, pgTDESetup(c, restart)); err != nil {
				return err
			}
			// The check table exists before any replica copies this node.
			return pgTDEVerify(ctx, x, n.Name, c, true)
		},
	})
}

// pgTDEVerifyNode proves pg_tde works on a node: the server that takes
// the writes (the current Patroni leader after a failover) creates the
// check table, and a read-only node sees it encrypted once it replicates.
func pgTDEVerifyNode(ctx context.Context, x *Ctx, n *plan.Node, c *plan.Component) error {
	writer := n.Name
	if hasKeyword(n, "patroni") || !pgWritable(x, n, c) {
		w, err := pgWriter(ctx, x, n.Name)
		if err != nil {
			return err
		}
		writer = w
	}
	if writer == n.Name {
		return pgTDEVerify(ctx, x, n.Name, c, true)
	}
	if wc := pgComponent(x.Node(writer)); wc != nil && pgTDE(wc) != "" {
		if err := pgTDEVerify(ctx, x, writer, wc, true); err != nil {
			return fmt.Errorf("%s: %w", writer, err)
		}
	}
	return waitFor(ctx, 30*time.Second, 200*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		if err := pgTDEVerify(ctx, x, n.Name, c, false); err != nil {
			return false, err.Error(), nil
		}
		return true, "", nil
	})
}

// pgTDECopyKeys copies the source's key material to a replica, so the
// replica can read what pg_tde encrypted on the source.
func pgTDECopyKeys(ctx context.Context, x *Ctx, src, replica string, c *plan.Component) error {
	maj := pgMajor(c)
	out, err := x.Exec(ctx, src, pgEnv(maj)+`cd "$PGH"
l=`+tdeDir+`
for f in /etc/vault.d /var/lib/vault /etc/systemd/system/vault.service /usr/local/bin/dblaunch-vault-unseal; do [ -e $f ] && l="$l $f"; done
tar -cf - $l 2>/dev/null | base64 -w0`)
	if err != nil {
		return fmt.Errorf("%s: reading pg_tde keys: %w", src, err)
	}
	script := pgEnv(maj) + `cd "$PGH" && base64 -d <<'DBLAUNCH_KEYS' | tar -xpf - -C "$PGH"
` + strings.TrimSpace(out) + `
DBLAUNCH_KEYS
# Vault, when the source runs one, runs here too with the same data.
if [ -d "$PGH/etc/vault.d" ]; then
  cp -a "$PGH/etc/vault.d" /etc/ && cp -a "$PGH/var/lib/vault" /var/lib/ && cp -a "$PGH/etc/systemd/system/vault.service" /etc/systemd/system/ && cp -a "$PGH/usr/local/bin/dblaunch-vault-unseal" /usr/local/bin/
  rm -rf "$PGH/etc" "$PGH/var" "$PGH/usr"
  systemctl daemon-reload; systemctl enable --now vault >/dev/null 2>&1
fi
chown -R postgres: "$PGH/` + tdeDir + `"
`
	_, err = x.Exec(ctx, replica, script)
	return err
}

// pgTDEVerify proves a tde_heap table is encrypted on the node, and that
// WAL encryption is on when asked.
func pgTDEVerify(ctx context.Context, x *Ctx, node string, c *plan.Component, write bool) error {
	sql := "SELECT pg_tde_is_encrypted('dblaunch_tde_check');"
	if write {
		sql = "CREATE TABLE IF NOT EXISTS dblaunch_tde_check (id int) USING tde_heap;\n" + sql
	}
	out, err := x.Exec(ctx, node, pgEnv(pgMajor(c))+psql(sql))
	if err != nil {
		return err
	}
	if !strings.HasSuffix(strings.TrimSpace(out), "t") {
		return fmt.Errorf("a tde_heap table is not encrypted: %q", strings.TrimSpace(out))
	}
	if c.Has("tde-wal") {
		out, err := x.Exec(ctx, node, pgEnv(pgMajor(c))+psql("SHOW pg_tde.wal_encrypt"))
		if err != nil {
			return err
		}
		if strings.TrimSpace(out) != "on" {
			return fmt.Errorf("pg_tde.wal_encrypt is %q, want on", strings.TrimSpace(out))
		}
	}
	return nil
}
