package watch

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/trick77/ovh-restock/internal/ovh"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadConfig(t *testing.T) {
	ok := `{"datacenters":["gra"],"interval":"5m","want":[{"ram_max_gb":64,"price_max_eur":30}]}`
	c, err := LoadConfig(writeConfig(t, ok))
	if err != nil {
		t.Fatal(err)
	}
	if c.Interval.String() != "5m0s" || c.Want[0].RAMMax != 64 {
		t.Errorf("got %+v", c)
	}
	for name, body := range map[string]string{
		"unknown key": `{"datacenters":["gra"],"want":[{"ram_max":64}]}`,
		"empty want":  `{"datacenters":["gra"],"want":[{"name":"all"}]}`,
		"no dc":       `{"want":[{"ram_max_gb":64}]}`,
	} {
		if _, err := LoadConfig(writeConfig(t, body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

var ks2 = Variant{
	FQN: "24sk202.ram-64g-ecc-2133.softraid-2x450nvme", PlanCode: "24sk202", Name: "KS-2", CPU: "Intel Xeon-D 1540",
	RAM: 64, Disks: []ovh.Disk{{Count: 2, SizeGB: 450, Kind: "nvme"}}, Rent: 26.99, Setup: 18.99, Priced: true,
	Stock:    map[string]string{"gra": "72H", "rbx": "unavailable", "sbg": "1H-low"},
	OrderURL: "https://eco.ovhcloud.com/fr/kimsufi/ks-2/",
}

func TestMatches(t *testing.T) {
	unpriced := ks2
	unpriced.Priced, unpriced.Rent = false, 0
	hybrid := ks2
	hybrid.Disks = []ovh.Disk{{Count: 2, SizeGB: 4000, Kind: "hdd"}, {Count: 2, SizeGB: 450, Kind: "nvme"}}
	for _, tc := range []struct {
		name string
		w    Want
		v    Variant
		want bool
	}{
		{"ram max below", Want{RAMMax: 32}, ks2, false},
		{"ram min", Want{RAMMin: 128}, ks2, false},
		{"disk kind case", Want{Disk: "NVMe"}, ks2, true},
		{"disk size", Want{DiskMin: 1}, ks2, false},
		{"hybrid counts own kind", Want{Disk: "nvme", DiskMin: 1}, hybrid, false},
		{"cpu", Want{CPU: "xeon"}, ks2, true},
		{"price over", Want{PriceMax: 25}, ks2, false},
		{"price unknown never matches", Want{PriceMax: 1000}, unpriced, false},
		{"no price wish takes unpriced", Want{RAMMax: 64}, unpriced, true},
		{"plan by code", Want{Plans: []string{"x", "24SK202"}}, ks2, true},
	} {
		if got := tc.w.Matches(tc.v); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

func TestNear(t *testing.T) {
	pct := func(n int) *int { return &n }
	slow := ks2
	slow.Speed, slow.Rated = -39, true
	for _, tc := range []struct {
		name string
		w    Want
		v    Variant
		near bool
		why  string
	}{
		{"price just over", Want{PriceMax: 25}, ks2, true, "+1.99 € over 25"},
		{"price far over", Want{PriceMax: 20}, ks2, false, ""},
		{"ram one step under", Want{RAMMin: 128}, ks2, true, "64 GB, wants ≥ 128"},
		{"disk 10 % short", Want{DiskMin: 0.95}, ks2, true, "disk 0.9 TB, wants ≥ 0.95"},
		{"two misses", Want{PriceMax: 25, RAMMin: 128}, ks2, false, ""},
		{"matches is not near", Want{PriceMax: 30}, ks2, false, ""},
		{"too slow never near", Want{CPUMinPct: pct(-10)}, slow, false, ""},
	} {
		why, near := tc.w.Near(tc.v)
		if near != tc.near || why != tc.why {
			t.Errorf("%s: %v %q", tc.name, near, why)
		}
	}
}

func TestPlans(t *testing.T) {
	w := Want{Plans: []string{"KS-2", "ks-le-9"}}
	if u := w.UnknownPlans([]Variant{ks2}); len(u) != 1 || u[0] != "ks-le-9" {
		t.Errorf("unknown %v", u)
	}
	if err := (Want{Plans: []string{"KS-2"}}).Check(false); err != nil {
		t.Errorf("plan alone refused: %v", err)
	}
	if err := (Want{Plans: []string{" - "}}).Check(false); err == nil {
		t.Error("empty plan accepted")
	}
	if err := (Want{Name: "x"}).Check(false); err == nil {
		t.Error("no criterion accepted")
	}
}

func TestCPUMinPct(t *testing.T) {
	pct := func(n int) *int { return &n }
	v := ks2
	v.Speed, v.Rated = -39, true // KS-1's Xeon-D 1520 against the E3-1230 v6
	if (Want{CPUMinPct: pct(-10)}).Matches(v) {
		t.Error("39 % slower passed -10")
	}
	v.Speed = -5
	if !(Want{CPUMinPct: pct(-10)}).Matches(v) {
		t.Error("5 % slower failed -10")
	}
	if _, err := LoadConfig(writeConfig(t, `{"datacenters":["gra"],"want":[{"cpu_min_pct":-10}]}`)); err == nil {
		t.Error("cpu_min_pct without reference_cpu accepted")
	}
}

func TestNearMiss(t *testing.T) {
	c := Config{Want: []Want{{PriceMax: 25}}}
	if why, ok := c.NearMiss(ks2); !ok || why != "+1.99 € over 25" {
		t.Errorf("near miss %q", why)
	}
	c.Want = append(c.Want, Want{PriceMax: 30})
	if _, ok := c.NearMiss(ks2); ok {
		t.Error("near one wish, wanted by another: reported as near")
	}
	c.Want = []Want{{PriceMax: 10}}
	if _, ok := c.NearMiss(ks2); ok {
		t.Error("far over reported as near")
	}
}

func TestBuild(t *testing.T) {
	av := []ovh.Availability{
		{FQN: "a.ram-32g-x.softraid-2x450nvme", PlanCode: "a", Memory: "ram-32g-x", Storage: "softraid-2x450nvme"},
		{FQN: "b.ram-64g-x.softraid-2x450nvme", PlanCode: "b", Memory: "ram-64g-x", Storage: "softraid-2x450nvme"},
	}
	av[0].Datacenters = append(av[0].Datacenters, struct {
		Datacenter   string `json:"datacenter"`
		Availability string `json:"availability"`
	}{"gra", "72H"})
	av[1].Datacenters = append(av[1].Datacenters, struct {
		Datacenter   string `json:"datacenter"`
		Availability string `json:"availability"`
	}{"syd", "72H"})
	vs := Build(av, nil, []string{"gra"}, "")
	if len(vs) != 1 || vs[0].RAM != 32 || vs[0].Priced || vs[0].Stock["gra"] != "72H" {
		t.Fatalf("got %+v", vs)
	}
}

func TestEdges(t *testing.T) {
	c := Config{Datacenters: []string{"gra", "rbx", "sbg"}, Want: []Want{{RAMMax: 64}}}
	vs := []Variant{ks2}

	cur := Current(c, vs)
	fresh := State{}.New(cur)
	want := []Pair{{ks2.FQN, "gra"}, {ks2.FQN, "sbg"}}
	if !reflect.DeepEqual(fresh, want) {
		t.Fatalf("fresh %v", fresh)
	}

	// Evented, delivered or not: the same stock fires nothing again (a failed delivery is retried on its event).
	s := State{}.Next(cur)
	if n := s.New(Current(c, vs)); len(n) != 0 {
		t.Errorf("repeat: %v", n)
	}

	// gra sells out: it drops from the state silently, and fires again when it returns.
	out := ks2
	out.Stock = map[string]string{"gra": "unavailable", "sbg": "1H-low"}
	cur2 := Current(c, []Variant{out})
	s = s.Next(cur2)
	if len(s.Notified) != 1 {
		t.Errorf("sold out kept: %v", s.Notified)
	}
	if n := s.New(Current(c, vs)); !reflect.DeepEqual(n, []Pair{{ks2.FQN, "gra"}}) {
		t.Errorf("return: %v", n)
	}

	// A wish added later fires for stock already there, because the state holds pushes, not snapshots.
	c2 := Config{Datacenters: c.Datacenters, Want: []Want{{RAMMax: 32}}}
	s = State{}.Next(Current(c2, vs))
	if n := s.New(Current(c, vs)); len(n) != 2 {
		t.Errorf("new wish: %v", n)
	}
}

func TestMessage(t *testing.T) {
	title, body := Message([]Variant{ks2}, []Pair{{ks2.FQN, "sbg"}, {ks2.FQN, "gra"}})
	if title != "OVH: 1 server in stock" {
		t.Errorf("title %q", title)
	}
	wantBody := "KS-2 · Intel Xeon-D 1540 · 64 GB · 2×450GB NVME · 26.99 €/mo (+18.99 setup) · gra, sbg\n" +
		"https://eco.ovhcloud.com/fr/kimsufi/ks-2/"
	if body != wantBody {
		t.Errorf("body\n%s\nwant\n%s", body, wantBody)
	}

	var vs []Variant
	var fresh []Pair
	for i := range 20 {
		v := ks2
		v.FQN = strings.Repeat("x", i+1)
		vs = append(vs, v)
		fresh = append(fresh, Pair{v.FQN, "gra"})
	}
	title, body = Message(vs, fresh)
	// Each entry is ~120 characters with its link: 7 fit under Pushover's 1024.
	if title != "OVH: 20 servers in stock" || !strings.HasSuffix(body, "… and 13 more") ||
		utf8.RuneCountInString(body) > 1024 {
		t.Errorf("cap: %q / %d chars / %q", title, utf8.RuneCountInString(body), body[len(body)-20:])
	}
}

func TestFit(t *testing.T) {
	long := strings.Repeat("×", 30)
	for _, c := range []struct {
		name    string
		entries []string
		want    string
	}{
		{"none", nil, ""},
		{"the last one needs no room for the rest", []string{"a", long[:len("×")*28]}, "a\n" + long[:len("×")*28]},
		{"one dropped", []string{"a", "b", long}, "a\nb\n… and 1 more"},
		{"first one too long", []string{long + long, "b"}, long + long + "\n… and 1 more"},
	} {
		if got := Fit(c.entries, "\n", 30); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestJustListed(t *testing.T) {
	since := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	now := since.AddDate(0, 0, 6)
	late := since.AddDate(0, 0, 20)
	at := func(t time.Time) []Price { return []Price{{At: t, Rent: 10}} }
	for _, c := range []struct {
		name string
		ps   []Price
		now  time.Time
		want bool
	}{
		{"first day of tracking", at(since.Add(23 * time.Hour)), now, false},
		{"this week", at(now.Add(-time.Hour)), now, true},
		{"older than a week", at(late.Add(-8 * 24 * time.Hour)), late, false},
	} {
		if got := JustListed(c.ps, since, c.now); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
