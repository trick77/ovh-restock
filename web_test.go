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

// wantedSection is the page's table of what is in stock.
func wantedSection(body string) string {
	_, s, _ := strings.Cut(body, `id="stock"`)
	s, _, _ = strings.Cut(s, "</section>")
	return s
}

// nav is the page's menu.
func nav(body string) string {
	_, s, _ := strings.Cut(body, "<nav")
	s, _, _ = strings.Cut(s, "</nav>")
	return s
}

func request(w *watcher, path string) (int, string) {
	rec := httptest.NewRecorder()
	w.routes().ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	return rec.Code, rec.Body.String()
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
		t.Helper()
		code, body := request(w, path)
		if code != 200 {
			t.Fatalf("%s: %d", path, code)
		}
		return body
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
	if !strings.Contains(get("/history"), `<a href="?days=7">7 days</a><b>30 days</b>`) {
		t.Error("30 days not the default, or not after 7")
	}
	if !strings.Contains(get("/catalog"), "KS-GONE") {
		t.Error("/catalog lacks the sold-out variant")
	}

	// The range picked stays for the next visit.
	rec := httptest.NewRecorder()
	w.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/history?days=7", nil))
	again := httptest.NewRequest("GET", "/history", nil)
	for _, c := range rec.Result().Cookies() {
		again.AddCookie(c)
	}
	next := httptest.NewRecorder()
	w.routes().ServeHTTP(next, again)
	for path, week := range map[string]string{"/history?days=7": rec.Body.String(), "/history with the cookie": next.Body.String()} {
		if !strings.Contains(week, "Last 7 days") || !strings.Contains(week, `<b>7 days</b><a href="?days=30">30 days</a>`) {
			t.Errorf("%s: not the 7-day view", path)
		}
	}

	rec = httptest.NewRecorder()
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
	for _, path := range []string{"/", "/history", "/wishes", "/catalog"} {
		_, body := request(w, path)
		if !strings.Contains(body, "<title>OVH restock"+sep+"1 in stock</title>") {
			t.Errorf("%s: title not 1 in stock", path)
		}
		if !strings.Contains(nav(body), `>Overview<span title="1 wanted in stock">1</span></a>`) {
			t.Errorf("%s: menu count not 1: %s", path, nav(body))
		}
	}
	_, body := request(w, "/")
	s := wantedSection(body)
	if wi, ni := strings.Index(s, "KS-WANT"), strings.Index(s, "KS-NEAR"); wi < 0 || ni < wi {
		t.Errorf("KS-NEAR not under KS-WANT (%d, %d)", wi, ni)
	}
	if !strings.Contains(s, "just above: &#43;1.99 € over 30") || strings.Contains(s, "KS-GONE") {
		t.Error("wrong rows in the wanted section")
	}
	w.variants = []watch.Variant{near, gone}
	if _, body := request(w, "/"); !strings.Contains(nav(body), ">Overview</a>") {
		t.Errorf("a count without wanted stock: %s", nav(body))
	}
}

func TestPageViews(t *testing.T) {
	// KS-NEW, listed two hours ago just above the wish, gives the wishes their Almost; KS-4's cut the price table.
	now := time.Now()
	w := eveningWatcher(now)
	ks4 := w.variants[0]
	near := ks4
	near.FQN, near.Name, near.Rent = "near", "KS-NEW", 31.99
	old := ks4
	old.Rent = 18.99
	w.variants = []watch.Variant{ks4, near}
	w.state = w.state.ObservePrices([]watch.Variant{old}, now.AddDate(0, 0, -10)).ObservePrices(w.variants, now.Add(-2*time.Hour))

	views := []struct {
		path, entry string
		sections    []string
	}{
		{"/", `<a href="./" aria-current="page">Overview`, []string{`<div class="now">`, "<h2>Activity</h2>"}},
		{"/history", `<a href="history" aria-current="page">History`, []string{"<h2>History</h2>"}},
		{"/wishes", `<a href="wishes" aria-current="page">Wishes`, []string{"<h2>Wishes</h2>", "<h2>Almost</h2>"}},
		{"/catalog", `<a href="catalog" aria-current="page">Catalog`, []string{"<h2>Price changes</h2>", "<h2>All 2 variants</h2>"}},
	}
	for _, v := range views {
		t.Run(v.path, func(t *testing.T) {
			code, body := request(w, v.path)
			if code != 200 {
				t.Fatalf("status %d", code)
			}
			if !strings.Contains(nav(body), v.entry) || strings.Count(body, `aria-current="page"`) != 1 {
				t.Errorf("menu marks the wrong entry: %s", nav(body))
			}
			for _, o := range views {
				for _, s := range o.sections {
					if got, want := strings.Contains(body, s), o.path == v.path; got != want {
						t.Errorf("%s there: %v, want %v", s, got, want)
					}
				}
			}
			if strings.Contains(body, "ZgotmplZ") { // html/template refused a value
				t.Error("has ZgotmplZ")
			}
		})
	}
	// In stock its table is on the overview only.
	ks4.Stock = map[string]string{"gra": "1H-low"}
	w.variants = []watch.Variant{ks4, near}
	for _, v := range views {
		if _, body := request(w, v.path); strings.Contains(body, `id="stock"`) != (v.path == "/") {
			t.Errorf("%s: stock table there: %v", v.path, v.path != "/")
		}
	}
	if code, _ := request(w, "/nope"); code != 404 {
		t.Errorf("/nope: %d", code)
	}
}

