package main

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trick77/toolkit/notify"

	"github.com/trick77/ovh-restock/internal/ovh"
	"github.com/trick77/ovh-restock/internal/watch"
)

// wantedSection is the page's "Wanted and in stock" table.
func wantedSection(body string) string {
	_, s, _ := strings.Cut(body, "<h2>Wanted and in stock</h2>")
	s, _, _ = strings.Cut(s, "<h2>Wishes</h2>")
	return s
}

func TestPage(t *testing.T) {
	ch, err := notify.NewChannels([]string{"ntfy://user:s3cret@ntfy.example.com/topic"})
	if err != nil {
		t.Fatal(err)
	}
	ks2 := watch.Variant{FQN: "24sk202.x", PlanCode: "24sk202", Name: "KS-2", CPU: "Intel Xeon-D 1540", RAM: 64,
		Disks: []ovh.Disk{{Count: 2, SizeGB: 450, Kind: "nvme"}}, Rent: 26.99, Priced: true,
		Stock: map[string]string{"gra": "72H"}, OrderURL: "https://eco.ovhcloud.com/fr/kimsufi/ks-2/"}
	gone := ks2
	gone.FQN, gone.Name, gone.Stock = "gone", "KS-GONE", map[string]string{"gra": "unavailable"}
	cfg := watch.Config{Datacenters: []string{"gra"}, Interval: watch.Duration(2 * time.Minute),
		Want: []watch.Want{{Name: "cheap", PriceMax: 30}}, ReferenceCPU: "Intel Xeon E3-1230 v6"}
	// Three hours of history: KS-2 came into gra an hour ago, after a price cut.
	now := time.Now()
	vs := []watch.Variant{ks2, gone}
	var s watch.State
	for t := now.Add(-3 * time.Hour); t.Before(now.Add(-time.Hour)); t = t.Add(2 * time.Minute) {
		s = s.Observe([]watch.Variant{gone}, t, 2*time.Minute)
	}
	old := ks2
	old.Rent = 28.99
	s = s.ObservePrices([]watch.Variant{old}, now.Add(-3*time.Hour))
	s = s.ObservePrices(vs, now.Add(-2*time.Hour))
	for t := now.Add(-time.Hour); !t.After(now); t = t.Add(2 * time.Minute) {
		s = s.Observe(vs, t, 2*time.Minute)
	}
	s = s.AddEvent(watch.Event{At: now.Add(-time.Hour), Kind: watch.KindRestock, Title: "OVH: 1 server in stock",
		Body: "KS-2 · gra\nhttps://eco.ovhcloud.com/fr/kimsufi/ks-2/", Delivery: "failed on channel 1 (ntfy)", Retry: true,
		Items: watch.Items(vs, []watch.Pair{{FQN: ks2.FQN, DC: "gra"}})})
	w := &watcher{cfg: cfg, channels: ch, off: []string{"smtp"}, variants: vs, polledAt: now, catalogAt: now, state: s}
	get := func(path string) string {
		rec := httptest.NewRecorder()
		w.routes().ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	body := get("/")
	for _, want := range []string{"<title>OVH restock" + sep + "1 in stock</title>", "KS-2", "26.99", "8C/16T",
		"↓2.00", "failed on channel 1 (ntfy) · retrying"} {
		if !strings.Contains(body, want) {
			t.Errorf("/ lacks %q", want)
		}
	}
	if strings.Contains(wantedSection(body), "KS-GONE") {
		t.Error("/ lists a sold-out variant under wanted")
	}
	if strings.Contains(body, "s3cret") || strings.Contains(body, "ntfy.example.com") {
		t.Error("page leaks the notify URL")
	}
	if !strings.Contains(get("/?days=7"), "Last 7 days") {
		t.Error("?days=7 not the 7-day view")
	}
	if !strings.Contains(get("/?all=1"), "KS-GONE") {
		t.Error("?all=1 lacks the sold-out variant")
	}

	rec := httptest.NewRecorder()
	w.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/icon.svg", nil))
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("icon: %d %q", rec.Code, rec.Header())
	}
}

