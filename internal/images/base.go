// Package images generates and builds node images. An OS node image is
// built in layers so that nodes with the same OS, repositories and package
// versions share everything they can:
//
//	L0 base:     the OS with systemd, sshd and common tools
//	L2 repos:    vendor repositories for the products on the node
//	L3 packages: the exact packages from the version catalogue
//
// Every image is tagged by a hash of its Dockerfile, so an unchanged
// recipe is never rebuilt.
package images

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
)

// Family groups OSes by package manager.
type Family string

const (
	FamilyEL     Family = "el"
	FamilyDebian Family = "deb"
	FamilySUSE   Family = "suse"
)

// OS describes one supported node OS.
type OS struct {
	Name   string
	Family Family
	From   string // upstream image
	// Setup runs before anything is installed (for example, EOL mirrors).
	Setup string
	// Packages installed in the base layer.
	Packages []string
	// SystemdReplacement runs docker-systemctl-replacement as PID 1 instead
	// of systemd. Only for OSes whose systemd cannot boot on a cgroup v2
	// host (CentOS 7 ships systemd 219).
	SystemdReplacement bool
}

// docker-systemctl-replacement by Guido Draheim (EUPL-1.2), pinned by
// tag and checksum. It reads the normal unit files, so packages and
// systemctl commands work as on any other node.
const (
	systemctlReplacementURL    = "https://raw.githubusercontent.com/gdraheim/docker-systemctl-replacement/v1.7.1097/files/docker/systemctl3.py"
	systemctlReplacementSHA256 = "5f5a47f321c7a8881dfd01f774106dc4012d664bee238eada86a7112674fea93"
)

var elPackages = []string{
	"systemd", "openssh-server", "openssh-clients", "sudo", "iproute", "procps-ng",
	"hostname", "which", "less", "tar", "gzip", "findutils", "ca-certificates", "rsync",
	"diffutils", "util-linux", "bind-utils", "net-tools", "lsof", "vim-minimal",
}

var debPackages = []string{
	"systemd", "systemd-sysv", "openssh-server", "openssh-client", "sudo", "iproute2", "procps",
	"hostname", "less", "tar", "gzip", "findutils", "ca-certificates", "curl", "gnupg", "rsync",
	"diffutils", "util-linux", "dnsutils", "net-tools", "lsof", "vim-tiny", "lsb-release",
}

var oses = map[string]OS{
	"el7": {Name: "el7", Family: FamilyEL, From: "centos:7",
		// CentOS 7 is EOL: its mirrors moved to vault.
		Setup:    `sed -i -e 's/^mirrorlist=/#mirrorlist=/' -e 's|^#\?baseurl=http://mirror.centos.org|baseurl=https://vault.centos.org|' /etc/yum.repos.d/CentOS-*.repo`,
		Packages: append([]string{"curl", "python3"}, elPackages...), SystemdReplacement: true},
	"el8":      {Name: "el8", Family: FamilyEL, From: "rockylinux/rockylinux:8", Packages: elPackages},
	"el9":      {Name: "el9", Family: FamilyEL, From: "rockylinux/rockylinux:9", Packages: elPackages},
	"el10":     {Name: "el10", Family: FamilyEL, From: "rockylinux/rockylinux:10", Packages: elPackages},
	"focal":    {Name: "focal", Family: FamilyDebian, From: "ubuntu:20.04", Packages: debPackages},
	"jammy":    {Name: "jammy", Family: FamilyDebian, From: "ubuntu:22.04", Packages: debPackages},
	"noble":    {Name: "noble", Family: FamilyDebian, From: "ubuntu:24.04", Packages: debPackages},
	"bookworm": {Name: "bookworm", Family: FamilyDebian, From: "debian:bookworm", Packages: debPackages},
	"sles15": {Name: "sles15", Family: FamilySUSE, From: "registry.suse.com/bci/bci-base:15.6",
		Packages: []string{"systemd", "openssh-server", "openssh-clients", "sudo", "iproute2", "procps",
			"hostname", "which", "less", "tar", "gzip", "findutils", "ca-certificates", "curl", "rsync"}},
}

// LookupOS returns a supported OS by canonical name.
func LookupOS(name string) (OS, bool) {
	o, ok := oses[name]
	return o, ok
}

