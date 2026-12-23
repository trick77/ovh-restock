package watch

import (
	"slices"
	"time"
)

// StockWindow is a stretch a variant was in stock without a seen break, in any DC.
type StockWindow struct {
	From, End time.Time // End: the poll that found it gone, as in the stock log; where nobody saw that, the last one in stock
	Last      time.Time // the last poll in stock
	Open      bool
	Quiet     bool     // nobody saw it come in
	Gone      bool     // a poll saw it sold out
	DCs       []string // every DC with stock in it, sorted
}

// Stay is how long the window lasted; ok only when both ends were seen.
func (w StockWindow) Stay() (d time.Duration, ok bool) {
	if !w.Gone || w.Quiet {
		return 0, false
	}
	return w.End.Sub(w.From), true
}

// Touches tells whether the variant was in stock at some time in [from, to].
func (w StockWindow) Touches(from, to time.Time) bool {
	return !w.Last.Before(from) && !w.From.After(to)
}

// Windows merges fqn's spans, oldest first. From the spans, not the stock log: that has no "in" for stock that came
// unseen, and the page's bar draws it. A span that reaches the last poll is still running. In stock before and after
// a polling pause is one window: nobody saw it leave or come.
func (s State) Windows(fqn string) []StockWindow {
	// Only without a poll in between: one that found it sold out right after a pause leaves no Gone.
	unpolled := func(from, to time.Time) bool {
		return !slices.ContainsFunc(s.Polled, func(r Span) bool { return r.To.After(from) && r.From.Before(to) })
	}
	var ws []StockWindow
	for dc, spans := range s.Spans[fqn] {
		for _, sp := range spans {
			ws = append(ws, StockWindow{From: sp.From, End: Later(sp.To, sp.Gone), Last: sp.To,
				Open: sp.Gone.IsZero() && !sp.To.Before(s.PolledAt), Quiet: sp.Quiet, Gone: !sp.Gone.IsZero(),
				DCs: []string{dc}})
		}
	}
	slices.SortFunc(ws, func(a, b StockWindow) int { return a.From.Compare(b.From) })
	var out []StockWindow
	for _, w := range ws {
		if n := len(out); n > 0 {
			p := &out[n-1]
			if !w.From.After(p.End) || w.Quiet && !p.Gone && unpolled(p.Last, w.From) {
				// The DC in stock longest decides whether the end was seen.
				switch c := w.Last.Compare(p.Last); {
				case c > 0:
					p.Gone = w.Gone
				case c == 0:
					p.Gone = p.Gone && w.Gone
				}
				p.End, p.Last, p.Open = Later(p.End, w.End), Later(p.Last, w.Last), p.Open || w.Open
				p.DCs = append(p.DCs, w.DCs...)
				continue
			}
		}
		out = append(out, w)
	}
	for i := range out {
		slices.Sort(out[i].DCs)
		out[i].DCs = slices.Compact(out[i].DCs)
	}
	return out
}