// Every view carries the same version: an open tab reloads when it changes, not when it moves between views.
func TestPageVersion(t *testing.T) {
	w := eveningWatcher(time.Now())
	for _, path := range []string{"/", "/history", "/wishes", "/catalog"} {
		_, body := request(w, path)
		_, v, _ := strings.Cut(body, `<html lang="en" data-v="`)
		v, _, _ = strings.Cut(v, `"`)
		if v == "" || v != pageVersion {
			t.Errorf("%s: version %q, want %q", path, v, pageVersion)
		}
	}
}

// After a restart the state is there, the first poll and catalog are not: the views wait, they claim nothing.
func TestPageNotReady(t *testing.T) {
	ready := eveningWatcher(time.Now())
	const waiting = "Waiting for OVH’s data. Stock and prices show after the first poll and catalog."
	for _, tc := range []struct {
		name string
		w    *watcher
	}{
		{"no poll, no catalog", &watcher{cfg: ready.cfg, state: ready.state}},
		{"no catalog", &watcher{cfg: ready.cfg, state: ready.state, variants: ready.variants, polledAt: ready.polledAt}},
	} {
		for _, path := range []string{"/history", "/wishes", "/catalog"} {
			_, body := request(tc.w, path)
			if strings.Count(body, waiting) != 1 {
				t.Errorf("%s: %s lacks the waiting line", tc.name, path)
			}
			for _, claim := range []string{"No wanted variant was in stock", "No watched variant meets this wish", "All 0 variants", "<table"} {
				if strings.Contains(body, claim) {
					t.Errorf("%s: %s says %q", tc.name, path, claim)
				}
			}
		}
	}
	for _, path := range []string{"/history", "/wishes", "/catalog"} {
		if _, body := request(ready, path); strings.Contains(body, waiting) {
			t.Errorf("%s still waits with a poll and a catalog in", path)
		}
	}
}