// Just above a wish and in stock: under the wanted ones, with what it misses; not counted. Sold out: absent.
func TestPageNear(t *testing.T) {
	base := watch.Variant{PlanCode: "24sk202", CPU: "Intel Xeon-D 1540", RAM: 64, Priced: true,
		Disks: []ovh.Disk{{Count: 2, SizeGB: 450, Kind: "nvme"}}, Stock: map[string]string{"gra": "1H-low"}}
	wanted, near, gone := base, base, base
	wanted.FQN, wanted.Name, wanted.Rent = "w", "KS-WANT", 26.99
	near.FQN, near.Name, near.Rent = "n", "KS-NEAR", 31.99
	gone.FQN, gone.Name, gone.Rent, gone.Stock = "g", "KS-GONE", 31.99, map[string]string{"gra": "unavailable"}
	vs := []watch.Variant{near, gone, wanted}
	now := time.Now()
	w := &watcher{cfg: watch.Config{Datacenters: []string{"gra"}, Interval: watch.Duration(2 * time.Minute),
		Want: []watch.Want{{Name: "cheap", PriceMax: 30}}}, variants: vs, polledAt: now, catalogAt: now,
		state: watch.State{}.Observe(vs, now, 2*time.Minute)}
	rec := httptest.NewRecorder()
	w.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	body := rec.Body.String()
	if !strings.Contains(body, "<title>OVH restock"+sep+"1 in stock</title>") {
		t.Error("the just-above one is counted in the title")
	}
	s := wantedSection(body)
	if wi, ni := strings.Index(s, "KS-WANT"), strings.Index(s, "KS-NEAR"); wi < 0 || ni < wi {
		t.Errorf("KS-NEAR not under KS-WANT (%d, %d)", wi, ni)
	}
	if !strings.Contains(s, "just above: &#43;1.99 € over 30") || strings.Contains(s, "KS-GONE") {
		t.Error("wrong rows in the wanted section")
	}
}

func TestCompact(t *testing.T) {
	for d, want := range map[time.Duration]string{
		30 * time.Second: "<1m", 100 * time.Minute: "1h 40m", 30 * time.Hour: "30h", 72 * time.Hour: "3d",
	} {
		if got := compact(d); got != want {
			t.Errorf("compact(%s) = %q, want %q", d, got, want)
		}
	}
	for _, tc := range []struct {
		v, ref int
		want   string
	}{{120, 100, "↑ 20 %"}, {103, 100, "≈"}} {
		if got := pct(tc.v, tc.ref, "x").Text; got != tc.want {
			t.Errorf("pct(%d, %d) = %q", tc.v, tc.ref, got)
		}
	}
}

