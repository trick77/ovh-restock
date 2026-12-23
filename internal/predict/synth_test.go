package predict

import (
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

// synth is a state with 90 days polled and one in-stock span per arrival (oldest first), each stay long, then gone.
func synth(stay time.Duration, arrivals ...time.Time) watch.State {
	start := nowT.Add(-watch.Keep)
	s := watch.State{Since: start, AllSince: start, PolledAt: nowT, Polled: []watch.Span{{From: start, To: nowT}}}
	for _, a := range arrivals {
		addSpan(&s, fqn, "gra", watch.Span{From: a.UTC(), To: a.Add(stay - 2*time.Minute).UTC(), Gone: a.Add(stay).UTC()})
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
