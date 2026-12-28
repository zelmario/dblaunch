package windows

import (
	"encoding/base64"
	"strings"
	"testing"
	"unicode/utf16"
)

// PowerShell takes -EncodedCommand as base64 of UTF-16LE: quotes and
// non-ASCII text must survive it untouched.
func TestEncode(t *testing.T) {
	script := `Write-Output 'it''s "quoted" ñ'`
	b, err := base64.StdEncoding.DecodeString(Encode(script))
	if err != nil {
		t.Fatal(err)
	}
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
	}
	got := string(utf16.Decode(u))
	if !strings.Contains(got, script) || !strings.Contains(got, "$ErrorActionPreference = 'Stop'") {
		t.Errorf("decoded script:\n%s", got)
	}
}

// A disk is cached by what makes it: another key, setup or product makes
// another volume, and the same inputs find the same one.
func TestVolumeNames(t *testing.T) {
	v, _ := Lookup("win2022")
	a, b := BaseVolume(v, "ssh-ed25519 AAA a"), BaseVolume(v, "ssh-ed25519 BBB b")
	if a == b || a != BaseVolume(v, "ssh-ed25519 AAA a") {
		t.Errorf("base volumes %s %s", a, b)
	}
	if !strings.HasPrefix(a, "dblaunch-windows-win2022-base-") {
		t.Errorf("base volume %s", a)
	}
	p := ProductVolume(v, a, "postgresql-17.12-1", "script")
	if !strings.HasPrefix(p, "dblaunch-windows-win2022-postgresql-17.12-1-") || p == ProductVolume(v, a, "postgresql-17.12-1", "other") {
		t.Errorf("product volume %s", p)
	}
}

// 0.3.11 box run: a syntax error came back as one line of CLIXML.
func TestReadable(t *testing.T) {
	in := "#< CLIXML\r\n<Objs Version=\"1.1.0.1\"><S S=\"Error\">At line:10 char:72_x000D__x000A_</S><S S=\"Error\">Missing statement body in for loop._x000D__x000A_</S></Objs>"
	got := readable(in)
	if got != "At line:10 char:72\nMissing statement body in for loop.\n" {
		t.Errorf("readable: %q", got)
	}
}

// 0.3.11 box run: dblaunch exec node0 -- psql -c "create table t as ..."
// reached psql as nine arguments.
func TestCommandLine(t *testing.T) {
	cases := map[string][]string{
		`psql -c 'create table t as select 1'`: {"psql", "-c", "create table t as select 1"},
		`psql -tAc 'select count(*) from t'`:   {"psql", "-tAc", "select count(*) from t"},
		`Get-Service postgres* | Select Name`:  {"Get-Service postgres* | Select Name"},
		`psql -c 'it''s'`:                      {"psql", "-c", "it's"},
		`& 'C:\Program Files\x.exe' -v`:        {`C:\Program Files\x.exe`, "-v"},
	}
	for want, args := range cases {
		if got := CommandLine(args); got != want {
			t.Errorf("CommandLine(%q) = %s, want %s", args, got, want)
		}
	}
}
