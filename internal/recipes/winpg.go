package recipes

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/keywords"
	"github.com/zelmario/dblaunch/internal/plan"
	"github.com/zelmario/dblaunch/internal/windows"
)

// WindowsRecipe deploys a keyword on a Windows node (os:win2022).
type WindowsRecipe struct {
	// Disk returns the product installed into a cached disk, named like
	// postgresql-17.12-1, and the PowerShell script that installs it.
	Disk func(ctx context.Context, c *plan.Component) (product, script string, err error)
	// Steps configure the node after it boots from its copy of the disk.
	Steps  func(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component)
	Checks func(x *Ctx, n *plan.Node, c *plan.Component) []Check
}

var winRegistry = map[string]WindowsRecipe{
	"postgresql": {Disk: winPGDisk, Steps: winPGSteps, Checks: winPGChecks},
}

// LookupWindows returns the Windows recipe of a keyword.
func LookupWindows(keyword string) (WindowsRecipe, bool) {
	r, ok := winRegistry[keyword]
	return r, ok
}

// PS runs a PowerShell script on a Windows node.
func (x *Ctx) PS(ctx context.Context, n, script string) (string, error) {
	if x.exec != nil {
		return x.exec(ctx, n, script)
	}
	return windows.PS(ctx, x.Container(n), script)
}

// nodeIP returns a container's address on the namespace network.
func (x *Ctx) nodeIP(ctx context.Context, n string) (string, error) {
	out, err := docker.Run(ctx, "inspect", "-f", `{{with index .NetworkSettings.Networks "`+x.Scope.Network()+`"}}{{.IPAddress}}{{end}}`, x.Container(n))
	if err != nil {
		return "", err
	}
	ip := strings.TrimSpace(out)
	if ip == "" {
		return "", fmt.Errorf("%s has no address on %s", n, x.Scope.Network())
	}
	return ip, nil
}

// pgVersion is the PostgreSQL version of a component without the package
// release: 17.12 for 17.12-2.
func pgVersion(c *plan.Component) string {
	v := c.Spec
	if c.Release != nil {
		v = c.Release.Version
	}
	v, _, _ = strings.Cut(v, "-")
	return v
}

var edbBuilds sync.Map

// EDBBuild returns the EDB installer build of a PostgreSQL version, the 1
// of 17.12-1: the newest that EDB publishes.
func EDBBuild(ctx context.Context, version string) (string, error) {
	if b, ok := edbBuilds.Load(version); ok {
		return b.(string), nil
	}
	// EDB republishes a version as -2, -3...: take the last of the run.
	found, reached := 0, false
	for b := 1; b <= 20; b++ {
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		req, _ := http.NewRequestWithContext(cctx, http.MethodHead, edbURL(fmt.Sprintf("%s-%d", version, b)), nil)
		resp, err := http.DefaultClient.Do(req)
		cancel()
		if err != nil {
			break
		}
		resp.Body.Close()
		reached = true
		if resp.StatusCode != http.StatusOK {
			break
		}
		found = b
	}
	if found > 0 {
		s := fmt.Sprint(found)
		edbBuilds.Store(version, s)
		return s, nil
	}
	if !reached {
		return "", fmt.Errorf("get.enterprisedb.com cannot be reached: the Windows installer of PostgreSQL %s comes from there", version)
	}
	return "", fmt.Errorf("EDB publishes no Windows installer for PostgreSQL %s", version)
}

func edbURL(v string) string {
	return "https://get.enterprisedb.com/postgresql/postgresql-" + v + "-windows-x64.exe"
}

