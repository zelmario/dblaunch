// Package windows runs Windows Server nodes. Each node is a KVM virtual
// machine inside a container, with the dockur/windows image
// (https://github.com/dockur/windows) doing the QEMU side. dbLaunch
// installs Windows once from Microsoft's evaluation ISO into a cached disk,
// installs each product once into a copy of it, and gives every node its
// own copy of that disk: a node boots in seconds, not the 12 minutes an
// install takes.
//
// Commands reach a node over SSH with a key of this host, as PowerShell.
package windows

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/zelmario/dblaunch/internal/docker"
)

// Image runs the virtual machine. Pinned: its storage layout is what the
// cached disks are made of.
const Image = "dockurr/windows:6.06"

// User and Password are the Windows administrator dbLaunch creates, the
// same login as every other dbLaunch node.
const (
	User     = "dba"
	Password = "secret"
)

// DataDir is where dbLaunch keeps its files (the SSH key). The CLI sets it.
var DataDir string

// Version is a Windows release dbLaunch deploys.
type Version struct {
	Name   string // os: value, win2022
	Dockur string // dockur's VERSION for the evaluation ISO
	Title  string
}

var versions = map[string]Version{
	"win2022": {Name: "win2022", Dockur: "2022", Title: "Windows Server 2022"},
}

// Lookup returns a Windows release by its os: name.
func Lookup(name string) (Version, bool) {
	v, ok := versions[name]
	return v, ok
}

// IsWindows reports whether an OS name is a Windows release.
func IsWindows(name string) bool {
	_, ok := versions[name]
	return ok
}

// Ports a node publishes on 127.0.0.1 of this host: SSH, Remote Desktop,
// and the screen in a browser.
const (
	PortSSH = "22"
	PortRDP = "3389"
	PortWeb = "8006"
)

// RunArgs are the docker run arguments of a Windows virtual machine with
// its disk in volume vol. memory is the guest RAM ("4G").
func RunArgs(v Version, vol, memory string) (env, args []string) {
	if memory == "" {
		memory = "4G"
	}
	env = []string{"VERSION=" + v.Dockur, "RAM_SIZE=" + strings.ToUpper(memory), "CPU_CORES=2",
		"DISK_SIZE=64G", "USERNAME=" + User, "PASSWORD=" + Password}
	args = []string{"--device", "/dev/kvm", "--device", "/dev/net/tun", "--cap-add", "NET_ADMIN",
		"--stop-timeout", "120", "-v", vol + ":/storage"}
	for _, p := range []string{PortSSH, PortRDP, PortWeb} {
		args = append(args, "-p", "127.0.0.1::"+p)
	}
	return env, args
}

// KeyPath is the private key that logs in to every Windows node of this
// host.
func KeyPath() string { return filepath.Join(DataDir, "windows", "id_ed25519") }

// EnsureKey creates the SSH key when it is missing and returns the public
// key.
func EnsureKey(ctx context.Context) (string, error) {
	k := KeyPath()
	if _, err := os.Stat(k); err != nil {
		if err := os.MkdirAll(filepath.Dir(k), 0o700); err != nil {
			return "", err
		}
		out, err := exec.CommandContext(ctx, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "dblaunch", "-f", k).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("ssh-keygen: %v: %s", err, strings.TrimSpace(string(out)))
		}
	}
	pub, err := os.ReadFile(k + ".pub")
	return strings.TrimSpace(string(pub)), err
}

// HostReady reports what this host lacks to run Windows nodes: KVM on the
// Docker host, and ssh and ssh-keygen here.
func HostReady(ctx context.Context) error {
	for _, b := range []string{"ssh", "ssh-keygen"} {
		if _, err := exec.LookPath(b); err != nil {
			return fmt.Errorf("Windows nodes need %s on this host (the OpenSSH client)", b)
		}
	}
	if _, err := docker.Run(ctx, "image", "inspect", Image); err != nil {
		if _, err := docker.Run(ctx, "pull", "-q", Image); err != nil {
			return fmt.Errorf("pulling %s: %v", Image, err)
		}
	}
	if _, err := docker.Run(ctx, "run", "--rm", "--device", "/dev/kvm", "--entrypoint", "true", Image); err != nil {
		return fmt.Errorf("Windows nodes need KVM (/dev/kvm) on the Docker host: they run as virtual machines. Docker Desktop on a Mac has none")
	}
	return nil
}

