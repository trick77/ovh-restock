// Package digest is the weekly digest: the week's stock windows, price changes and new servers, counted from the
// state and sent as a plain list.
package digest

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/trick77/ovh-restock/internal/watch"
)

// The weekly digest: Sunday 18:00 local, over the 7 days before.
const (
	digestDay  = time.Sunday
	digestHour = 18
	// maxDigest keeps it under Pushover's 1024 characters with the title's room.
	maxDigest = 900
)

// Due tells whether the digest for the week ending at now is due, given when the last one went out. The caller
// passes the start of tracking when none went out yet: a fresh deploy must not send last week's at once.
func Due(now, last time.Time, loc *time.Location) bool {
	return last.Before(lastSlot(now, loc))
}

// lastSlot is the newest digest time at or before now.
func lastSlot(now time.Time, loc *time.Location) time.Time {
	lt := now.In(loc)
	d := time.Date(lt.Year(), lt.Month(), lt.Day(), digestHour, 0, 0, 0, loc)
	for d.Weekday() != digestDay || d.After(lt) {
		d = d.AddDate(0, 0, -1)
	}
	return d
}

// Server is one in-scope server's week.
type Server struct {
	Name    string
	Config  string
	Price   string // "18.99 €" or "price unknown"
	Near    string // which rule it misses, for one just above a wish
	Windows int
	Stays   string // "20m–40m", "30m" when all lasted the same, "" when no stay was seen whole
	DCs     []string
}

// Digest is the week's data.
type Digest struct {
	Week    string
	Servers []Server
	Prices  []string // "KS-2 32 GB 2×450GB NVME: 20.99 → 18.99 €"
	New     []string // newly just above a wish: "KS-5 32 GB 2×2TB HDD, 32.00 € (+2.00 € over 30)"
}

// Empty tells whether nothing happened: then nothing is sent.
func (d Digest) Empty() bool { return len(d.Servers) == 0 && len(d.Prices) == 0 && len(d.New) == 0 }

// Build collects the week before now: stock windows of in-scope servers, price changes, servers newly just above a
// wish.
func Build(st watch.State, vs []watch.Variant, c watch.Config, now time.Time, loc *time.Location) Digest {
	from := now.Add(-7 * 24 * time.Hour)
	_, wk := now.In(loc).ISOWeek()
	d := Digest{Week: fmt.Sprint(wk)}
	for _, v := range vs {
		near, isNear := c.NearMiss(v)
		if !isNear && !c.Wanted(v) {
			continue
		}
		ps := st.Prices[v.FQN]
		for i := 1; i < len(ps); i++ {
			if !ps[i].At.Before(from) && watch.RentChanged(ps[i].Rent, ps[i-1].Rent) {
				d.Prices = append(d.Prices, fmt.Sprintf("%s %s: %.2f → %.2f €", v.Label(), config(v),
					ps[i-1].Rent, ps[i].Rent))
			}
		}
		if isNear && watch.JustListed(ps, st.Since, now) {
			d.New = append(d.New, fmt.Sprintf("%s %s, %s (%s)", v.Label(), config(v), price(v), near))
		}
		s := Server{Name: v.Label(), Config: config(v), Price: price(v), Near: near}
		var stays []time.Duration
		for _, w := range st.Windows(v.FQN) {
			if !w.Touches(from, now) || w.Open && w.From.Before(from) && !changed(st, v.FQN, from) {
				continue // the second: it just stayed in stock, no news
			}
			s.Windows++
			if stay, ok := w.Stay(); ok {
				stays = append(stays, stay)
			}
		}
		if s.Windows == 0 {
			continue
		}
		s.DCs = stockedDCs(st.Spans[v.FQN], from, now)
		if len(stays) > 0 {
			s.Stays = dur(slices.Min(stays))
			if longest := dur(slices.Max(stays)); longest != s.Stays {
				s.Stays += "–" + longest
			}
		}
		d.Servers = append(d.Servers, s)
	}
	return d
}

// changed tells whether fqn was seen to come in or go out in any DC since from.
func changed(st watch.State, fqn string, from time.Time) bool {
	cs := st.Changes(func(f string) bool { return f == fqn })
	return len(cs) > 0 && !cs[0].At.Before(from) // newest first
}

// stockedDCs are the DCs with stock in [from, to], sorted. Not a window's DCs: a long one also lists those that sold
// out before from.
func stockedDCs(spans map[string][]watch.Span, from, to time.Time) []string {
	var dcs []string
	for dc, sp := range spans {
		if slices.ContainsFunc(sp, func(x watch.Span) bool { return !x.To.Before(from) && !x.From.After(to) }) {
			dcs = append(dcs, dc)
		}
	}
	slices.Sort(dcs)
	return dcs
}

// Message is the digest's push: one line per price change, new server and stocked server, whole lines up to maxDigest.
// The stocked servers come last: a busy week's many would push the few others out.
func Message(d Digest) (title, body string) {
	var lines []string
	for _, p := range d.Prices {
		lines = append(lines, "Price: "+p)
	}
	for _, n := range d.New {
		lines = append(lines, "New just above: "+n)
	}
	for _, s := range d.Servers {
		l := fmt.Sprintf("%s %s, %s: %d restock window", s.Name, s.Config, s.Price, s.Windows)
		if s.Windows != 1 {
			l += "s"
		}
		if s.Stays != "" {
			l += ", " + s.Stays
		}
		if len(s.DCs) > 0 {
			l += ", " + strings.Join(s.DCs, ", ")
		}
		if s.Near != "" {
			l += " (just above: " + s.Near + ")"
		}
		lines = append(lines, l)
	}
	return "OVH week " + d.Week, watch.Fit(lines, "\n", maxDigest)
}

func config(v watch.Variant) string {
	parts := []string{fmt.Sprintf("%d GB", v.RAM)}
	for _, d := range v.Disks {
		parts = append(parts, d.String())
	}
	return strings.Join(parts, " ")
}

func price(v watch.Variant) string {
	if !v.Priced {
		return "price unknown"
	}
	return fmt.Sprintf("%.2f €", v.Rent)
}

func dur(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}
