package digest

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/trick77/ovh-restock/internal/ovh"
	"github.com/trick77/ovh-restock/internal/watch"
)

func TestDue(t *testing.T) {
	sun := time.Date(2026, 11, 29, 18, 0, 0, 0, zurich)
	for _, tc := range []struct {
		now, last time.Time
		due       bool
	}{
		{sun.Add(-time.Minute), sun.AddDate(0, 0, -1), false}, // Sunday 17:59: not yet
		{sun, sun.AddDate(0, 0, -1), true},                    // 18:00 sharp
		{sun.Add(3 * time.Hour), sun, false},                  // already sent
		{sun.AddDate(0, 0, 2), sun.AddDate(0, 0, -7), true},   // missed while down: sent late
	} {
		if got := Due(tc.now, tc.last, zurich); got != tc.due {
			t.Errorf("now %s last %s: %v", tc.now.Format(time.DateTime), tc.last.Format(time.DateTime), got)
		}
	}
}

// digestFixture is a server in stock twice in the week before nowT, and once before that.
func digestFixture() (watch.State, []watch.Variant, watch.Config) {
	st := synth(30*time.Minute, nowT.AddDate(0, 0, -8), nowT.AddDate(0, 0, -6), nowT.AddDate(0, 0, -1))
	v := watch.Variant{FQN: fqn, Name: "KS-2", RAM: 32, Disks: []ovh.Disk{{Count: 2, SizeGB: 450, Kind: "nvme"}},
		Rent: 18.99, Priced: true, Stock: map[string]string{"gra": "unavailable"}}
	st.Prices = map[string][]watch.Price{fqn: {{At: nowT.AddDate(0, 0, -20), Rent: 20.99}, {At: nowT.AddDate(0, 0, -2), Rent: 18.99}}}
	return st, []watch.Variant{v}, watch.Config{Want: []watch.Want{{PriceMax: 30}}}
}

func TestBuild(t *testing.T) {
	st, vs, c := digestFixture()
	d := Build(st, vs, c, nowT, zurich)
	if d.Empty() || len(d.Servers) != 1 || d.Servers[0].Windows != 2 || len(d.Prices) != 1 {
		t.Fatalf("digest %+v", d)
	}
	if !Build(watch.State{}, nil, c, nowT, zurich).Empty() {
		t.Error("empty week not empty")
	}
}

func TestDigestWindows(t *testing.T) {
	ago := func(d time.Duration) time.Time { return nowT.Add(-d).UTC() }
	const h = time.Hour
	_, vs, c := digestFixture()
	for _, tc := range []struct {
		name   string
		polled []watch.Span
		spans  map[string][]watch.Span
		stays  string
		dcs    []string
	}{
		{"two DCs overlapping", []watch.Span{{From: ago(90 * h), To: nowT}}, map[string][]watch.Span{
			"rbx": {{From: ago(50 * h), To: ago(48 * h), Gone: ago(47 * h)}},
			"gra": {{From: ago(48 * h), To: ago(46 * h), Gone: ago(45 * h)}}}, "5h", []string{"gra", "rbx"}},
		{"across a polling pause", []watch.Span{{From: ago(90 * h), To: ago(40 * h)}, {From: ago(30 * h), To: nowT}},
			map[string][]watch.Span{"gra": {{From: ago(50 * h), To: ago(40 * h)},
				{From: ago(30 * h), To: ago(21 * h), Gone: ago(20 * h), Quiet: true}}}, "30h", []string{"gra"}},
		{"began before the week, ended in it", []watch.Span{{From: ago(600 * h), To: nowT}},
			map[string][]watch.Span{"gra": {{From: ago(200 * h), To: ago(101 * h), Gone: ago(100 * h)}}}, "4d", []string{"gra"}},
		{"a DC gone before the week", []watch.Span{{From: ago(600 * h), To: nowT}}, map[string][]watch.Span{
			"rbx": {{From: ago(480 * h), To: ago(433 * h), Gone: ago(432 * h)}},
			"gra": {{From: ago(480 * h), To: ago(h), Gone: nowT}}}, "20d", []string{"gra"}},
		{"open since before the week, another DC came in it", []watch.Span{{From: ago(600 * h), To: nowT}},
			map[string][]watch.Span{"gra": {{From: ago(300 * h), To: nowT}}, "rbx": {{From: ago(50 * h), To: nowT}}},
			"", []string{"gra", "rbx"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := watch.State{PolledAt: nowT, Polled: tc.polled, Spans: map[string]map[string][]watch.Span{fqn: tc.spans}}
			d := Build(st, vs, c, nowT, zurich)
			if len(d.Servers) != 1 {
				t.Fatalf("servers %+v", d.Servers)
			}
			if s := d.Servers[0]; s.Windows != 1 || s.Stays != tc.stays || !slices.Equal(s.DCs, tc.dcs) {
				t.Errorf("got %+v, want 1 window, %q in %v", s, tc.stays, tc.dcs)
			}
		})
	}
}