// Published returns the host address of a container port published on
// 127.0.0.1, such as 127.0.0.1:49153.
func Published(ctx context.Context, container, port string) (string, error) {
	out, err := docker.Run(ctx, "port", container, port+"/tcp")
	if err != nil {
		return "", err
	}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.HasPrefix(l, "127.0.0.1:") {
			return l, nil
		}
	}
	return "", fmt.Errorf("%s does not publish port %s", container, port)
}

func sshArgs(addr string) []string {
	host, port, _ := strings.Cut(addr, ":")
	return []string{"-i", KeyPath(), "-p", port, "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR", "-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=15", User + "@" + host}
}

// prelude makes a PowerShell script stop at the first error, from a
// cmdlet or (through Native) from a program, and exit 1 with it.
const prelude = `$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
# The parameter name must not start like a flag of the programs run.
function Native([string]$NativeProgramPath) {
  & $NativeProgramPath @args
  if ($LASTEXITCODE -ne 0) { throw "$NativeProgramPath exited with $LASTEXITCODE" }
}
# AsSystem runs an installer as SYSTEM through a scheduled task. Run from
# an SSH session, installers such as EDB's fail with "Error writing file"
# in their temporary folder.
function AsSystem([string]$Program, [string]$Arguments) {
  $a = New-ScheduledTaskAction -Execute $Program -Argument $Arguments
  Register-ScheduledTask -TaskName dblaunch-install -Action $a -User SYSTEM -RunLevel Highest -Force | Out-Null
  Start-ScheduledTask -TaskName dblaunch-install
  Start-Sleep 2
  while ((Get-ScheduledTask -TaskName dblaunch-install).State -eq 'Running') { Start-Sleep 2 }
  $r = (Get-ScheduledTaskInfo -TaskName dblaunch-install).LastTaskResult
  Unregister-ScheduledTask -TaskName dblaunch-install -Confirm:$false
  if ($r -ne 0) { throw "$Program exited with $r" }
}
`

// Encode returns the -EncodedCommand form of a PowerShell script: no
// quoting survives cmd.exe, ssh and PowerShell in between otherwise.
func Encode(script string) string {
	return encodeRaw(prelude + "try {\n" + script + "\n} catch { [Console]::Error.WriteLine($_.ToString()); exit 1 }\n")
}

