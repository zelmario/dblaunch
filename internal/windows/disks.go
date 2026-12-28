package windows

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/docker"
)

// Disks are Docker volumes. A volume holds one Windows disk (data.img,
// sparse) and dockur's files beside it. It is ready when it holds the
// marker file, written last: a build that stopped half way is redone.
const (
	marker     = "dblaunch-ready"
	labelCache = "dblaunch.cache=windows"
)

// openSSH is the Win32-OpenSSH installer the base disk gets. Windows
// Server 2022 has OpenSSH only as an optional feature that comes from
// Windows Update, which is slow and fails offline.
const openSSH = "https://github.com/PowerShell/Win32-OpenSSH/releases/download/v9.5.0.0p1-Beta/OpenSSH-Win64-v9.5.0.0.msi"

// baseSetup runs once, at the first logon after Windows installs.
func baseSetup(pub string) string {
	return `$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
Set-TimeZone -Id UTC
# Windows Update restarts nodes and fills their disks.
Stop-Service wuauserv -Force
Set-Service wuauserv -StartupType Disabled
# A test node: every port is open, as on the Linux nodes.
Set-NetFirewallProfile -Profile Domain,Public,Private -Enabled False
Invoke-WebRequest ` + openSSH + ` -OutFile C:\Windows\Temp\openssh.msi
Start-Process msiexec -Wait -ArgumentList '/i C:\Windows\Temp\openssh.msi /qn'
Remove-Item C:\Windows\Temp\openssh.msi
New-ItemProperty -Path HKLM:\SOFTWARE\OpenSSH -Name DefaultShell -PropertyType String -Force -Value C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe | Out-Null
$k = 'C:\ProgramData\ssh\administrators_authorized_keys'
Set-Content -Encoding ascii -Path $k -Value '` + pub + `'
icacls $k /inheritance:r /grant 'Administrators:F' /grant 'SYSTEM:F' | Out-Null
Set-Service sshd -StartupType Automatic
Restart-Service sshd
'done' | Out-File C:\OEM\dblaunch-done.txt
`
}

func hash(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:])[:10]
}

// BaseVolume names the cached disk of Windows alone. The key is part of
// it: the disk lets in this host's key only.
func BaseVolume(v Version, pub string) string {
	return "dblaunch-windows-" + v.Name + "-base-" + hash(Image, v.Dockur, baseSetup(pub))
}

// ProductVolume names the cached disk of a product (postgresql-17.12-1)
// installed on a base disk by script.
func ProductVolume(v Version, base, product, script string) string {
	return "dblaunch-windows-" + v.Name + "-" + product + "-" + hash(base, script)
}

// helper runs a shell command in a throwaway container of the dockur image.
func helper(ctx context.Context, stdin string, mounts []string, script string) error {
	args := []string{"run", "--rm", "-i"}
	for _, m := range mounts {
		args = append(args, "-v", m)
	}
	args = append(args, "--entrypoint", "sh", Image, "-c", script)
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}

// Ready reports whether a volume holds a finished disk.
func Ready(ctx context.Context, vol string) bool {
	out, err := docker.Run(ctx, "volume", "ls", "-q", "--filter", "name=^"+vol+"$")
	if err != nil || strings.TrimSpace(out) == "" {
		return false
	}
	return helper(ctx, "", []string{vol + ":/s:ro"}, "test -f /s/"+marker) == nil
}

func createVolume(ctx context.Context, vol string, labels ...string) error {
	_, _ = docker.Run(ctx, "volume", "rm", "-f", vol)
	args := []string{"volume", "create"}
	for _, l := range labels {
		args = append(args, "--label", l)
	}
	_, err := docker.Run(ctx, append(args, vol)...)
	return err
}

// Clone copies a ready disk into a new volume. The disk is sparse: 12 GB
// of a 64 GB image copy in seconds.
func Clone(ctx context.Context, src, dst string, labels ...string) error {
	if err := createVolume(ctx, dst, labels...); err != nil {
		return err
	}
	return helper(ctx, "", []string{src + ":/src:ro", dst + ":/dst"},
		"cp -a --sparse=always /src/. /dst/ && rm -f /dst/"+marker)
}

func builder(vol string) string { return "dblaunch-build-" + strings.TrimPrefix(vol, "dblaunch-") }

