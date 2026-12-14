package main

import (
	"context"
	"maps"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/trick77/toolkit/notify"

	"github.com/trick77/ovh-restock/internal/ovh"
	"github.com/trick77/ovh-restock/internal/predict"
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

	svc, err := predict.New(t.Context(), predict.Options{Store: predStore{ks2.FQN: {Pattern: true, Kind: predict.Weekly,
		Summary: "back Tue and Thu around 06:00", Next: predict.Window{From: now.Add(20 * time.Hour), To: now.Add(21 * time.Hour)},
		Hits: 2, Tries: 3, Asked: now, Model: "m"}}})
	if err != nil {
		t.Fatal(err)
	}
	w.predict = svc
	if body := get("/"); !strings.Contains(body, "back Tue and Thu around 06:00") || !strings.Contains(body, "2 of 3 windows hit") {
		t.Error("/ lacks the prediction")
	}

	rec := httptest.NewRecorder()
	w.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/icon.svg", nil))
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("icon: %d %q", rec.Code, rec.Header())
	}
}

// predStore is a predict.Store that only loads.
type predStore map[string]predict.Prediction

func (p predStore) Predictions(context.Context) (map[string]predict.Prediction, error) {
	return maps.Clone(p), nil
}

func (predStore) SavePredictions(context.Context, map[string]predict.Prediction, []string) error {
	return nil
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

func TestPatternCellTendency(t *testing.T) {
	now := time.Now()
	td := predict.Tendency{From: 17 * 60, To: 21 * 60, Hits: 7, N: 15, Chance: 0.205}
	got := patternCell(predict.Prediction{}, true, td, true, now)
	if !got.Tendency || got.Text != "tends to come 17:00–21:00" || got.Hits != "7 of 15 restocks" ||
		!strings.Contains(got.Title, "20 %") {
		t.Fatalf("tendency instead of none: %+v", got)
	}
	if got := patternCell(predict.Prediction{}, false, td, true, now); !got.Tendency {
		t.Fatalf("tendency below the LLM gate: %+v", got)
	}
	llm := predict.Prediction{Pattern: true, Kind: predict.Weekly, Summary: "back Tue around 06:00"}
	if got := patternCell(llm, true, td, true, now); got.Tendency || got.Text != llm.Summary {
		t.Fatalf("LLM pattern must win: %+v", got)
	}
	if got := patternCell(predict.Prediction{}, true, predict.Tendency{}, false, now); !got.None {
		t.Fatalf("none: %+v", got)
	}
}

// tendencyWatcher is KS-4 with 17 days of the evening-leaning arrivals the live page showed in 2026-12.
func tendencyWatcher(now time.Time) *watcher {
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

func TestPageTendency(t *testing.T) {
	w := tendencyWatcher(time.Now())
	rec := httptest.NewRecorder()
	w.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if body := rec.Body.String(); !strings.Contains(body, "tends to come 17:00–21:00") ||
		!strings.Contains(body, "7 of 15 restocks") {
		t.Error("/ lacks KS-4's evening tendency")
	} else if n := strings.Count(body, `class="h-tod"`); n < 7 || n > 8 || strings.Contains(body, `class="nofc"`) {
		// 30-day view: the bar runs 7.5 days past now, one evening window each.
		t.Errorf("%d tendency windows on the bar, nofc %v", n, strings.Contains(body, `class="nofc"`))
	}
}