func encodeRaw(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, 2*len(u))
	for i, r := range u {
		b[2*i], b[2*i+1] = byte(r), byte(r>>8)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// execScript runs a command the way a shell would: errors as plain text
// on stderr (PowerShell writes CLIXML when stderr is not a console), no
// progress bars, and exit 1 after a cmdlet error, or a program's own code.
func execScript(command []string) string {
	return `$ProgressPreference = 'SilentlyContinue'
$dblaunchFailed = $false
& {
` + CommandLine(command) + `
} 2>&1 | ForEach-Object {
  if ($_ -is [System.Management.Automation.ErrorRecord]) {
    [Console]::Error.WriteLine($_.ToString())
    $script:dblaunchFailed = $true
  } else { $_ }
} | Out-Default
if ($LASTEXITCODE) { exit $LASTEXITCODE }
if ($dblaunchFailed) { exit 1 }
`
}

// CommandLine turns the arguments of dblaunch exec into a PowerShell
// command. One argument is a script as typed ("Get-Service | Select
// Name"); several are a program and its arguments, each quoted when
// PowerShell would read it otherwise (psql -c "select count(*) from t").
func CommandLine(args []string) string {
	if len(args) == 1 {
		return args[0]
	}
	out := make([]string, len(args))
	for i, a := range args {
		if a == "" || strings.ContainsAny(a, " \t'\"`$(){};|&,<>@#") {
			a = "'" + strings.ReplaceAll(a, "'", "''") + "'"
		}
		out[i] = a
	}
	if strings.HasPrefix(out[0], "'") {
		out[0] = "& " + out[0]
	}
	return strings.Join(out, " ")
}

// PS runs a PowerShell script on a Windows container and returns its
// output. On failure the error carries the last lines.
func PS(ctx context.Context, container, script string) (string, error) {
	addr, err := Published(ctx, container, PortSSH)
	if err != nil {
		return "", err
	}
	return psAt(ctx, addr, script)
}

func psAt(ctx context.Context, addr, script string) (string, error) {
	args := append(sshArgs(addr), "powershell", "-NoProfile", "-NonInteractive", "-OutputFormat", "Text",
		"-EncodedCommand", Encode(script))
	cmd := exec.CommandContext(ctx, "ssh", args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	s := strings.ReplaceAll(readable(out.String()), "\r\n", "\n")
	if err != nil {
		lines := strings.Split(strings.TrimSpace(s), "\n")
		if len(lines) > 25 {
			lines = lines[len(lines)-25:]
		}
		return s, fmt.Errorf("%s (%w)", strings.Join(lines, "\n"), err)
	}
	return s, nil
}

var clixmlText = regexp.MustCompile(`<S S="(?:Error|Warning)">(.*?)</S>`)

// readable turns the CLIXML PowerShell writes to stderr over SSH (errors
// it hit before the script ran, such as a syntax error) back into text.
func readable(s string) string {
	i := strings.Index(s, "#< CLIXML")
	if i < 0 {
		return s
	}
	var b strings.Builder
	b.WriteString(s[:i])
	for _, m := range clixmlText.FindAllStringSubmatch(s[i:], -1) {
		t := strings.NewReplacer("_x000D_", "", "_x000A_", "\n", "&lt;", "<", "&gt;", ">", "&amp;", "&", "&quot;", `"`, "&apos;", "'").Replace(m[1])
		b.WriteString(t)
	}
	return b.String()
}

// WaitSSH waits until a Windows container answers over SSH with this
// host's key.
func WaitSSH(ctx context.Context, container string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last := ""
	for {
		cctx, c2 := context.WithTimeout(ctx, 30*time.Second)
		out, err := PS(cctx, container, "'ready'")
		c2()
		if err == nil && strings.Contains(out, "ready") {
			return nil
		}
		if err != nil {
			last = err.Error()
		}
		if st, _ := docker.Run(ctx, "inspect", "-f", "{{.State.Status}}", container); strings.HasPrefix(st, "exited") || strings.HasPrefix(st, "dead") {
			logs, _ := docker.Run(context.Background(), "logs", "--tail", "5", container)
			return fmt.Errorf("the Windows virtual machine stopped: %s", strings.TrimSpace(logs))
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("Windows did not answer over SSH after %v: %s", timeout, last)
		case <-time.After(3 * time.Second):
		}
	}
}

// Shutdown shuts Windows down and waits for its container to stop.
func Shutdown(ctx context.Context, container string) error {
	// The connection drops while Windows goes down: no error to check.
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	_, _ = PS(cctx, container, "Stop-Computer -Force")
	cancel()
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		st, err := docker.Run(ctx, "inspect", "-f", "{{.State.Status}} {{.State.ExitCode}}", container)
		if err != nil {
			return err
		}
		if strings.HasPrefix(st, "exited") {
			if strings.TrimSpace(st) != "exited 0" {
				return fmt.Errorf("the Windows container stopped with %s", strings.TrimSpace(st))
			}
			return nil
		}
		time.Sleep(2 * time.Second)
	}
	return errors.New("Windows did not shut down in 5 minutes")
}

// Interactive runs ssh to a Windows container attached to this terminal:
// a PowerShell session, or command when given. It returns ssh's exit code.
func Interactive(ctx context.Context, container string, command []string, tty bool) (int, error) {
	addr, err := Published(ctx, container, PortSSH)
	if err != nil {
		return 1, err
	}
	args := sshArgs(addr)
	if tty {
		args = append([]string{"-t"}, args...)
	}
	if len(command) > 0 {
		args = append(args, "powershell", "-NoProfile", "-OutputFormat", "Text", "-EncodedCommand", encodeRaw(execScript(command)))
	}
	cmd := exec.Command("ssh", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}