// OSNames lists the supported OS names.
func OSNames() []string {
	var n []string
	for k := range oses {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

// Units masked in every node: they need hardware or a console, or they
// slow the boot down for nothing in a container.
var maskedUnits = []string{
	"console-getty.service", "getty.target", "dev-hugepages.mount", "sys-fs-fuse-connections.mount",
	"systemd-logind.service", "systemd-remount-fs.service", "systemd-udevd.service",
	"systemd-udev-trigger.service", "systemd-vconsole-setup.service", "dnf-makecache.timer",
	"apt-daily.timer", "apt-daily-upgrade.timer", "motd-news.timer", "fstrim.timer",
	"systemd-firstboot.service", "e2scrub_reap.service",
}

// BaseDockerfile returns the L0 Dockerfile of an OS.
func BaseDockerfile(o OS) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# syntax=docker/dockerfile:1\nFROM %s\n", o.From)
	b.WriteString("ENV container=docker\n")
	if o.Setup != "" {
		fmt.Fprintf(&b, "RUN %s\n", o.Setup)
	}
	pk := strings.Join(o.Packages, " ")
	switch o.Family {
	case FamilyEL:
		pm := "dnf"
		if o.Name == "el7" {
			pm = "yum"
		}
		fmt.Fprintf(&b, "RUN --mount=type=cache,target=/var/cache/%[1]s,sharing=locked \\\n"+
			"    echo keepcache=1 >> /etc/%[1]s.conf 2>/dev/null || echo keepcache=1 >> /etc/yum.conf; \\\n"+
			"    %[1]s -y install %[2]s && %[1]s -y reinstall ca-certificates 2>/dev/null; \\\n"+
			"    sed -i '/^keepcache=1$/d' /etc/%[1]s.conf /etc/yum.conf 2>/dev/null; true\n", pm, pk)
		// EL ships /etc/shadow with mode 0000, so pam_unix's helper
		// unix_chkpwd needs CAP_DAC_OVERRIDE to read it. On Ubuntu 24.04+
		// hosts the AppArmor profile unix-chkpwd attaches to that path in
		// containers too and denies the capability, and sshd then refuses
		// every key login of a service account ("Access denied ... by PAM
		// account configuration"). Mode 0400 lets root read it without one.
		b.WriteString("RUN systemctl enable sshd && chmod 0400 /etc/shadow /etc/gshadow\n")
	case FamilyDebian:
		fmt.Fprintf(&b, "RUN --mount=type=cache,target=/var/cache/apt,sharing=locked \\\n"+
			"    --mount=type=cache,target=/var/lib/apt/lists,sharing=locked \\\n"+
			"    rm -f /etc/apt/apt.conf.d/docker-clean && apt-get update && \\\n"+
			"    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends %s\n", pk)
		b.WriteString("RUN systemctl enable ssh && mkdir -p /run/sshd\n")
	case FamilySUSE:
		fmt.Fprintf(&b, "RUN zypper -n install --no-recommends %s && zypper clean -a\n", pk)
		b.WriteString("RUN systemctl enable sshd\n")
	}
	fmt.Fprintf(&b, "RUN for u in %s; do systemctl mask $u 2>/dev/null || true; done; \\\n", strings.Join(maskedUnits, " "))
	b.WriteString("    mkdir -p /root/.ssh && chmod 700 /root/.ssh; \\\n")
	b.WriteString("    sed -i 's/^#\\?PermitRootLogin.*/PermitRootLogin prohibit-password/' /etc/ssh/sshd_config; \\\n")
	// Host keys are generated at first boot, so every node has its own.
	// EL and SUSE ship units that do it; Debian and Ubuntu need ours.
	if o.Family == FamilyDebian {
		b.WriteString("    rm -f /etc/ssh/ssh_host_*; \\\n")
		b.WriteString("    printf '[Unit]\\nDescription=Generate SSH host keys\\nBefore=ssh.service\\n" +
			"[Service]\\nType=oneshot\\nExecStart=/usr/bin/ssh-keygen -A\\n[Install]\\nWantedBy=multi-user.target\\n' " +
			"> /etc/systemd/system/dblaunch-hostkeys.service; \\\n")
		b.WriteString("    systemctl enable dblaunch-hostkeys.service\n")
	} else {
		b.WriteString("    rm -f /etc/ssh/ssh_host_*\n")
	}
	if o.SystemdReplacement {
		fmt.Fprintf(&b, "ADD --checksum=sha256:%s %s /usr/bin/systemctl\n", systemctlReplacementSHA256, systemctlReplacementURL)
		b.WriteString("RUN chmod 0755 /usr/bin/systemctl\n")
		// What systemd does at boot and the replacement does not: runtime
		// directories from tmpfiles.d (/run/mysqld and others), and host
		// keys per node. Then the replacement becomes PID 1.
		b.WriteString(`CMD ["/bin/sh", "-c", "systemd-tmpfiles --create --boot >/dev/null 2>&1; ssh-keygen -A >/dev/null 2>&1; exec /usr/bin/systemctl init"]` + "\n")
		return b.String()
	}
	b.WriteString("STOPSIGNAL SIGRTMIN+3\n")
	b.WriteString(`CMD ["/sbin/init"]` + "\n")
	return b.String()
}

// Tag returns the content-addressed tag of a Dockerfile.
func Tag(layer, name, dockerfile string) string {
	h := sha256.Sum256([]byte(dockerfile))
	return "dblaunch/" + layer + ":" + name + "-" + hex.EncodeToString(h[:6])
}
