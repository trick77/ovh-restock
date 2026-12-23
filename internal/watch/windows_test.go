package watch

import (
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestWindows(t *testing.T) {
	const m = time.Minute
	now := t0.Add(24 * time.Hour)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	for _, tc := range []struct {
		name  string
		spans map[string][]Span
		want  []StockWindow
	}{
		{"none", nil, nil},
		{"two DCs at once", map[string][]Span{
			"rbx": {{From: ago(60 * m), To: ago(42 * m), Gone: ago(40 * m)}},
			"gra": {{From: ago(55 * m), To: ago(32 * m), Gone: ago(30 * m)}}},
			[]StockWindow{{From: ago(60 * m), End: ago(30 * m), Last: ago(32 * m), Gone: true, DCs: []string{"gra", "rbx"}}}},
		{"one DC after the other", map[string][]Span{
			"gra": {{From: ago(60 * m), To: ago(42 * m), Gone: ago(40 * m)}},
			"rbx": {{From: ago(38 * m), To: ago(32 * m), Gone: ago(30 * m)}}},
			[]StockWindow{{From: ago(60 * m), End: ago(40 * m), Last: ago(42 * m), Gone: true, DCs: []string{"gra"}},
				{From: ago(38 * m), End: ago(30 * m), Last: ago(32 * m), Gone: true, DCs: []string{"rbx"}}}},
		{"gone in one DC, running in the other", map[string][]Span{
			"gra": {{From: ago(60 * m), To: ago(42 * m), Gone: ago(40 * m)}},
			"rbx": {{From: ago(60 * m), To: now}}},
			[]StockWindow{{From: ago(60 * m), End: now, Last: now, Open: true, DCs: []string{"gra", "rbx"}}}},
		{"1H to 72H", map[string][]Span{"gra": {{From: ago(120 * m), To: ago(60 * m)}, {From: ago(60 * m), To: now, Slow: true}}},
			[]StockWindow{{From: ago(120 * m), End: now, Last: now, Open: true, DCs: []string{"gra"}}}},
		{"cut in one DC at the poll that saw it gone in the other", map[string][]Span{
			"gra": {{From: ago(120 * m), To: ago(60 * m)}},
			"rbx": {{From: ago(120 * m), To: ago(65 * m), Gone: ago(60 * m)}}},
			[]StockWindow{{From: ago(120 * m), End: ago(60 * m), Last: ago(60 * m), DCs: []string{"gra", "rbx"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := State{PolledAt: now, Spans: map[string]map[string][]Span{"x": tc.spans}}
			if got := s.Windows("x"); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

// Each letter is a poll 5 minutes after the one before: i in stock, o sold out; "_" is a two-hour pause.
func TestWindows_pause(t *testing.T) {
	const unseen = -1 // no stay: an end nobody saw
	for _, tc := range []struct {
		name, polls string
		stays       []time.Duration // one per window
		open        bool            // the last one still runs
	}{
		{"three pauses in stock", "oii_ii_ii_ii", []time.Duration{unseen}, true},
		{"in stock from the first poll on", "ii_ii", []time.Duration{unseen}, true},
		{"both ends seen", "oii_iio", []time.Duration{2*time.Hour + 15*time.Minute}, false},
		{"start unseen", "ii_iio", []time.Duration{unseen}, false},
		{"gone in the pause", "oii_oo", []time.Duration{unseen}, false},
		{"gone before the pause", "oiio_ii", []time.Duration{10 * time.Minute, unseen}, true},
		{"sold out between two pauses", "oii_oo_ii", []time.Duration{unseen, unseen}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s State
			now := t0
			for _, c := range tc.polls {
				if c == '_' {
					now = now.Add(2*time.Hour - 5*time.Minute)
					continue
				}
				now = now.Add(5 * time.Minute)
				avail := "unavailable"
				if c == 'i' {
					avail = "1H-low"
				}
				s = s.Observe(stocked(avail), now, 5*time.Minute)
			}
			ws := s.Windows(ks2.FQN)
			var stays []time.Duration
			for _, w := range ws {
				d, ok := w.Stay()
				if !ok {
					d = unseen
				}
				stays = append(stays, d)
			}
			if !slices.Equal(stays, tc.stays) {
				t.Fatalf("stays %v, want %v", stays, tc.stays)
			}
			if got := ws[len(ws)-1].Open; got != tc.open {
				t.Errorf("open %v", got)
			}
		})
	}
}

func TestTouches(t *testing.T) {
	// Seen gone at 12, last in stock at 11: out of stock from there on.
	w := StockWindow{From: at(10), Last: at(11), End: at(12), Gone: true}
	for _, tc := range []struct {
		from, to int
		want     bool
	}{{0, 9, false}, {0, 10, true}, {11, 20, true}, {12, 20, false}} {
		if got := w.Touches(at(tc.from), at(tc.to)); got != tc.want {
			t.Errorf("[%d, %d]: %v", tc.from, tc.to, got)
		}
	}
}
