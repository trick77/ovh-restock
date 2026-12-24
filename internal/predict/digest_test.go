package predict

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trick77/ovh-restock/internal/ovh"
	"github.com/trick77/ovh-restock/internal/watch"
)

func TestDigestDue(t *testing.T) {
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
		if got := DigestDue(tc.now, tc.last, zurich); got != tc.due {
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

func TestBuildDigest(t *testing.T) {
	st, vs, c := digestFixture()
	d := BuildDigest(st, vs, c, nowT, zurich)
	if d.Empty() || len(d.Servers) != 1 || d.Servers[0].Windows != 2 || len(d.Prices) != 1 {
		t.Fatalf("digest %+v", d)
	}
	if !strings.Contains(Plain(d), "20.99 → 18.99") {
		t.Errorf("plain %q", Plain(d))
	}
	if !BuildDigest(watch.State{}, nil, c, nowT, zurich).Empty() {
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
			"gra": {{From: ago(48 * h), To: ago(46 * h), Gone: ago(45 * h)}}}, "5h–5h", []string{"gra", "rbx"}},
		{"across a polling pause", []watch.Span{{From: ago(90 * h), To: ago(40 * h)}, {From: ago(30 * h), To: nowT}},
			map[string][]watch.Span{"gra": {{From: ago(50 * h), To: ago(40 * h)},
				{From: ago(30 * h), To: ago(21 * h), Gone: ago(20 * h), Quiet: true}}}, "30h–30h", []string{"gra"}},
		{"began before the week, ended in it", []watch.Span{{From: ago(600 * h), To: nowT}},
			map[string][]watch.Span{"gra": {{From: ago(200 * h), To: ago(101 * h), Gone: ago(100 * h)}}}, "4d–4d", []string{"gra"}},
		{"a DC gone before the week", []watch.Span{{From: ago(600 * h), To: nowT}}, map[string][]watch.Span{
			"rbx": {{From: ago(480 * h), To: ago(433 * h), Gone: ago(432 * h)}},
			"gra": {{From: ago(480 * h), To: ago(h), Gone: nowT}}}, "20d–20d", []string{"gra"}},
		{"open since before the week, another DC came in it", []watch.Span{{From: ago(600 * h), To: nowT}},
			map[string][]watch.Span{"gra": {{From: ago(300 * h), To: nowT}}, "rbx": {{From: ago(50 * h), To: nowT}}},
			"", []string{"gra", "rbx"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := watch.State{PolledAt: nowT, Polled: tc.polled, Spans: map[string]map[string][]watch.Span{fqn: tc.spans}}
			d := BuildDigest(st, vs, c, nowT, zurich)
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
			if d := BuildDigest(st, vs, c, nowT, zurich); !d.Empty() {
				t.Errorf("digest %+v, want empty", d)
			}
		})
	}
}

// A price change is in the digest without a stock window that week; stock counts and stays are all a server's line
// says, no pattern or hit rate.
func TestDigestPriceWithoutStock(t *testing.T) {
	st, vs, c := digestFixture()
	quiet := vs[0]
	quiet.FQN, quiet.Name, quiet.Rent = "y", "KS-4", 24.99
	st.Prices["y"] = []watch.Price{{At: nowT.AddDate(0, 0, -20), Rent: 27.99}, {At: nowT.AddDate(0, 0, -1), Rent: 24.99}}
	// In stock before the week, not in it.
	old := nowT.AddDate(0, 0, -10).UTC()
	addSpan(&st, "y", "gra", watch.Span{From: old, To: old.Add(time.Hour), Gone: old.Add(time.Hour)})
	d := BuildDigest(st, append(vs, quiet), c, nowT, zurich)
	if len(d.Servers) != 1 || d.Servers[0].Name != "KS-2" {
		t.Errorf("servers %+v, want the one with a stock window", d.Servers)
	}
	if len(d.Prices) != 2 || !strings.HasPrefix(d.Prices[1], "KS-4") || !strings.HasSuffix(d.Prices[1], "27.99 → 24.99") {
		t.Errorf("prices %q", d.Prices)
	}
	input, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]string{"model input": string(input), "plain": Plain(d)} {
		if !strings.Contains(s, "27.99 → 24.99") {
			t.Errorf("%s lacks the price change: %s", name, s)
		}
		for _, bad := range []string{"pattern", "predicted", "hit"} {
			if strings.Contains(s, bad) {
				t.Errorf("%s holds %q: %s", name, bad, s)
			}
		}
	}
}

func TestGrounded(t *testing.T) {
	st, vs, c := digestFixture()
	d := BuildDigest(st, vs, c, nowT, zurich)
	if !Grounded("KS-2 was in stock 2 times; price 20.99 → 18.99.", d) {
		t.Error("grounded text refused")
	}
	if Grounded("KS-2 was in stock 3 times.", d) {
		t.Error("invented figure passed")
	}
	if Grounded(strings.Repeat("x", maxDigest+1), d) {
		t.Error("too long passed")
	}
}

func TestWords(t *testing.T) {
	st, vs, c := digestFixture()
	d := BuildDigest(st, vs, c, nowT, zurich)
	s, _ := service(t, `{"text":"KS-2 was in stock 2 times this week."}`)
	if _, body := s.Words(context.Background(), d); body != "KS-2 was in stock 2 times this week." {
		t.Errorf("grounded words replaced: %q", body)
	}
	s, _ = service(t, `{"text":"KS-2 was in stock 7 times."}`)
	if _, body := s.Words(context.Background(), d); body != Plain(d) {
		t.Errorf("invented figure not replaced by the plain list: %q", body)
	}
	s, _ = service(t, "no JSON")
	if _, body := s.Words(context.Background(), d); body != Plain(d) {
		t.Errorf("failed call not replaced by the plain list: %q", body)
	}
}

func TestWish(t *testing.T) {
	s, _ := service(t, `{"name":"nvme box","ram_min_gb":64,"ram_max_gb":0,"disk":"NVMe","disk_min_tb":0,"cpu":"",`+
		`"price_max_eur":30,"cpu_min_pct":-10,"unclear":["quiet"]}`)
	w, unclear, err := s.Wish(context.Background(), "nvme, 64 GB, unter 30 €, höchstens 10 % langsamer, leise", "Intel Xeon E3-1230 v6")
	if err != nil || w.RAMMin != 64 || w.Disk != "nvme" || w.PriceMax != 30 || w.CPUMinPct == nil || *w.CPUMinPct != -10 ||
		len(unclear) != 1 {
		t.Fatalf("wish %+v %v %v", w, unclear, err)
	}
	s, _ = service(t, `{"name":"","ram_min_gb":0,"ram_max_gb":0,"disk":"","disk_min_tb":0,"cpu":"","price_max_eur":0,`+
		`"cpu_min_pct":null,"unclear":["fast"]}`)
	if _, _, err := s.Wish(context.Background(), "something fast", ""); err == nil {
		t.Error("empty wish passed")
	}
}