// boot starts a builder virtual machine on vol and waits for SSH.
func boot(ctx context.Context, v Version, vol string, extra []string, timeout time.Duration) (string, error) {
	name := builder(vol)
	_, _ = docker.Run(ctx, "rm", "-f", name)
	env, args := RunArgs(v, vol, "")
	run := []string{"run", "-d", "--name", name, "--label", labelCache}
	for _, e := range env {
		run = append(run, "-e", e)
	}
	run = append(append(append(run, args...), extra...), Image)
	if _, err := docker.Run(ctx, run...); err != nil {
		return name, err
	}
	return name, WaitSSH(ctx, name, timeout)
}

// finish shuts the builder down and marks its disk ready.
func finish(ctx context.Context, name, vol string) error {
	if err := Shutdown(ctx, name); err != nil {
		return err
	}
	_, _ = docker.Run(ctx, "rm", "-f", name)
	return helper(ctx, "", []string{vol + ":/s"}, "rm -f /s/*.iso && touch /s/"+marker)
}

// EnsureBase installs Windows into the base disk when it is not ready:
// dockur downloads the evaluation ISO from Microsoft (5 GB) and installs
// it unattended, then the first logon installs OpenSSH with this host's
// key. About 10 minutes, once per host.
func EnsureBase(ctx context.Context, v Version, pub string) (err error) {
	vol := BaseVolume(v, pub)
	if Ready(ctx, vol) {
		return nil
	}
	if out, _ := docker.Run(ctx, "volume", "ls", "-q", "--filter", "name=^"+vol+"$"); strings.TrimSpace(out) != "" {
		// A build that stopped half way: keep the ISO it downloaded (5 GB),
		// install again.
		if err := helper(ctx, "", []string{vol + ":/s"}, "find /s -mindepth 1 ! -name '*.iso' -delete"); err != nil {
			return err
		}
	} else if err := createVolume(ctx, vol, labelCache); err != nil {
		return err
	}
	oem := vol + "-oem"
	if err := createVolume(ctx, oem, labelCache); err != nil {
		return err
	}
	defer func() { _, _ = docker.Run(context.Background(), "volume", "rm", "-f", oem) }()
	files := map[string]string{
		"install.bat": "@echo off\r\npowershell -NoProfile -ExecutionPolicy Bypass -File C:\\OEM\\setup.ps1 > C:\\OEM\\setup.log 2>&1\r\n",
		"setup.ps1":   strings.ReplaceAll(baseSetup(pub), "\n", "\r\n"),
	}
	for f, body := range files {
		if err := helper(ctx, body, []string{oem + ":/oem"}, "cat > /oem/"+f); err != nil {
			return err
		}
	}
	name, err := boot(ctx, v, vol, []string{"-v", oem + ":/oem"}, 90*time.Minute)
	defer func() {
		if err != nil {
			logs, _ := docker.Run(context.Background(), "logs", "--tail", "5", name)
			err = fmt.Errorf("%w (installer log: %s)", err, strings.TrimSpace(logs))
			_, _ = docker.Run(context.Background(), "rm", "-f", name)
		}
	}()
	if err != nil {
		return err
	}
	// SSH answers before the setup script writes its last line.
	if _, err = PS(ctx, name, `for ($i = 0; $i -lt 120; $i++) { if (Test-Path C:\OEM\dblaunch-done.txt) { break }; Start-Sleep 1 }
if (-not (Test-Path C:\OEM\dblaunch-done.txt)) { Get-Content C:\OEM\setup.log; throw 'the first logon setup did not finish' }`); err != nil {
		return err
	}
	return finish(ctx, name, vol)
}

// EnsureProduct makes the disk vol: a copy of base with script run on it.
func EnsureProduct(ctx context.Context, v Version, base, vol, script string) (err error) {
	if Ready(ctx, vol) {
		return nil
	}
	if err := Clone(ctx, base, vol, labelCache); err != nil {
		return err
	}
	name, err := boot(ctx, v, vol, nil, 15*time.Minute)
	defer func() {
		if err != nil {
			_, _ = docker.Run(context.Background(), "rm", "-f", name)
		}
	}()
	if err != nil {
		return err
	}
	if _, err = PS(ctx, name, script); err != nil {
		return err
	}
	return finish(ctx, name, vol)
}