func TestPagePriceChanges(t *testing.T) {
	now := time.Now()
	const changes = maxPriceChanges + 3
	v := watch.Variant{FQN: "x", PlanCode: "x", Name: "KS-X", RAM: 16, Priced: true}
	var s watch.State
	for i := range changes + 1 {
		v.Rent = 10 + float64(i)
		s = s.ObservePrices([]watch.Variant{v}, now.Add(time.Duration(i-changes-1)*time.Hour))
	}
	w := &watcher{cfg: watch.Config{Interval: watch.Duration(2 * time.Minute)}, variants: []watch.Variant{v},
		polledAt: now, catalogAt: now, state: s}
	for _, tc := range []struct {
		path string
		rows int
		link bool
	}{{"/catalog", maxPriceChanges, true}, {"/catalog?all=1", changes, false}} {
		_, body := request(w, tc.path)
		_, prices, _ := strings.Cut(body, "<h2>Price changes</h2>")
		prices, _, _ = strings.Cut(prices, "</section>")
		if n := strings.Count(prices, `<span class="old">`); n != tc.rows {
			t.Errorf("%s: %d price changes, want %d", tc.path, n, tc.rows)
		}
		if got := strings.Contains(prices, `href="?all=1">all price changes</a>`); got != tc.link {
			t.Errorf("%s: link to all there: %v", tc.path, got)
		}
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
		{"came in unseen", map[string][]watch.Span{"gra": {unseen}}, 30, []cell{{Text: "1 restock in 30 days"},
			{Text: "last 47h ago", Title: abs(now.Add(-2*day + 10*time.Minute))}}},
		{"went unseen", map[string][]watch.Span{"gra": {cut}}, 30, []cell{{Text: "1 restock in 30 days"},
			{Text: "last 47h ago", Title: abs(now.Add(-2*day + time.Hour))}}},
		{"none in the view", map[string][]watch.Span{"gra": {in(9*day, time.Hour)}}, 7, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := watch.State{PolledAt: now, Spans: map[string]map[string][]watch.Span{"x": tc.spans}}
			if got := stockFacts("x", s, true, now, time.Duration(tc.days)*24*time.Hour); !slices.Equal(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

func TestHeadline(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.Local)
	ago := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	v := func(name, avail string) watch.Variant {
		return watch.Variant{FQN: name, Name: name, Rent: 28.99, Priced: true, Stock: map[string]string{"gra": avail}}
	}
	stay := func(from, to int) watch.Span { return watch.Span{From: ago(from), To: ago(to + 2), Gone: ago(to)} }
	s := watch.State{Since: ago(100000), PolledAt: now,
		Seen: map[string]watch.Seen{
			"C": {Since: ago(507), Last: ago(487)}, "OLD": {Since: ago(170000), Last: ago(169000)}},
		Spans: map[string]map[string][]watch.Span{
			"A": {"gra": {stay(3000, 2980), {From: ago(9), To: now}}}, "B": {"gra": {{From: ago(2000), To: now}}},
			"C": {"gra": {stay(60000, 50000), stay(600, 560), stay(507, 485)}},
			"TWO": {"gra": {{From: ago(300), To: now}},
				"sbg": {{From: ago(30), To: ago(10), Slow: true}, {From: ago(10), To: now}}},
			"QUIET": {"gra": {stay(3000, 2980), {From: ago(4), To: now, Quiet: true}}}}}
	in, out := "1H-low", "unavailable"
	two := v("TWO", in)
	two.Stock["sbg"] = in
	for _, tc := range []struct {
		name   string
		wanted []watch.Variant
		in     int
		ready  bool
		want   headline
	}{
		// C's first stay is over 30 days old: the median is of 20, 22 and 40 minutes.
		{"newest and median", []watch.Variant{v("B", in), v("A", in), v("C", out)}, 2, true, headline{
			Title: "2 wanted servers in stock", Lead: "Newest", At: ago(9), Rest: ", at 11:51.", Stay: "22m"}},
		{"since another day", []watch.Variant{v("B", in)}, 1, true, headline{
			Title: "1 wanted server in stock", Lead: "Newest", At: ago(2000), Rest: ", on 19.12. 02:40."}},
		{"a second DC, 72H turned 1H", []watch.Variant{two}, 1, true, headline{
			Title: "1 wanted server in stock", Lead: "Newest", At: ago(30), Rest: ", at 11:30."}},
		{"nobody saw it come", []watch.Variant{v("QUIET", in)}, 1, true, headline{
			Title: "1 wanted server in stock", Stay: "20m"}},
		{"none", []watch.Variant{v("OLD", out), v("C", out)}, 0, true, headline{
			Title: "Nothing wanted in stock", Lead: "Last seen", At: ago(485), Rest: ": C in gra, 28.99 €/mo, gone after 22m."}},
		{"none, older than the windows", []watch.Variant{v("OLD", out)}, 0, true, headline{
			Title: "Nothing wanted in stock", Lead: "Last seen", At: ago(169000), Rest: ": OLD."}},
		{"never", []watch.Variant{v("NEW", out)}, 0, true, headline{
			Title: "Nothing wanted in stock", Rest: "None seen since tracking began on " + ago(100000).Format("02.01.2006") + "."}},
		{"no catalog yet", nil, 0, false, headline{
			Title: "Waiting for OVH’s data", Rest: "Stock and prices show after the first poll and catalog."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := newHeadline(tc.wanted, tc.in, tc.ready, s, now); got != tc.want {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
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
		ticks         []string
	}{
		{30, []string{"KS-NOW", "KS-OLD"}, []string{"KS-NEVER"}, []string{"21.11.", "28.11.", "05.12.", "12.12.", "19.12."}},
		{7, []string{"KS-NOW"}, []string{"KS-OLD", "KS-NEVER"},
			[]string{"14.12.", "15.12.", "16.12.", "17.12.", "18.12.", "19.12.", "20.12."}},
	} {
		hv, quiet, ticks, width := history(scope, nil, s, now, time.Duration(tc.days)*24*time.Hour)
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
		// Weekly in the 30 days, daily in the 7, from the first midnight on.
		var labels []string
		for _, k := range ticks {
			labels = append(labels, k.Text)
			at := now.AddDate(0, 0, -tc.days).Add(time.Duration(k.X) * time.Minute).Local()
			if at.Hour() != 0 || at.Minute() != 0 || at.Format("02.01.") != k.Text {
				t.Errorf("%d days: tick %+v is at %s", tc.days, k, at)
			}
		}
		if !slices.Equal(labels, tc.ticks) {
			t.Errorf("%d days: ticks %v", tc.days, labels)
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
	_, body := request(w, "/history")
	_, hist, _ := strings.Cut(body, "<h2>History</h2>")
	hist, _, _ = strings.Cut(hist, "</section>")
	for _, want := range []string{"<span>18 restocks in 30 days</span>", `<span title="15m–15m">stays 15m (median)</span>`,
		`<i class="h-in" style="left:min(`, "1 more servers without stock in 30 days: KS-NEVER"} {
		if !strings.Contains(hist, want) {
			t.Errorf("history lacks %q", want)
		}
	}
	// 18 stays are 36 entries: the newest open, the others folded.
	_, overview := request(w, "/")
	open, older, _ := strings.Cut(overview, "<details>")
	if n, m := strings.Count(open, "<li data-key"), strings.Count(older, "<li data-key"); n != 6 || n+m != 36 ||
		!strings.Contains(older, "<summary>30 older</summary>") || !strings.Contains(open, `id="unfold"`) {
		t.Errorf("activity: %d open, %d folded", n, m)
	}
	if n := strings.Count(hist, `class="hv"`); n != 1 {
		t.Errorf("%d blocks, want KS-4's only", n)
	}
	// ZgotmplZ: html/template refused a value, here one in a style attribute.
	if strings.Contains(body, "ZgotmplZ") {
		t.Error("/history has ZgotmplZ")
	}
}
