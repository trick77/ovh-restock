package predict

import (
	"math"
	"math/rand/v2"
	"slices"
	"sync"
	"time"
)

// Tendency is the time of day restocks bunch at when they come: no date, no rhythm, so no window on the bar.
// Arithmetic, no LLM: the model answered "none" for every variant (2026-12), the kinds it knows need a slot hit on
// half the days or weeks, and "mostly evenings, not every day" is none of them.
type Tendency struct {
	From, To int // minutes after local midnight; To before From runs past midnight
	Hits, N  int // restocks in the window, of all restocks
	// Chance is the share of random histories with N restocks whose best window is as strong: the scan tries 144
	// windows, as the eye does, so the plain binomial tail flatters it.
	Chance float64
}

const (
	burst       = 2 * time.Hour // arrivals closer than this are one restock (stock flapping in one evening)
	minRestocks = 6
	minTodHits  = 4
	// maxChance is loose by the user's choice (2026-12-14): KS-4's evening window had 22 % and was to show. The page
	// says "tends to", and the title gives the chance.
	maxChance  = 0.25
	chanceRuns = 1000
	scanStep   = 30 // minutes between window starts, and the buckets polled time is counted in
	dayMins    = 24 * 60
	buckets    = dayMins / scanStep
	// evenPolled: every bucket polled at least this share of the best one counts as even, the null runs cached per n.
	// Loose enough for the day still running: 14 days polled through give 14/15.
	evenPolled = 0.9
)

var todWidths = []int{2 * 60, 3 * 60, 4 * 60}

// TimeOfDay finds the time of day h's restocks bunch at, if random times would rarely bunch as much. Random means
// spread like the polled time: a stretch nobody polled sees no arrival, and must not make the rest look crowded.
func TimeOfDay(h History, loc *time.Location) (Tendency, bool) {
	if ok, _ := h.Gate(); !ok {
		return Tendency{}, false
	}
	mins := restocks(h.Ins, loc)
	n := len(mins)
	if n < minRestocks {
		return Tendency{}, false
	}
	w, even := polledWeights(h, loc)
	tails := tailTable(n, w)
	score, from, width, hits := scan(mins, tails)
	if hits == 0 {
		return Tendency{}, false
	}
	c := chance(n, score, tails, w, even)
	if c > maxChance {
		return Tendency{}, false
	}
	return Tendency{From: from, To: (from + width) % dayMins, Hits: hits, N: n, Chance: c}, true
}

// restocks is the local minute of day of each restock: arrivals within burst of the one before belong to it.
func restocks(ins []time.Time, loc *time.Location) []int {
	var out []int
	var last time.Time
	for _, t := range ins {
		if !last.IsZero() && t.Sub(last) < burst {
			last = t
			continue
		}
		last = t
		lt := t.In(loc)
		out = append(out, lt.Hour()*60+lt.Minute())
	}
	return out
}

// polledWeights is the share of polled time per half hour of the local day, and whether it is even.
func polledWeights(h History, loc *time.Location) ([]float64, bool) {
	w := make([]float64, buckets)
	for _, p := range h.Polled {
		from, to := p.From, p.To
		if from.Before(h.From) {
			from = h.From
		}
		for t := from; t.Before(to); {
			lt := t.In(loc)
			m := lt.Hour()*60 + lt.Minute()
			next := t.Add(time.Duration(scanStep-m%scanStep) * time.Minute).Truncate(time.Minute)
			if !next.After(t) {
				next = t.Add(time.Minute)
			}
			end := next
			if end.After(to) {
				end = to
			}
			w[m/scanStep] += end.Sub(t).Minutes()
			t = next
		}
	}
	total, top, low := 0.0, 0.0, math.Inf(1)
	for _, v := range w {
		total, top, low = total+v, max(top, v), min(low, v)
	}
	// Even: exactly uniform, so every history with n restocks shares one cached null.
	even := total == 0 || low >= evenPolled*top
	for i := range w {
		if even {
			w[i] = 1.0 / buckets
		} else {
			w[i] /= total
		}
	}
	return w, even
}