// A server that stayed in stock all week is no news: neither a switch between 1H and 72H nor a polling pause is.
func TestDigestStayedInStock(t *testing.T) {
	ago := func(d time.Duration) time.Time { return nowT.Add(-d).UTC() }
	const h = time.Hour
	_, vs, c := digestFixture()
	all := []watch.Span{{From: ago(400 * h), To: nowT}}
	for _, tc := range []struct {
		name   string
		polled []watch.Span
		spans  []watch.Span
	}{
		{"one span", all, []watch.Span{{From: ago(300 * h), To: nowT}}},
		{"1H to 72H", all, []watch.Span{{From: ago(300 * h), To: ago(50 * h)}, {From: ago(50 * h), To: nowT, Slow: true}}},
		{"polling pause", []watch.Span{{From: ago(400 * h), To: ago(40 * h)}, {From: ago(30 * h), To: nowT}},
			[]watch.Span{{From: ago(300 * h), To: ago(40 * h)}, {From: ago(30 * h), To: nowT, Quiet: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := watch.State{PolledAt: nowT, Polled: tc.polled,
				Spans: map[string]map[string][]watch.Span{fqn: {"gra": tc.spans}}}
			if d := Build(st, vs, c, nowT, zurich); !d.Empty() {
				t.Errorf("digest %+v, want empty", d)
			}
		})
	}
}

// A price change is in the digest without a stock window that week.
func TestDigestPriceWithoutStock(t *testing.T) {
	st, vs, c := digestFixture()
	quiet := vs[0]
	quiet.FQN, quiet.Name, quiet.Rent = "y", "KS-4", 24.99
	st.Prices["y"] = []watch.Price{{At: nowT.AddDate(0, 0, -20), Rent: 27.99}, {At: nowT.AddDate(0, 0, -1), Rent: 24.99}}
	// In stock before the week, not in it.
	old := nowT.AddDate(0, 0, -10).UTC()
	addSpan(&st, "y", "gra", watch.Span{From: old, To: old.Add(time.Hour), Gone: old.Add(time.Hour)})
	d := Build(st, append(vs, quiet), c, nowT, zurich)
	if len(d.Servers) != 1 || d.Servers[0].Name != "KS-2" {
		t.Errorf("servers %+v, want the one with a stock window", d.Servers)
	}
	if len(d.Prices) != 2 || !strings.HasPrefix(d.Prices[1], "KS-4") || !strings.HasSuffix(d.Prices[1], "27.99 → 24.99 €") {
		t.Errorf("prices %q", d.Prices)
	}
	if _, body := Message(d); !strings.Contains(body, "27.99 → 24.99 €") {
		t.Errorf("body lacks the price change: %s", body)
	}
}

func TestMessage(t *testing.T) {
	day := func(n int) time.Time { return nowT.AddDate(0, 0, -n).UTC() }
	st := watch.State{Since: day(30), AllSince: day(30), PolledAt: nowT, Polled: []watch.Span{{From: day(30), To: nowT}}}
	// stay adds a stretch in stock in dc from n days before nowT on; 0 minutes: still in stock.
	stay := func(fqn, dc string, n, minutes int) {
		sp := watch.Span{From: day(n), To: nowT}
		if minutes > 0 {
			sp.To = sp.From.Add(time.Duration(minutes) * time.Minute)
			sp.Gone = sp.To
		}
		addSpan(&st, fqn, dc, sp)
	}
	server := func(name string, ram int, rent float64, d ovh.Disk) watch.Variant {
		return watch.Variant{FQN: name, Name: name, RAM: ram, Disks: []ovh.Disk{d}, Rent: rent, Priced: rent > 0}
	}
	nvme := ovh.Disk{Count: 2, SizeGB: 450, Kind: "nvme"}
	ssd := ovh.Disk{Count: 2, SizeGB: 960, Kind: "ssd"}
	hdd := ovh.Disk{Count: 2, SizeGB: 2000, Kind: "hdd"}
	vs := []watch.Variant{server("KS-2", 32, 18.99, nvme), server("KS-3", 32, 25, ssd), server("KS-4", 64, 31.50, ssd),
		server("KS-5", 32, 32, hdd), server("KS-6", 32, 0, hdd)}
	stay("KS-2", "gra", 6, 20)
	stay("KS-2", "rbx", 1, 40)
	stay("KS-3", "gra", 3, 30)
	stay("KS-3", "gra", 2, 30)
	stay("KS-4", "gra", 2, 30)
	stay("KS-6", "waw", 1, 0)
	st.Prices = map[string][]watch.Price{
		"KS-2": {{At: day(20), Rent: 20.99}, {At: day(2), Rent: 18.99}},
		"KS-5": {{At: day(3), Rent: 32}},
	}
	// The plan wish takes KS-6 without a price.
	c := watch.Config{Want: []watch.Want{{PriceMax: 30}, {Plans: []string{"KS-6"}}}}

	title, body := Message(Build(st, vs, c, nowT, zurich))
	want := strings.Join([]string{
		"Price: KS-2 32 GB 2×450GB NVME: 20.99 → 18.99 €",
		"New just above: KS-5 32 GB 2×2TB HDD, 32.00 € (+2.00 € over 30)",
		"KS-2 32 GB 2×450GB NVME, 18.99 €: 2 restock windows, 20m–40m, gra, rbx",
		"KS-3 32 GB 2×960GB SSD, 25.00 €: 2 restock windows, 30m, gra",
		"KS-4 64 GB 2×960GB SSD, 31.50 €: 1 restock window, 30m, gra (just above: +1.50 € over 30)",
		"KS-6 32 GB 2×2TB HDD, price unknown: 1 restock window, waw",
	}, "\n")
	if title != "OVH week 48" || body != want {
		t.Errorf("%s\n%s\nwant\n%s", title, body, want)
	}
}

// A digest too long loses servers from the end, never the price change or the new server.
func TestMessageCut(t *testing.T) {
	d := Digest{Week: "48", Prices: []string{"KS-2 32 GB 2×450GB NVME: 20.99 → 18.99 €"},
		New: []string{"KS-5 32 GB 2×2TB HDD, 32.00 € (+2.00 € over 30)"}}
	all := []string{"Price: " + d.Prices[0], "New just above: " + d.New[0]}
	for i := range 40 {
		all = append(all, fmt.Sprintf("KS-%d 32 GB 2×450GB NVME, 18.99 €: 2 restock windows, 20m–40m, gra", i))
		d.Servers = append(d.Servers, Server{Name: fmt.Sprintf("KS-%d", i), Config: "32 GB 2×450GB NVME", Price: "18.99 €",
			Windows: 2, Stays: "20m–40m", DCs: []string{"gra"}})
	}
	_, body := Message(d)
	if c := utf8.RuneCountInString(body); c > maxDigest {
		t.Errorf("%d characters", c)
	}
	lines := strings.Split(body, "\n")
	kept := len(lines) - 1
	// At least one server line stays next to the two others.
	if kept < 3 || lines[kept] != fmt.Sprintf("… and %d more", len(all)-kept) {
		t.Fatalf("%d lines, last %q", len(lines), lines[kept])
	}
	if !slices.Equal(lines[:kept], all[:kept]) {
		t.Errorf("got\n%s\nwant\n%s", body, strings.Join(all[:kept], "\n"))
	}
}
