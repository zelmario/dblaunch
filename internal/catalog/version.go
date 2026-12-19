package catalog

import "strings"

// CompareVersions orders version strings naturally: runs of digits compare
// as numbers and everything else compares as text, so "8.4.10" > "8.4.9"
// and "8.0.40-31" > "8.0.40-3". When one version is a prefix of the other,
// the shorter one is older ("8.4" < "8.4.1"). It returns -1, 0 or 1.
func CompareVersions(a, b string) int {
	ta, tb := versionTokens(a), versionTokens(b)
	for i := 0; i < len(ta) && i < len(tb); i++ {
		if d := compareToken(ta[i], tb[i]); d != 0 {
			return d
		}
	}
	switch {
	case len(ta) < len(tb):
		return -1
	case len(ta) > len(tb):
		return 1
	}
	return 0
}

func compareToken(a, b string) int {
	da, db := isDigit(a[0]), isDigit(b[0])
	switch {
	case da && db:
		a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
		if len(a) != len(b) {
			if len(a) < len(b) {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	case da:
		return 1 // a number sorts after text: "1.0.1" > "1.0.rc"
	case db:
		return -1
	}
	return strings.Compare(a, b)
}

// versionTokens splits a version into digit runs, letter runs and single
// separator characters: "8.0.40-rc1" gives 8, ".", 0, ".", 40, "-", "rc", 1.
func versionTokens(v string) []string {
	var out []string
	for i := 0; i < len(v); {
		j := i + 1
		switch {
		case isDigit(v[i]):
			for j < len(v) && isDigit(v[j]) {
				j++
			}
		case isLetter(v[i]):
			for j < len(v) && isLetter(v[j]) {
				j++
			}
		}
		out = append(out, v[i:j])
		i = j
	}
	return out
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