// winPGHome is where the EDB installer puts a major version.
func winPGHome(c *plan.Component) string {
	return `C:\Program Files\PostgreSQL\` + pgMajor(c)
}

func winPGService(c *plan.Component) string { return "postgresql-x64-" + pgMajor(c) }

func psString(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func winPGDisk(ctx context.Context, c *plan.Component) (string, string, error) {
	v := pgVersion(c)
	b, err := EDBBuild(ctx, v)
	if err != nil {
		return "", "", err
	}
	full := v + "-" + b
	pg := winPGHome(c)
	script := `$exe = 'C:\Windows\Temp\postgresql.exe'
Invoke-WebRequest ` + psString(edbURL(full)) + ` -OutFile $exe
AsSystem $exe '--mode unattended --unattendedmodeui none --superpassword ` + keywords.DefaultPassword + ` --serverport 5432 --disable-components stackbuilder'
Remove-Item $exe
$pg = ` + psString(pg) + `
Add-Content -Encoding ascii "$pg\data\postgresql.conf" "listen_addresses = '*'"
Add-Content -Encoding ascii "$pg\data\pg_hba.conf" 'host all all 0.0.0.0/0 scram-sha-256'
Add-Content -Encoding ascii "$pg\data\pg_hba.conf" 'host replication all 0.0.0.0/0 scram-sha-256'
$path = [Environment]::GetEnvironmentVariable('Path', 'Machine')
[Environment]::SetEnvironmentVariable('Path', "$path;$pg\bin", 'Machine')
[Environment]::SetEnvironmentVariable('PGUSER', 'postgres', 'Machine')
Restart-Service ` + winPGService(c) + `
$env:PGPASSWORD = '` + keywords.DefaultPassword + `'
Native "$pg\bin\psql.exe" -h 127.0.0.1 -U postgres -w -tAc 'select version()'
`
	return "postgresql-" + full, script, nil
}

func winPGSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	id := StepID(n.Name, c.Keyword, "configure")
	deps := []string{BootStep(n.Name)}
	src := c.Get("master")
	if src != "" {
		deps = append(deps, StepID(src, "postgresql", "configure"))
	}
	pass := c.Get("password")
	g.Add(engine.Step{ID: id, Node: n.Name, Deps: deps, Timeout: 15 * time.Minute, Run: func(ctx context.Context) error {
		pg := winPGHome(c)
		var b strings.Builder
		b.WriteString("$pg = " + psString(pg) + "\n$env:PGPASSWORD = " + psString(pass) + "\n")
		if src != "" {
			ip, err := x.nodeIP(ctx, src)
			if err != nil {
				return err
			}
			// A physical copy of the source: its settings and logins too.
			b.WriteString(`Stop-Service ` + winPGService(c) + `
Remove-Item -Recurse -Force "$pg\data"
Native "$pg\bin\pg_basebackup.exe" -h ` + ip + ` -U postgres -D "$pg\data" -R -X stream -c fast -w
icacls "$pg\data" /grant 'NT AUTHORITY\NetworkService:(OI)(CI)F' /T /Q | Out-Null
Start-Service ` + winPGService(c) + "\n")
		} else if pass != keywords.DefaultPassword {
			b.WriteString(`$env:PGPASSWORD = '` + keywords.DefaultPassword + `'
Native "$pg\bin\psql.exe" -h 127.0.0.1 -U postgres -w -tAc ` + psString("ALTER USER postgres PASSWORD "+sqlString(pass)) + `
$env:PGPASSWORD = ` + psString(pass) + "\n")
		}
		// psql in dblaunch exec logs in without a prompt.
		b.WriteString("[Environment]::SetEnvironmentVariable('PGPASSWORD', " + psString(pass) + ", 'Machine')\n")
		if u := c.Get("sql"); u != "" && src == "" {
			b.WriteString(`Invoke-WebRequest ` + psString(u) + ` -OutFile C:\Windows\Temp\dblaunch.sql
Native "$pg\bin\psql.exe" -h 127.0.0.1 -U postgres -w -v ON_ERROR_STOP=1 -f C:\Windows\Temp\dblaunch.sql
`)
		}
		_, err := x.PS(ctx, n.Name, b.String())
		return err
	}})
}

func winPGChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	pg, pass, v := winPGHome(c), c.Get("password"), pgVersion(c)
	query := func(ctx context.Context, sql string) (string, error) {
		out, err := x.PS(ctx, n.Name, "$env:PGPASSWORD = "+psString(pass)+"\nNative "+psString(pg+`\bin\psql.exe`)+" -h 127.0.0.1 -U postgres -w -tAc "+psString(sql))
		return strings.TrimSpace(out), err
	}
	checks := []Check{{Name: "PostgreSQL " + v + " for Windows answers", Run: func(ctx context.Context) error {
		out, err := query(ctx, "select version()")
		if err != nil {
			return err
		}
		if !strings.HasPrefix(out, "PostgreSQL "+v+" ") || !strings.Contains(out, "windows") {
			return fmt.Errorf("the server reports %q, not PostgreSQL %s for Windows", out, v)
		}
		return nil
	}}}
	if src := c.Get("master"); src != "" {
		checks = append(checks, Check{Name: n.Name + " streams from " + src, Run: func(ctx context.Context) error {
			return waitFor(ctx, time.Minute, 2*time.Second, func(ctx context.Context) (bool, string, error) {
				out, err := query(ctx, "select pg_is_in_recovery()::text || ' ' || coalesce((select status from pg_stat_wal_receiver), 'no receiver')")
				if err != nil {
					return false, "", err
				}
				return out == "true streaming", out, nil
			})
		}})
	}
	return checks
}
