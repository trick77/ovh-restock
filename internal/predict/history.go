package predict

import (
	"slices"
	"time"

	"github.com/trick77/ovh-restock/internal/watch"
)

// sameArrival: an arrival in a second DC within this is the same restock.
const sameArrival = time.Hour

// Event is one stock arrival or departure of a variant, any of its DCs.
type Event struct {
	At  time.Time
	In  bool
	DCs []string
	// For is how long it stayed, on an arrival whose departure was seen.
	For time.Duration
}

// History is what the digest counts of one variant.
type History struct {
	Events []Event // oldest first
}

// Of builds fqn's history from the state, from when it was tracked on (watch.State.TrackedFrom). Arrivals in several
// DCs within sameArrival count once.
func Of(s watch.State, fqn string, now time.Time) History {
	var h History
	from := watch.Later(now.Add(-watch.Keep), s.TrackedFrom(fqn))
	var raw []Event
	for _, c := range s.ChangesOf(fqn) {
		if c.At.Before(from) {
			continue
		}
		raw = append(raw, Event{At: c.At, In: c.In, DCs: []string{c.DC}})
	}
	slices.SortStableFunc(raw, func(a, b Event) int { return a.At.Compare(b.At) })
	for _, e := range raw {
		if n := len(h.Events); n > 0 {
			last := &h.Events[n-1]
			if last.In == e.In && e.At.Sub(last.At) < sameArrival {
				last.DCs = append(last.DCs, e.DCs...)
				continue
			}
		}
		h.Events = append(h.Events, e)
	}
	// An arrival's stay: the next departure after it, found walking back from the newest event.
	var gone time.Time
	for i := len(h.Events) - 1; i >= 0; i-- {
		switch e := h.Events[i]; {
		case !e.In:
			gone = e.At
		case !gone.IsZero():
			h.Events[i].For = gone.Sub(e.At)
		}
	}
	return h
}