func TestStockFacts(t *testing.T) {
	const day = 24 * time.Hour
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	// in is stock from ago before now for stay, seen gone.
	in := func(ago, stay time.Duration) watch.Span {
		from := now.Add(-ago)
		return watch.Span{From: from, To: from.Add(stay - 2*time.Minute), Gone: from.Add(stay)}
	}
	running := func(ago time.Duration) watch.Span { return watch.Span{From: now.Add(-ago), To: now} }
	unseen := in(2*day, 10*time.Minute) // in stock at the first poll after a start: no "in" in the log
	unseen.Quiet = true
	cut := watch.Span{From: now.Add(-2 * day), To: now.Add(-2*day + time.Hour)} // a pause ended it
	slow := watch.Span{From: now.Add(-time.Hour), To: now, Slow: true}
	several := map[string][]watch.Span{"gra": {in(20*day, 5*time.Minute), in(6*day, 21*time.Minute), in(time.Hour, 42*time.Minute)}}

	for _, tc := range []struct {
		name  string
		spans map[string][]watch.Span
		days  int
		want  []cell
	}{
		{"30 days", several, 30, []cell{{Text: "3 restocks in 30 days"}, {Text: "stays 21m (median)", Title: "5m–42m"},
			{Text: "last 18m ago", Title: abs(now.Add(-18 * time.Minute))}}},
		{"7 days", several, 7, []cell{{Text: "2 restocks in 7 days"}, {Text: "stays 31m (median)", Title: "21m–42m"},
			{Text: "last 18m ago", Title: abs(now.Add(-18 * time.Minute))}}},
		{"one", map[string][]watch.Span{"gra": {in(day, 21*time.Minute)}}, 30, []cell{{Text: "1 restock in 30 days"},
			{Text: "stayed 21m"}, {Text: "last 23h ago", Title: abs(now.Add(-day + 21*time.Minute))}}},
		{"running", map[string][]watch.Span{"gra": {running(time.Hour)}}, 30,
			[]cell{{Text: "1 restock in 30 days"}, {Text: "in stock now"}}},
		{"running after a closed one", map[string][]watch.Span{"gra": {in(day, 21*time.Minute), running(time.Hour)}}, 30,
			[]cell{{Text: "2 restocks in 30 days"}, {Text: "stayed 21m"}, {Text: "in stock now"}}},
		{"began before the view", map[string][]watch.Span{"gra": {in(9*day, 4*day)}}, 7, []cell{{Text: "1 restock in 7 days"},
			{Text: "stayed 4d"}, {Text: "last 5d ago", Title: abs(now.Add(-5 * day))}}},
		{"two DCs at once", map[string][]watch.Span{"gra": {in(day, 20*time.Minute)}, "rbx": {in(day-5*time.Minute, 25*time.Minute)}},
			30, []cell{{Text: "1 restock in 30 days"}, {Text: "stayed 30m"}, {Text: "last 23h ago", Title: abs(now.Add(-day + 30*time.Minute))}}},
		{"gone in one DC, running in the other", map[string][]watch.Span{"gra": {in(time.Hour, 20*time.Minute)}, "rbx": {running(time.Hour)}},
			30, []cell{{Text: "1 restock in 30 days"}, {Text: "in stock now"}}},
		{"1H to 72H", map[string][]watch.Span{"gra": {{From: now.Add(-2 * time.Hour), To: now.Add(-time.Hour)}, slow}},
			30, []cell{{Text: "1 restock in 30 days"}, {Text: "in stock now"}}},
		{"came in unseen", map[string][]watch.Span{"gra": {unseen}}, 30, []cell{{Text: "1 restock in 30 days"},
			{Text: "last 47h ago", Title: abs(now.Add(-2*day + 10*time.Minute))}}},
		{"went unseen", map[string][]watch.Span{"gra": {cut}}, 30, []cell{{Text: "1 restock in 30 days"},
			{Text: "last 47h ago", Title: abs(now.Add(-2*day + time.Hour))}}},
		{"cut in one DC at the poll that saw it gone in the other", map[string][]watch.Span{"gra": {cut},
			"rbx": {{From: cut.From, To: cut.To.Add(-5 * time.Minute), Gone: cut.To}}}, 30,
			[]cell{{Text: "1 restock in 30 days"}, {Text: "last 47h ago", Title: abs(cut.To)}}},
		{"none in the view", map[string][]watch.Span{"gra": {in(9*day, time.Hour)}}, 7, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := watch.State{PolledAt: now}
			if got := stockFacts(tc.spans, s, true, now, time.Duration(tc.days)*24*time.Hour); !slices.Equal(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

// Each letter is a poll 5 minutes after the one before: i in stock, o sold out; "_" is a two-hour pause.
func TestStockFacts_pause(t *testing.T) {
	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, polls string
		out         bool // not in stock on the page
		want        []string
	}{
		{"three pauses in stock", "oii_ii_ii_ii", false, []string{"1 restock in 30 days", "in stock now"}},
		{"in stock from the first poll on", "ii_ii", false, []string{"1 restock in 30 days", "in stock now"}},
		{"both ends seen", "oii_iio", false, []string{"1 restock in 30 days", "stayed 2h 15m", "last <1m ago"}},
		{"start unseen", "ii_iio", false, []string{"1 restock in 30 days", "last <1m ago"}},
		{"gone in the pause", "oii_oo", false, []string{"1 restock in 30 days", "last 2h 5m ago"}},
		{"gone before the pause", "oiio_ii", false, []string{"2 restocks in 30 days", "stayed 10m", "in stock now"}},
		{"sold out between two pauses", "oii_oo_ii", false, []string{"2 restocks in 30 days", "in stock now"}},
		{"spans open, not in stock", "oii", true, []string{"1 restock in 30 days", "last <1m ago"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s watch.State
			now := start
			for _, c := range tc.polls {
				if c == '_' {
					now = now.Add(2*time.Hour - 5*time.Minute)
					continue
				}
				now = now.Add(5 * time.Minute)
				stock := map[string]string{"gra": "unavailable"}
				if c == 'i' {
					stock["gra"] = "1H-low"
				}
				s = s.Observe([]watch.Variant{{FQN: "x", Stock: stock}}, now, 5*time.Minute)
			}
			var got []string
			for _, c := range stockFacts(s.Spans["x"], s, !tc.out, now, 30*24*time.Hour) {
				got = append(got, c.Text)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

// The bar ends at now, and stock that came in at the last poll still shows at its edge. Sold out all along: quiet.
func TestHistory(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ks := func(name string) watch.Variant {
		return watch.Variant{FQN: name, Name: name, PlanCode: name, Stock: map[string]string{"gra": "unavailable"}}
	}
	s := watch.State{Since: now.AddDate(0, 0, -60), AllSince: now.AddDate(0, 0, -60), PolledAt: now,
		Polled: []watch.Span{{From: now.AddDate(0, 0, -60), To: now}},
		Spans: map[string]map[string][]watch.Span{
			"KS-NOW": {"gra": {{From: now, To: now}}},
			"KS-OLD": {"gra": {{From: now.AddDate(0, 0, -20), To: now.AddDate(0, 0, -19), Gone: now.AddDate(0, 0, -19)}}},
		}}
	scope := []watch.Variant{ks("KS-NOW"), ks("KS-OLD"), ks("KS-NEVER")}
	for _, tc := range []struct {
		days          int
		active, quiet []string
	}{
		{30, []string{"KS-NOW", "KS-OLD"}, []string{"KS-NEVER"}},
		{7, []string{"KS-NOW"}, []string{"KS-OLD", "KS-NEVER"}},
	} {
		hv, quiet, axis, width := history(scope, nil, s, now, time.Duration(tc.days)*24*time.Hour)
		var active []string
		for _, h := range hv {
			active = append(active, h.Name)
			if len(h.Facts) == 0 {
				t.Errorf("%d days: %s has no facts", tc.days, h.Name)
			}
			for _, r := range h.Rows[0].Rects {
				if r.X < 0 || r.W < 1 || r.X+r.W > width {
					t.Errorf("%d days: %s: %+v outside the bar (%d)", tc.days, h.Name, r, width)
				}
			}
		}
		if !slices.Equal(active, tc.active) || !slices.Equal(quiet, tc.quiet) {
			t.Errorf("%d days: active %v, quiet %v", tc.days, active, quiet)
		}
		if width != tc.days*24*60 {
			t.Errorf("%d days: width %d", tc.days, width)
		}
		if len(axis) != 5 || axis[0] != now.AddDate(0, 0, -tc.days).Local().Format("02.01.") || axis[4] != now.Local().Format("02.01.") {
			t.Errorf("%d days: axis %v", tc.days, axis)
		}
	}
	for avail, want := range map[string]string{"1H-low": "in stock now", "unavailable": "last <1m ago"} {
		v := ks("KS-NOW")
		v.Stock["gra"] = avail
		hv, _, _, _ := history([]watch.Variant{v}, nil, s, now, 7*24*time.Hour)
		if f := hv[0].Facts; f[len(f)-1].Text != want {
			t.Errorf("%s: facts %+v, want %q last", avail, f, want)
		}
	}
}

// eveningWatcher is KS-4 with 17 days of the evening-leaning arrivals the live page showed in 2026-12.
func eveningWatcher(now time.Time) *watcher {
	ks4 := watch.Variant{FQN: "24sk40-v1.x", PlanCode: "24sk40-v1", Name: "KS-4", CPU: "Intel Xeon-E3 1230 v6", RAM: 16,
		Disks: []ovh.Disk{{Count: 2, SizeGB: 450, Kind: "nvme"}}, Rent: 16.99, Priced: true}
	day0 := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local).AddDate(0, 0, -18)
	var ins []time.Time
	for _, a := range [][3]int{{0, 21, 30}, {1, 3, 9}, {1, 4, 50}, {3, 14, 9}, {4, 17, 37}, {4, 20, 27}, {6, 18, 41},
		{8, 14, 10}, {11, 19, 37}, {11, 20, 15}, {12, 17, 34}, {12, 18, 29}, {13, 10, 8}, {13, 15, 52}, {13, 20, 37},
		{14, 17, 52}, {14, 22, 27}, {16, 3, 11}} {
		ins = append(ins, time.Date(day0.Year(), day0.Month(), day0.Day()+a[0], a[1], a[2], 0, 0, time.Local))
	}
	var s watch.State
	for t := day0.Add(-time.Hour); !t.After(now); t = t.Add(5 * time.Minute) {
		v := ks4
		v.Stock = map[string]string{"gra": "unavailable"}
		for _, a := range ins {
			if !t.Before(a) && t.Before(a.Add(15*time.Minute)) {
				v.Stock = map[string]string{"gra": "1H-low"}
			}
		}
		s = s.Observe([]watch.Variant{v}, t, 5*time.Minute)
	}
	ks4.Stock = map[string]string{"gra": "unavailable"}
	cfg := watch.Config{Datacenters: []string{"gra"}, Interval: watch.Duration(5 * time.Minute),
		Want: []watch.Want{{Name: "cheap", PriceMax: 30}}, ReferenceCPU: "Intel Xeon E3-1230 v6"}
	return &watcher{cfg: cfg, variants: []watch.Variant{ks4}, polledAt: now, catalogAt: now, state: s}
}

// The history counts what was, it names no coming restock.
func TestPageHistory(t *testing.T) {
	w := eveningWatcher(time.Now())
	never := w.variants[0]
	never.FQN, never.Name = "never", "KS-NEVER"
	w.variants = append(w.variants, never)
	rec := httptest.NewRecorder()
	w.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	body := rec.Body.String()
	_, hist, _ := strings.Cut(body, "<h2>History</h2>")
	hist, _, _ = strings.Cut(hist, "</section>")
	for _, want := range []string{"<span>18 restocks in 30 days</span>", `<span title="15m–15m">stays 15m (median)</span>`,
		`viewBox="0 0 43200 1"`, "1 more servers without stock in 30 days: KS-NEVER"} {
		if !strings.Contains(hist, want) {
			t.Errorf("history lacks %q", want)
		}
	}
	if n := strings.Count(hist, `class="hv"`); n != 1 {
		t.Errorf("%d blocks, want KS-4's only", n)
	}
	for _, bad := range []string{"Pattern", "Tendency", "none found so far", "tends to come", "Next likely", "Predicted window",
		"h-next", "h-tod", "nofc", "h-future"} {
		if strings.Contains(body, bad) {
			t.Errorf("/ has %q", bad)
		}
	}
}
