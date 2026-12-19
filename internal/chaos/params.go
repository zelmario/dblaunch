package chaos

import (
	"fmt"
	"math/rand"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Params are the netem settings of one link, by canonical name. Values
// keep what the user wrote, normalized with a unit: "100ms", "5%",
// "10mbit", or a range such as "50ms-150ms" that is drawn again on every
// apply.
type Params map[string]string

// aliases maps every accepted name to its canonical one.
var aliases = map[string]string{
	"delay": "delay", "latency": "delay",
	"jitter": "jitter",
	"loss":   "loss",
	"corr":   "corr", "losscorr": "corr", "burst": "corr",
	"corrupt":   "corrupt",
	"duplicate": "duplicate", "dup": "duplicate",
	"reorder": "reorder",
	"rate":    "rate", "bw": "rate", "bandwidth": "rate",
}

type kind int

const (
	kTime kind = iota
	kPercent
	kRate
)

var kinds = map[string]kind{
	"delay": kTime, "jitter": kTime,
	"loss": kPercent, "corr": kPercent, "corrupt": kPercent, "duplicate": kPercent, "reorder": kPercent,
	"rate": kRate,
}

var (
	reTime    = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)(us|ms|s)?$`)
	rePercent = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)%?$`)
	reRate    = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)(bit|kbit|mbit|gbit|bps|kbps|mbps|gbps)?$`)
)

// ParseParams reads key=value arguments. With none, a link gets a delay
// of 100 ms with 20 ms of jitter.
func ParseParams(args []string) (Params, error) {
	p := Params{}
	for _, a := range args {
		k, v, ok := strings.Cut(a, "=")
		if !ok || v == "" {
			return nil, fmt.Errorf("%q: want key=value, for example delay=100ms", a)
		}
		name, ok := aliases[strings.ToLower(k)]
		if !ok {
			return nil, fmt.Errorf("unknown link setting %q (known: %s)", k, strings.Join(knownNames(), ", "))
		}
		nv, err := normalize(name, strings.ToLower(v))
		if err != nil {
			return nil, err
		}
		p[name] = nv
	}
	if len(p) == 0 {
		p["delay"], p["jitter"] = "100ms", "20ms"
	}
	return p, nil
}

func knownNames() []string {
	var n []string
	for k := range aliases {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

// normalize checks one value, or a lo-hi range, and adds the default unit.
func normalize(name, v string) (string, error) {
	lo, hi, isRange := strings.Cut(v, "-")
	one := func(s string) (string, float64, error) {
		switch kinds[name] {
		case kTime:
			m := reTime.FindStringSubmatch(s)
			if m == nil {
				return "", 0, fmt.Errorf("%s=%s: want a time such as 100ms", name, v)
			}
			u := m[2]
			if u == "" {
				u = "ms"
			}
			f, _ := strconv.ParseFloat(m[1], 64)
			return m[1] + u, f * map[string]float64{"us": 0.001, "ms": 1, "s": 1000}[u], nil
		case kPercent:
			m := rePercent.FindStringSubmatch(s)
			if m == nil {
				return "", 0, fmt.Errorf("%s=%s: want a percentage such as 5%%", name, v)
			}
			f, _ := strconv.ParseFloat(m[1], 64)
			if f > 100 {
				return "", 0, fmt.Errorf("%s=%s: more than 100%%", name, v)
			}
			return m[1] + "%", f, nil
		default:
			m := reRate.FindStringSubmatch(s)
			if m == nil {
				return "", 0, fmt.Errorf("%s=%s: want a rate such as 10mbit", name, v)
			}
			u := m[2]
			if u == "" {
				u = "mbit"
			}
			f, _ := strconv.ParseFloat(m[1], 64)
			return m[1] + u, f, nil
		}
	}
	if !isRange {
		s, _, err := one(v)
		return s, err
	}
	a, fa, err := one(lo)
	if err != nil {
		return "", err
	}
	b, fb, err := one(hi)
	if err != nil {
		return "", err
	}
	if fa > fb {
		return "", fmt.Errorf("%s=%s: the low end is above the high end", name, v)
	}
	return a + "-" + b, nil
}

// pick returns a concrete value: a range is drawn uniformly, in the unit
// of its high end.
func pick(name, v string, r *rand.Rand) string {
	lo, hi, ok := strings.Cut(v, "-")
	if !ok {
		return v
	}
	num := func(s string) (float64, string) {
		i := strings.IndexFunc(s, func(c rune) bool { return (c < '0' || c > '9') && c != '.' })
		if i < 0 {
			return 0, ""
		}
		f, _ := strconv.ParseFloat(s[:i], 64)
		return f, s[i:]
	}
	fl, ul := num(lo)
	fh, uh := num(hi)
	if kinds[name] == kTime {
		scale := map[string]float64{"us": 0.001, "ms": 1, "s": 1000}
		fl = fl * scale[ul] / scale[uh]
	}
	x := fl + r.Float64()*(fh-fl)
	return strconv.FormatFloat(x, 'f', 2, 64) + uh
}

// Netem returns the tc netem arguments for p.
func (p Params) Netem(r *rand.Rand) string {
	get := func(k string) string {
		if v, ok := p[k]; ok {
			return pick(k, v, r)
		}
		return ""
	}
	var b []string
	delay, jitter := get("delay"), get("jitter")
	if delay == "" && (jitter != "" || p["reorder"] != "") {
		delay = "0ms"
	}
	if delay != "" {
		b = append(b, "delay", delay)
		if jitter != "" {
			b = append(b, jitter)
		}
	}
	if loss := get("loss"); loss != "" {
		b = append(b, "loss", loss)
		if c := get("corr"); c != "" {
			b = append(b, c)
		}
	}
	for _, k := range []string{"corrupt", "duplicate", "reorder"} {
		if v := get(k); v != "" {
			b = append(b, k, v)
		}
	}
	if rate := get("rate"); rate != "" {
		b = append(b, "rate", rate)
	}
	return strings.Join(b, " ")
}

// String lists the settings as key=value, sorted.
func (p Params) String() string {
	var b []string
	for k, v := range p {
		b = append(b, k+"="+v)
	}
	sort.Strings(b)
	return strings.Join(b, " ")
}
