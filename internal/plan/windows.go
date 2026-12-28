package plan

import (
	"sort"
	"strings"

	"github.com/zelmario/dblaunch/internal/dsl"
)

// ProviderWindows is a Windows Server virtual machine in a container.
const ProviderWindows = "windows"

// windowsOS maps the accepted os: values of Windows to canonical names.
var windowsOS = map[string]string{
	"win2022": "win2022", "windows2022": "win2022", "windows-2022": "win2022",
	"windows-server-2022": "win2022", "ws2022": "win2022",
}

// windowsKeywords are the keywords a Windows node runs, with the options
// it applies. TODO: MySQL and MongoDB on Windows.
var windowsKeywords = map[string][]string{
	"postgresql": {"version", "master", "password", "sql"},
}

// windowsNode returns the canonical Windows OS of a node, or "".
func windowsNode(dn dsl.Node) string {
	for _, t := range dn.Tokens {
		if t.Keyword == "os" {
			return windowsOS[strings.ToLower(t.Rest)]
		}
	}
	return ""
}

// checkWindows refuses what Windows nodes do not run yet, and physical
// replication between Windows and Linux, which PostgreSQL does not do:
// the data files of one are not readable by the other.
func checkWindows(p *Plan, o Options, errs *Errors) {
	provider := map[string]string{}
	for _, n := range p.Nodes {
		provider[n.Name] = n.Provider
	}
	for _, n := range p.Nodes {
		win := n.Provider == ProviderWindows
		if win && o.Arch != "x86_64" {
			errs.add(CodeUnknownOption, n.Name+": Windows nodes need an x86_64 host", "")
		}
		for _, c := range n.Components {
			if win {
				allowed, ok := windowsKeywords[c.Keyword]
				if !ok {
					var kws []string
					for k := range windowsKeywords {
						kws = append(kws, k)
					}
					sort.Strings(kws)
					errs.add(CodeUnknownOption, n.Name+": "+c.Keyword+" on Windows is not supported yet",
						"Windows nodes run "+strings.Join(kws, ", ")+" for now.")
					continue
				}
				var opts []string
				for opt := range c.typed {
					if !contains(allowed, opt) {
						opts = append(opts, opt)
					}
				}
				sort.Strings(opts)
				for _, opt := range opts {
					errs.add(CodeUnknownOption, n.Name+": "+c.Keyword+","+opt+" is not supported on Windows yet",
						"On Windows, "+c.Keyword+" takes "+strings.Join(allowed, ", ")+".")
				}
			}
			if src := c.Get("master"); src != "" && provider[src] != "" && (provider[src] == ProviderWindows) != win {
				errs.add(CodeUnknownOption, n.Name+": "+c.Keyword+" cannot stream from "+src+": a physical replica needs the same OS as its source, and one of them runs Windows",
					"Put both on os:win2022, or both on Linux.")
			}
		}
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
