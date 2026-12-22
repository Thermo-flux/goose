// Package scoring applies the pond rules to the stored ledger: awarding,
// standings and leaderboards. It knows nothing about Slack.
package scoring

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/Thermo-flux/goose/internal/pond"
	"github.com/Thermo-flux/goose/internal/store"
)

// Service is safe for concurrent use.
type Service struct {
	Store *store.Store
	Rules *pond.Rules
	Zone  *time.Location
	Now   func() time.Time

	mu sync.Mutex // serializes compare-level-then-write
}

// Member is a member and their standing.
type Member struct {
	store.Member
	pond.Standing
}

// Change is the effect of an operation on a member's level.
type Change struct {
	EntryID       int64
	UserID        string
	Before, After pond.Standing
}

// LevelUp reports whether the level rose.
func (c Change) LevelUp() bool { return c.After.Level > c.Before.Level }

// LevelDown reports whether the level fell.
func (c Change) LevelDown() bool { return c.After.Level < c.Before.Level }

// Week is the key of the week containing t.
func (s *Service) Week(t time.Time) string { return pond.WeekKey(t, s.Zone) }

// Standing returns one member's standing.
func (s *Service) Standing(ctx context.Context, user string) (pond.Standing, error) {
	live, err := s.Store.Live(ctx, user)
	if err != nil {
		return pond.Standing{}, err
	}
	return s.Rules.Standing(live[user]), nil
}

// Message scores a message if it is substantial and not a flood or a repeat.
func (s *Service) Message(ctx context.Context, user, text, ts string) (Change, error) {
	normalized := pond.Normalize(text)
	if !s.Rules.Qualifies(normalized) {
		return Change{}, nil
	}
	limits := s.Rules.Messages
	ok, err := s.Store.ClaimMessage(ctx, user, normalized, s.Now(),
		time.Duration(limits.FloodSeconds)*time.Second, time.Duration(limits.RepeatSeconds)*time.Second)
	if err != nil || !ok {
		return Change{}, err
	}
	return s.Add(ctx, store.Record{UserID: user, Kind: pond.Message, MessageTS: ts})
}

// ReactionKind says what an emoji means, if anything.
func (s *Service) ReactionKind(emoji string) (pond.Kind, bool) {
	switch {
	case slices.Contains(s.Rules.Reactions.Thanks, emoji):
		return pond.Thanks, true
	case slices.Contains(s.Rules.Reactions.Helpful, emoji):
		return pond.Helpful, true
	}
	return "", false
}

// Add appends a ledger entry. A duplicate gives a zero EntryID and no change.
func (s *Service) Add(ctx context.Context, r store.Record) (Change, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := Change{UserID: r.UserID}
	var err error
	if c.Before, err = s.Standing(ctx, r.UserID); err != nil {
		return c, err
	}
	r.Created = s.Now()
	r.Week, r.Day = s.Week(r.Created), pond.DayKey(r.Created, s.Zone)
	if c.EntryID, err = s.Store.Add(ctx, r); err != nil {
		return c, err
	}
	c.After, err = s.Standing(ctx, r.UserID)
	return c, err
}

// Revoke undoes an entry. It reports false if it was already revoked.
func (s *Service) Revoke(ctx context.Context, id int64, user, reason string) (Change, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := Change{EntryID: id, UserID: user}
	var err error
	if c.Before, err = s.Standing(ctx, user); err != nil {
		return c, false, err
	}
	voided, err := s.Store.Void(ctx, id, reason)
	if err != nil || !voided {
		return c, false, err
	}
	c.After, err = s.Standing(ctx, user)
	return c, true, err
}

// Query chooses who is on a leaderboard and in what order.
type Query struct {
	Include func(store.Member) bool // nil includes every joined member
	Score   func(Member) float64    // nil ranks by lifetime crumbs
	Limit   int                     // 0 means no limit
}

// ThisWeek ranks by crumbs earned in one week.
func ThisWeek(week string) func(Member) float64 {
	return func(m Member) float64 { return m.Weeks[week].Crumbs }
}

// Leaderboard returns joined members with a positive score, best first, and how
// many there were before the limit.
func (s *Service) Leaderboard(ctx context.Context, q Query) ([]Member, int, error) {
	members, err := s.Store.Members(ctx)
	if err != nil {
		return nil, 0, err
	}
	if q.Include != nil {
		members = slices.DeleteFunc(members, func(m store.Member) bool { return !q.Include(m) })
	}
	if q.Score == nil {
		q.Score = func(m Member) float64 { return m.Crumbs }
	}
	ids := make([]string, len(members))
	for i, m := range members {
		ids[i] = m.ID
	}
	live, err := s.Store.Live(ctx, ids...)
	if err != nil {
		return nil, 0, err
	}
	var out []Member
	for _, m := range members {
		if entry := (Member{m, s.Rules.Standing(live[m.ID])}); q.Score(entry) > 0 {
			out = append(out, entry)
		}
	}
	// Ties keep the stable order by ID.
	slices.SortStableFunc(out, func(a, b Member) int { return cmp.Compare(q.Score(b), q.Score(a)) })
	total := len(out)
	if q.Limit > 0 {
		out = out[:min(total, q.Limit)]
	}
	return out, total, nil
}

// CheckLedger fails if the ledger holds a kind the rules no longer define, which
// would otherwise silently score as nothing.
func (s *Service) CheckLedger(ctx context.Context) error {
	kinds, err := s.Store.LiveKinds(ctx)
	if err != nil {
		return err
	}
	for _, k := range kinds {
		known := k == pond.Message || k == pond.Thanks || k == pond.Helpful ||
			slices.ContainsFunc(s.Rules.Awards, func(a pond.Award) bool { return a.Name == k })
		if !known {
			return fmt.Errorf("the ledger has %q entries but the rules define no such award; restore it in the rules file", k)
		}
	}
	return nil
}

// Preview lists members whose level would differ under other rules.
func (s *Service) Preview(ctx context.Context, next *pond.Rules) ([]Change, error) {
	members, err := s.Store.Members(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(members))
	for i, m := range members {
		ids[i] = m.ID
	}
	live, err := s.Store.Live(ctx, ids...)
	if err != nil {
		return nil, err
	}
	var out []Change
	for _, id := range ids {
		c := Change{UserID: id, Before: s.Rules.Standing(live[id]), After: next.Standing(live[id])}
		if c.Before.Level != c.After.Level {
			out = append(out, c)
		}
	}
	return out, nil
}
