// Package catalog holds dbLaunch's version catalogue: for every product,
// the releases that exist per OS and architecture, the vendor repository
// they come from and the exact packages to install.
//
// The catalogue is generated from vendor repository metadata by
// cmd/dblaunch-catalog and downloaded by `dblaunch update`.
package catalog

import "time"

// SchemaVersion is bumped on any incompatible change to the file format.
const SchemaVersion = 1

// Catalog is the whole catalogue file.
type Catalog struct {
	SchemaVersion int                 `json:"schema_version"`
	Generated     time.Time           `json:"generated"`
	Products      map[string]*Product `json:"products"` // key: canonical keyword
}

// Product is one deployable product, keyed by its canonical DSL keyword
// (for example "percona-server", "postgresql", "percona-backup-mongodb").
type Product struct {
	Keyword  string    `json:"keyword"`
	Display  string    `json:"display"`
	Series   []Series  `json:"series,omitempty"`
	Releases []Release `json:"releases"`
}

// Series is a release line such as "8.4" with its support status.
type Series struct {
	Name   string `json:"name"`
	Status string `json:"status"` // lts, ga, preview, eol
}

// Release is one installable version of a product on one OS and arch.
type Release struct {
	Version  string   `json:"version"` // vendor version, for example "8.4.3-3" or "17.2"
	Series   string   `json:"series"`  // the Series.Name it belongs to
	OS       string   `json:"os"`      // el7, el8, el9, el10, sles15, focal, jammy, noble, bookworm
	Arch     string   `json:"arch"`    // x86_64, aarch64
	Repo     Repo     `json:"repo"`
	Packages []string `json:"packages"` // exact package specs for the OS package manager

	// PackageVersion is the exact version of the main package as the OS
	// package manager reports it ("8.4.3-3.1.el9" for rpm, "8.4.3-3-1.bookworm"
	// for deb). Added so a node can be checked after install with
	// `rpm -q` or `dpkg-query` without parsing the package specs.
	PackageVersion string `json:"package_version,omitempty"`

	// Extras lists optional packages keyed by feature ("rocksdb",
	// "mysql-router", "mysql-shell", "garbd"), pinned like Packages. They are
	// installed only when the deploy asks for that feature. Added because
	// several DSL options install packages that belong to the same release.
	Extras map[string][]string `json:"extras,omitempty"`
}

// Repo says how to enable the vendor repository a release comes from.
type Repo struct {
	Kind    string `json:"kind"`            // rpm (dnf, yum or zypper) or deb
	Name    string `json:"name"`            // repo id, for example "ps-84-lts-release"
	BaseURL string `json:"base_url"`        // resolved for this OS and arch
	Suite   string `json:"suite,omitempty"` // deb only
	Comps   string `json:"comps,omitempty"` // deb only
	// GPGKey is the URL of the signing key. For rpm it may list several
	// URLs separated by spaces, as dnf, yum and zypper accept in gpgkey=,
	// when a vendor signed builds of one repository with different keys.
	// Empty for an rpm repository whose packages are unsigned: install
	// with the signature check off. deb always has exactly one URL.
	GPGKey string `json:"gpg_key,omitempty"`
	Module string `json:"module,omitempty"` // EL module stream to disable first, for example "mysql"
}
