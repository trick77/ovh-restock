package main

import (
	"fmt"
	"slices"
	"time"

	"github.com/trick77/ovh-restock/internal/watch"
)

// headline is the page's first line: what is in stock now, or what was last. Lead, the age of At and Rest read as
// one sentence; the age ticks in the browser.
type headline struct {
	Title string
	Lead  string
	At    time.Time
	Rest  string
	Stay  string // median stay of wanted stock in the last 30 days
}

// newHeadline is about the wanted variants, inStock how many of them are in stock. ready: a poll and a catalog are
// in, before that "nothing in stock" would be a guess.
func newHeadline(wanted []watch.Variant, inStock int, ready bool, s watch.State, now time.Time) headline {
	if inStock == 0 {
		if !ready {
			return headline{Title: "Waiting for OVH’s data", Rest: "Stock and prices show after the first poll and catalog."}
		}
		return lastWanted(wanted, s)
	}
	h := headline{Title: fmt.Sprintf("%d wanted servers in stock", inStock)}
	if inStock == 1 {
		h.Title = "1 wanted server in stock"
	}
	for _, v := range wanted {
		for _, dc := range v.InStock() {
			if at := arrived(s.Spans[v.FQN][dc], s.PolledAt); at.After(h.At) {
				h.At = at
			}
		}
	}
	if !h.At.IsZero() {
		at := h.At.Local()
		h.Lead, h.Rest = "Newest", ", at "+at.Format("15:04")+"."
		if at.Format(time.DateOnly) != now.Local().Format(time.DateOnly) {
			h.Rest = ", on " + at.Format("02.01. 15:04") + "."
		}
	}
	var stays []time.Duration
	for _, v := range wanted {
		for _, w := range s.Windows(v.FQN) {
			if stay, ok := w.Stay(); ok && w.Touches(now.Add(-watch.Window), now) {
				stays = append(stays, stay)
			}
		}
	}
	if len(stays) > 0 {
		slices.Sort(stays)
		h.Stay = compact(median(stays))
	}
	return h
}

// arrived is when a pair's running stock came in, zero when nobody saw it come (first poll after a start or a
// pause). Per DC, as the pushes and the stock log: a second DC coming in is news. A switch between 1H and 72H is not.
func arrived(sp []watch.Span, polledAt time.Time) time.Time {
	i := len(sp) - 1
	if i < 0 || !sp[i].Gone.IsZero() || sp[i].To.Before(polledAt) {
		return time.Time{}
	}
	for i > 0 && sp[i-1].To.Equal(sp[i].From) {
		i--
	}
	if sp[i].Quiet {
		return time.Time{}
	}
	return sp[i].From
}

// lastWanted is the headline without wanted stock: the last stock window of any wanted variant.
func lastWanted(wanted []watch.Variant, s watch.State) headline {
	h := headline{Title: "Nothing wanted in stock"}
	for _, v := range wanted {
		// Seen outlives the windows (180 days against 90): older than those, only the age and the name are known.
		if e := s.Seen[v.FQN]; e.Last.After(h.At) {
			h.At, h.Rest = e.Last, ": "+v.Label()+"."
		}
		ws := s.Windows(v.FQN)
		if len(ws) == 0 {
			continue
		}
		w := ws[len(ws)-1]
		if w.End.Before(h.At) {
			continue
		}
		h.At, h.Rest = w.End, ": "+v.Label()+" in "+shortDCs(w.DCs)
		if v.Priced {
			h.Rest += ", " + money(v.Rent) + " €/mo"
		}
		if stay, ok := w.Stay(); ok {
			h.Rest += ", gone after " + compact(stay)
		}
		h.Rest += "."
	}
	switch {
	case !h.At.IsZero():
		h.Lead = "Last seen"
	case !s.Since.IsZero():
		h.Rest = "None seen since tracking began on " + s.Since.Local().Format("02.01.2006") + "."
	}
	return h
}
