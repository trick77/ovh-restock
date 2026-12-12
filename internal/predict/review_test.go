package predict

import (
	"context"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/ovh-restock/internal/watch"
)

// Flapping three times inside one Tuesday slot in two of twelve weeks is two weeks, not six arrivals.
func TestSlotCountsWeeks(t *testing.T) {
	var arr []time.Time
	for _, w := range []int{-3, -9} {
		d := time.Date(2026, 11, 24, 6, 0, 0, 0, zurich).AddDate(0, 0, 7*w)
		arr = append(arr, d, d.Add(15*time.Minute), d.Add(30*time.Minute))
	}
	r := rand.New(rand.NewPCG(12, 12))
	h := Of(synth(append(arr, noise(r, 4)...), 5*time.Minute), fqn, nowT)
	a := evidenceIns(answer{Pattern: true, Kind: Weekly, Confidence: "high", Summary: "x",
		Slots: []aslot{{"tue", "05:30", "07:00"}}}, h)
	if p := judge(a, h, zurich); p.Pattern {
		t.Errorf("2 of 12 weeks passed: %+v", p)
	}
}

func TestCarryKeepsHits(t *testing.T) {
	h := History{Polled: []watch.Span{{From: nowT.Add(-watch.Keep), To: nowT}}}
	old := Prediction{Pattern: true, Kind: Weekly, Slots: []Slot{{2, 330, 420}}, Hits: 3, Tries: 4}
	same := Prediction{Pattern: true, Kind: Weekly, Slots: []Slot{{2, 330, 420}}}
	if p := carry(old, same, h, nowT, zurich); p.Hits != 3 || p.Tries != 4 {
		t.Errorf("same rule lost its record: %+v", p)
	}
	other := Prediction{Pattern: true, Kind: Weekly, Slots: []Slot{{4, 330, 420}}}
	if p := carry(old, other, h, nowT, zurich); p.Tries != 0 {
		t.Errorf("new rule kept the old record: %+v", p)
	}
}

func TestRollSkipsUnwatched(t *testing.T) {
	h := tueThu(15)
	p := judge(evidenceIns(weeklyAnswer(), h), h, zurich)
	p.roll(h, nowT, zurich)
	// Down until Tuesday: Thursday's window passed unwatched and isn't counted.
	p.roll(h, time.Date(2026, 11, 30, 12, 0, 0, 0, zurich), zurich)
	if p.Tries != 0 {
		t.Errorf("unwatched window counted: %d tries", p.Tries)
	}
}

func TestFailedCallWaits(t *testing.T) {
	s, _ := service(t, "not json")
	st := synth(weekly(rand.New(rand.NewPCG(13, 1)), []time.Weekday{time.Tuesday}, 6, 0, 10*time.Minute, 0), time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Run(ctx)
	s.Update(st, []string{fqn}, nowT)
	waitIdle(t, s)
	s.Update(st, []string{fqn}, nowT.Add(2*time.Minute))
	if len(s.jobs) != 0 || s.calls != 1 {
		t.Errorf("failed call asked again at once: %d queued, %d calls", len(s.jobs), s.calls)
	}
}

func waitIdle(t *testing.T, s *Service) {
	t.Helper()
	waittest.For(t, "worker idle", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.queued) == 0
	})
}