// tailTable is P(X ≥ k) for X ~ Binomial(n, p), p the polled share of the window, per width and start, k = 0…n.
func tailTable(n int, w []float64) [][][]float64 {
	lc, _ := math.Lgamma(float64(n + 1))
	tail := func(p float64) []float64 {
		t := make([]float64, n+2)
		for k := n; k >= 0; k-- {
			var v float64
			switch {
			case p >= 1:
				v = b2f(k == n)
			case p <= 0:
				v = b2f(k == 0)
			default:
				a, _ := math.Lgamma(float64(k + 1))
				b, _ := math.Lgamma(float64(n - k + 1))
				v = math.Exp(lc - a - b + float64(k)*math.Log(p) + float64(n-k)*math.Log1p(-p))
			}
			t[k] = t[k+1] + v
		}
		return t
	}
	out := make([][][]float64, len(todWidths))
	for i, width := range todWidths {
		out[i] = make([][]float64, buckets)
		for s := range buckets {
			p := 0.0
			for b := range width / scanStep {
				p += w[(s+b)%buckets]
			}
			out[i][s] = tail(p)
		}
	}
	return out
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// scan is the window with the lowest tail of all widths and starts; hits 0 when no window holds minTodHits. On a
// tie, the narrowest, then the one the hits sit most centred in: else a tight 18:00 cluster gets the earliest start
// that still holds it, "16:30–18:30".
func scan(mins []int, tails [][][]float64) (score float64, from, width, hits int) {
	score, skew := 1.0, 0
	for i, w := range todWidths {
		for s := range buckets {
			start := s * scanStep
			k, first, last := 0, w, -1
			for _, m := range mins {
				if off := (m - start + dayMins) % dayMins; off < w {
					k, first, last = k+1, min(first, off), max(last, off)
				}
			}
			if k < minTodHits {
				continue
			}
			v, sk := tails[i][s][k], abs(first-(w-1-last))
			if v < score || (v == score && w == width && sk < skew) {
				score, skew, from, width, hits = v, sk, start, w, k
			}
		}
	}
	return score, from, width, hits
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

var (
	nullMu sync.Mutex
	nulls  = map[int][]float64{} // per n, the best scores of chanceRuns evenly polled random histories, sorted
)

// chance is the share of random histories with n restocks, spread like the polled time w, that score at most score.
// Seeded per n: the same history gets the same answer on every render. Evenly polled (the usual case) is cached.
func chance(n int, score float64, tails [][][]float64, w []float64, even bool) float64 {
	var null []float64
	if even {
		nullMu.Lock()
		defer nullMu.Unlock()
		null = nulls[n]
	}
	if null == nil {
		null = nullRuns(n, tails, w)
		if even {
			nulls[n] = null
		}
	}
	lim := score * (1 + 1e-9)
	i, _ := slices.BinarySearch(null, lim)
	for i < len(null) && null[i] <= lim {
		i++
	}
	return float64(i) / float64(len(null))
}

func nullRuns(n int, tails [][][]float64, w []float64) []float64 {
	cum := make([]float64, buckets)
	acc := 0.0
	for i, v := range w {
		acc += v
		cum[i] = acc
	}
	r := rand.New(rand.NewPCG(uint64(n), 0x70d)) //nolint:gosec // G404: a seeded simulation, same answer every render
	mins := make([]int, n)
	null := make([]float64, 0, chanceRuns)
	for range chanceRuns {
		for i := range mins {
			b, _ := slices.BinarySearch(cum, r.Float64()*acc)
			b = min(b, buckets-1)
			mins[i] = b*scanStep + r.IntN(scanStep)
		}
		s, _, _, _ := scan(mins, tails)
		null = append(null, s)
	}
	slices.Sort(null)
	return null
}
