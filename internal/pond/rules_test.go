package pond

import (
	"fmt"
	"testing"
)

// These run against the rules that ship, so a bad edit fails before deployment.
func shipped(t *testing.T) *Rules {
	t.Helper()
	r, err := Load("../../rules.json")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func entries(kind Kind, n int) []Entry {
	out := make([]Entry, n)
	for i := range out {
		out[i] = Entry{Kind: kind, Week: "2026-W52", Day: "2026-12-22"}
	}
	return out
}

func TestLevelsKeepRising(t *testing.T) {
	r := shipped(t)
	for level := 2; level <= 60; level++ {
		if r.Threshold(level) <= r.Threshold(level-1) {
			t.Fatalf("level %d needs no more than level %d", level, level-1)
		}
	}
}

func TestActivityNeverLowersAScore(t *testing.T) {
	r := shipped(t)
	for _, kind := range []Kind{Message, Thanks, Helpful} {
		last := 0.0
		for n := range 200 {
			got := r.Standing(entries(kind, n)).Crumbs
			if got < last {
				t.Fatalf("%d %s entries score less than %d", n, kind, n-1)
			}
			last = got
		}
	}
}

func TestGateOpensWithAnAward(t *testing.T) {
	r := shipped(t)
	gate := r.MaxLevelWithoutAward
	if gate == 0 {
		t.Skip("no gate configured")
	}
	var lots []Entry
	// Enough weeks to pass the gate however the values are tuned.
	for i := range 100 {
		week := fmt.Sprintf("2026-W%02d", i)
		for range 100 {
			lots = append(lots, Entry{Kind: Helpful, Week: week})
		}
	}
	if s := r.Standing(lots); s.Level != gate || !s.Gated {
		t.Fatalf("level = %d gated = %v, want held at %d", s.Level, s.Gated, gate)
	}
	if s := r.Standing(append(lots, Entry{Kind: r.Awards[0].Name})); s.Level <= gate {
		t.Fatalf("level = %d with an award", s.Level)
	}
}

func TestBadRulesAreRejected(t *testing.T) {
	for name, breaker := range map[string]func(*Rules){
		"levels out of order": func(r *Rules) { r.Levels[2].Crumbs = 1 },
		"zero divisor":        func(r *Rules) { r.Weekly.Thanks.Per = 0 },
		"flat beyond top":     func(r *Rules) { r.Beyond.Growth = 1 },
		"duplicate award":     func(r *Rules) { r.Awards = append(r.Awards, r.Awards[0]) },
		"ambiguous emoji":     func(r *Rules) { r.Reactions.Helpful = append(r.Reactions.Helpful, r.Reactions.Thanks[0]) },
		"empty board":         func(r *Rules) { r.Leaderboard.PublicSize = 0 },
	} {
		r := shipped(t)
		breaker(r)
		if r.Validate() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
