package predict

import (
	"math/rand/v2"
	"slices"
	"time"

	"github.com/trick77/ovh-restock/internal/watch"
)

// zurich is the zone the synthetic histories and the checks run in.
var zurich = func() *time.Location {
	l, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		panic(err)
	}
	return l
}()

// nowT is a Wednesday noon.
var nowT = time.Date(2026, 11, 25, 12, 0, 0, 0, zurich)

const fqn = "x.ram-32g.softraid-2x450nvme"

// synth is a state with 90 days polled and one in-stock span per arrival, each stay long, then gone.
func synth(arrivals []time.Time, stay time.Duration) watch.State {
	start := nowT.Add(-watch.Keep)
	s := watch.State{Since: start, AllSince: start, PolledAt: nowT, Polled: []watch.Span{{From: start, To: nowT}}}
	slices.SortFunc(arrivals, func(a, b time.Time) int { return a.Compare(b) })
	for _, a := range arrivals {
		if a.After(nowT) || a.Before(start) {
			continue
		}
		addSpan(&s, fqn, "gra", watch.Span{From: a.UTC(), To: a.Add(stay).UTC(), Gone: a.Add(stay + 2*time.Minute).UTC()})
	}
	return s
}

// addSpan appends sp to fqn's spans in dc.
func addSpan(s *watch.State, fqn, dc string, sp watch.Span) {
	if s.Spans == nil {
		s.Spans = map[string]map[string][]watch.Span{}
	}
	if s.Spans[fqn] == nil {
		s.Spans[fqn] = map[string][]watch.Span{}
	}
	s.Spans[fqn][dc] = append(s.Spans[fqn][dc], sp)
}

// weekly is an arrival on each of wds at hh:00 ± jitter, over the kept window.
func weekly(r *rand.Rand, wds []time.Weekday, hh int, jitter time.Duration) []time.Time {
	var out []time.Time
	for d := nowT.Add(-watch.Keep); d.Before(nowT); d = d.AddDate(0, 0, 1) {
		if !slices.Contains(wds, d.Weekday()) {
			continue
		}
		t := time.Date(d.Year(), d.Month(), d.Day(), hh, 0, 0, 0, zurich)
		out = append(out, t.Add(time.Duration(r.Int64N(int64(2*jitter)))-jitter))
	}
	return out
}
