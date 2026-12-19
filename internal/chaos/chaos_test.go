package chaos

import (
	"math/rand"
	"strconv"
	"strings"
	"testing"
)

func TestParseParams(t *testing.T) {
	cases := []struct {
		args []string
		want string
		err  string
	}{
		{nil, "delay=100ms jitter=20ms", ""},
		{[]string{"delay=100ms"}, "delay=100ms", ""},
		{[]string{"latency=50"}, "delay=50ms", ""},
		{[]string{"loss=5"}, "loss=5%", ""},
		{[]string{"loss=5%", "burst=25"}, "corr=25% loss=5%", ""},
		{[]string{"dup=1%", "corrupt=2"}, "corrupt=2% duplicate=1%", ""},
		{[]string{"bw=10"}, "rate=10mbit", ""},
		{[]string{"rate=512kbit"}, "rate=512kbit", ""},
		{[]string{"delay=50-150"}, "delay=50ms-150ms", ""},
		{[]string{"delay=1s", "jitter=200us"}, "delay=1s jitter=200us", ""},
		{[]string{"loss=1-10%"}, "loss=1%-10%", ""},
		{[]string{"DELAY=10ms"}, "delay=10ms", ""},
		{[]string{"delay"}, "", "want key=value"},
		{[]string{"speed=1"}, "", "unknown link setting"},
		{[]string{"delay=fast"}, "", "want a time"},
		{[]string{"loss=150%"}, "", "more than 100%"},
		{[]string{"delay=200-100"}, "", "low end is above"},
		{[]string{"rate=10furlongs"}, "", "want a rate"},
	}
	for _, c := range cases {
		p, err := ParseParams(c.args)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%v: error %v, want %q", c.args, err, c.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%v: %v", c.args, err)
			continue
		}
		if got := p.String(); got != c.want {
			t.Errorf("%v: got %q, want %q", c.args, got, c.want)
		}
	}
}

func TestNetem(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"delay=100ms"}, "delay 100ms"},
		{nil, "delay 100ms 20ms"},
		{[]string{"loss=100%"}, "loss 100%"},
		{[]string{"loss=5%", "corr=25%"}, "loss 5% 25%"},
		{[]string{"jitter=10ms"}, "delay 0ms 10ms"},
		{[]string{"reorder=25%"}, "delay 0ms reorder 25%"},
		{[]string{"delay=10ms", "rate=1mbit", "dup=1%"}, "delay 10ms duplicate 1% rate 1mbit"},
	}
	for _, c := range cases {
		p, err := ParseParams(c.args)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.Netem(r); got != c.want {
			t.Errorf("%v: got %q, want %q", c.args, got, c.want)
		}
	}
}

func TestRangeDraw(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for _, v := range []string{"50ms-150ms", "500us-1ms"} {
		lo, hi := 50.0, 150.0
		if v == "500us-1ms" {
			lo, hi = 0.5, 1
		}
		for i := 0; i < 50; i++ {
			got := pick("delay", v, r)
			f, err := strconv.ParseFloat(strings.TrimSuffix(got, "ms"), 64)
			if err != nil || !strings.HasSuffix(got, "ms") || f < lo || f > hi {
				t.Fatalf("pick(%s) = %s", v, got)
			}
		}
	}
}

func TestParsePing(t *testing.T) {
	out := `PING 172.20.0.3 (172.20.0.3) 56(84) bytes of data.
64 bytes from 172.20.0.3: icmp_seq=1 ttl=64 time=210 ms
64 bytes from 172.20.0.3: icmp_seq=2 ttl=64 time=200 ms
64 bytes from 172.20.0.3: icmp_seq=3 ttl=64 time=202 ms
64 bytes from 172.20.0.3: icmp_seq=4 ttl=64 time=198 ms

--- 172.20.0.3 ping statistics ---
5 packets transmitted, 4 received, 20% packet loss, time 4005ms`
	m := parsePing(Measurement{}, out)
	if !m.Reachable || m.RTTms != 200 || m.OneWayms != 100 || m.LossPercent != 20 {
		t.Errorf("got %+v", m)
	}
	if s := m.String(); s != "RTT 200.0ms (one-way ~100.0ms), 20% loss" {
		t.Errorf("String() = %q", s)
	}
	dead := parsePing(Measurement{}, "5 packets transmitted, 0 received, 100% packet loss, time 4090ms")
	if dead.Reachable || dead.String() != "unreachable (100% packet loss)" {
		t.Errorf("got %+v", dead)
	}
}

func TestPairKey(t *testing.T) {
	if pairKey("node1", "node0") != pairKey("node0", "node1") {
		t.Error("pairKey depends on order")
	}
}
