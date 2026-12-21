package main

import (
	"reflect"
	"regexp"
	"testing"
)

func TestNewRepos(t *testing.T) {
	html := `<a href="../">..</a> <a href="psmdb-80/">x</a> <a href="psmdb-90/">x</a> <a href="psmdb-36/">x</a>
<a href="psmdb-83/">x</a> <a href="psmdb-100/">x</a> <a href="ppg-19/">x</a> <a href="ppg-20/">x</a> <a href="ppg-16-extras/">x</a>
<a href="ps-84-lts/">x</a> <a href="ps-108-lts/">x</a> <a href="ps-10x-innovation/">x</a> <a href="pdps-8.4.13/">x</a>`
	names := parseIndex(html)
	cases := []struct {
		rx    string
		known []string
		want  []string
	}{
		{`^psmdb-([4-9]|\d\d)\d$`, []string{"psmdb-83", "psmdb-80"}, []string{"psmdb-100", "psmdb-90"}},
		{`^ppg-\d+$`, []string{"ppg-19"}, []string{"ppg-20"}},
		{`^ps-(\d{2,3}-lts|\d{1,2}x-innovation)$`, []string{"ps-84-lts"}, []string{"ps-108-lts", "ps-10x-innovation"}},
		{`^pdps-\d\d-lts$`, nil, nil},
	}
	for _, c := range cases {
		got := newRepos(names, regexp.MustCompile(c.rx), c.known)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.rx, got, c.want)
		}
	}
}

func TestNewerSeries(t *testing.T) {
	s3 := `<Prefix>yum/redhat/9/mongodb-org/</Prefix><Prefix>yum/redhat/9/mongodb-org/4.2/</Prefix><Prefix>yum/redhat/9/mongodb-org/9.0/</Prefix><Prefix>yum/redhat/9/mongodb-org/9.2/</Prefix><Prefix>yum/redhat/9/mongodb-org/10.0/</Prefix><Prefix>yum/redhat/9/mongodb-org/testing/</Prefix>`
	var names []string
	for _, m := range s3Prefix.FindAllStringSubmatch(s3, -1) {
		names = append(names, m[1])
	}
	if got := newerSeries(names, regexp.MustCompile(`^(\d+\.\d+)$`), []string{"9.0", "8.3", "4.4"}); !reflect.DeepEqual(got, []string{"10.0", "9.2"}) {
		t.Errorf("mongo: %v from %v", got, names)
	}

	pgdg := `<a href="../">..</a> <a href="9.6/">x</a> <a href="19/">x</a> <a href="20/">x</a> <a href="testing/">x</a>`
	names = nil
	for _, m := range hrefAnyDir.FindAllStringSubmatch(pgdg, -1) {
		names = append(names, m[1])
	}
	if got := newerSeries(names, regexp.MustCompile(`^(\d+)$`), []string{"19", "18", "9.6"}); !reflect.DeepEqual(got, []string{"20"}) {
		t.Errorf("pgdg: %v", got)
	}

	mysql := `<A HREF="mysql-9.7-community/">x</A> <A HREF="mysql-10.3-community/">x</A> <A HREF="mysql-cluster-10.3-community/">x</A> <A HREF="mysql-tools-10.3-community/">x</A>`
	names = nil
	for _, m := range hrefAnyDir.FindAllStringSubmatch(mysql, -1) {
		names = append(names, m[1])
	}
	if got := newerSeries(names, regexp.MustCompile(`^mysql-(\d+\.\d+)-community$`), []string{"9.7", "8.4"}); !reflect.DeepEqual(got, []string{"10.3"}) {
		t.Errorf("mysql: %v", got)
	}
}
