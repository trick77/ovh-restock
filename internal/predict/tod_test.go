package predict

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/trick77/ovh-restock/internal/watch"
)

// ks4 are the arrivals of KS-4 16 GB 2×450 NVMe in gra and rbx, 2026-11-27 to 12-13, shifted to end before nowT:
// evenings mostly, not every day. Three of them are a second arrival within 2 h of one before.
func ks4() []time.Time {
	at := func(mo time.Month, d, hh, mm int) time.Time {
		return time.Date(2026, mo, d, hh, mm, 0, 0, zurich).AddDate(0, 0, -20)
	}
	return []time.Time{
		at(11, 27, 21, 30), at(11, 28, 3, 9), at(11, 28, 4, 50), at(11, 30, 14, 9), at(12, 1, 17, 37),
		at(12, 1, 20, 27), at(12, 3, 18, 41), at(12, 5, 14, 10), at(12, 8, 19, 37), at(12, 8, 20, 15),
		at(12, 9, 17, 34), at(12, 9, 18, 29), at(12, 10, 10, 8), at(12, 10, 15, 52), at(12, 10, 20, 37),
		at(12, 11, 17, 52), at(12, 11, 22, 27), at(12, 13, 3, 11),
	}
}

func TestTimeOfDayKS4(t *testing.T) {
	h := Of(synth(ks4(), 10*time.Minute), fqn, nowT)
	td, ok := TimeOfDay(h, zurich)
	if !ok {
		t.Fatal("no tendency")
	}
	if td.From != 17*60 || td.To != 21*60 || td.Hits != 7 || td.N != 15 {
		t.Fatalf("got %+v, want 17:00–21:00, 7 of 15", td)
	}
	t.Logf("chance %.3f", td.Chance)
	if td.Chance <= 0.1 || td.Chance > maxChance {
		t.Fatalf("chance %.3f", td.Chance)
	}
}

// Random restock times show a tendency about as often as maxChance allows, not much more.
func TestTimeOfDayNoise(t *testing.T) {
	found, runs := 0, 200
	for seed := range runs {
		r := rand.New(rand.NewPCG(uint64(seed), 1))
		var ins []time.Time
		for range 15 {
			ins = append(ins, nowT.Add(-time.Duration(r.IntN(60*24*60))*time.Minute))
		}
		if _, ok := TimeOfDay(Of(synth(ins, 5*time.Minute), fqn, nowT), zurich); ok {
			found++
		}
	}
	// Bursts merge some arrivals, so n varies; the rate stays near maxChance.
	if rate := float64(found) / float64(runs); rate < 0.12 || rate > 0.35 {
		t.Fatalf("false alarms %.2f", rate)
	}
}

func TestTimeOfDayMidnight(t *testing.T) {
	var ins []time.Time
	for i, m := range []int{-50, -20, 10, 30, -40, 5, 20, -10} { // minutes around midnight, a night apart
		ins = append(ins, time.Date(2026, 11, 1+2*i, 0, 0, 0, 0, zurich).Add(time.Duration(m)*time.Minute))
	}
	td, ok := TimeOfDay(Of(synth(ins, 5*time.Minute), fqn, nowT), zurich)
	if !ok || td.To >= td.From || td.Hits != 8 {
		t.Fatalf("got %+v %v, want a window across midnight holding all 8", td, ok)
	}
}

func TestTimeOfDayFew(t *testing.T) {
	ins := ks4()[:6] // 5 restocks after the burst merge
	if td, ok := TimeOfDay(Of(synth(ins, 5*time.Minute), fqn, nowT), zurich); ok {
		t.Fatalf("got %+v from 5 restocks", td)
	}
}

// A tight cluster sits inside its window, not at the end of the earliest one that holds it.
func TestTimeOfDayCentred(t *testing.T) {
	mins := []int{18 * 60, 18*60 + 2, 18*60 + 5, 18*60 + 7, 18*60 + 10, 3 * 60, 11 * 60, 14 * 60}
	w, _ := polledWeights(History{}, zurich)
	if _, from, width, hits := scan(mins, tailTable(len(mins), w)); from != 17*60 || width != 120 || hits != 5 {
		t.Fatalf("got %d+%d with %d hits, want 17:00+2h with 5", from, width, hits)
	}
}

// Polled only 08:00–20:00: arrivals can only be seen by day, which is no tendency.
func TestTimeOfDayPolledByDay(t *testing.T) {
	var gaps []watch.Span
	for d := nowT.Add(-watch.Keep).Truncate(24 * time.Hour); d.Before(nowT); d = d.AddDate(0, 0, 1) {
		day := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, zurich)
		if day.Add(32 * time.Hour).After(nowT) {
			break
		}
		gaps = append(gaps, watch.Span{From: day.Add(20 * time.Hour), To: day.Add(32 * time.Hour)})
	}
	found, runs := 0, 100
	for seed := range runs {
		r := rand.New(rand.NewPCG(uint64(seed), 2))
		var ins []time.Time
		for range 15 {
			d := nowT.AddDate(0, 0, -1-r.IntN(60))
			day := time.Date(d.Year(), d.Month(), d.Day(), 8, 0, 0, 0, zurich)
			ins = append(ins, day.Add(time.Duration(r.IntN(12*60-30))*time.Minute))
		}
		if _, ok := TimeOfDay(Of(synth(ins, 5*time.Minute, gaps...), fqn, nowT), zurich); ok {
			found++
		}
	}
	if rate := float64(found) / float64(runs); rate > 0.35 {
		t.Fatalf("false alarms %.2f with polls by day only", rate)
	}
}
