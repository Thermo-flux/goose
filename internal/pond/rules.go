// Package pond is the scoring rules and the arithmetic on them. Everything here
// is pure: no storage, no Slack, no clock. The numbers live in rules.json.
package pond

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Kind is the type of a ledger entry: one of the three activities below, or the
// name of an award from the rules.
type Kind string

const (
	Message Kind = "message"
	Thanks  Kind = "thanks"
	Helpful Kind = "helpful"
)

// Curve is a weekly score with diminishing returns: Weight * ln(1 + count/Per).
type Curve struct {
	Weight float64 `json:"weight"`
	Per    float64 `json:"per"`
}

func (c Curve) score(n int) float64 { return c.Weight * math.Log1p(float64(n)/c.Per) }

// Level is one step of the ladder.
type Level struct {
	Title  string  `json:"title"`
	Crumbs float64 `json:"crumbs"`
}

// Award is something an organizer gives by hand. Each one is also a command.
type Award struct {
	Name   Kind    `json:"name"`
	Crumbs float64 `json:"crumbs"`
}

// Rules is everything that decides scores, levels and standings. Scores are
// derived from the ledger on demand, so a change applies to past activity too.
type Rules struct {
	Levels []Level `json:"levels"`
	Beyond struct {
		Growth  float64 `json:"growth"`
		RoundTo float64 `json:"round_to"`
	} `json:"beyond_top_level"`
	Weekly struct {
		Message   Curve `json:"message"`
		Thanks    Curve `json:"thanks"`
		Helpful   Curve `json:"helpful"`
		ActiveDay struct {
			Crumbs float64 `json:"crumbs"`
			Cap    float64 `json:"cap"`
		} `json:"active_day"`
	} `json:"weekly"`
	Awards []Award `json:"awards"`
	// 0 turns the gate off.
	MaxLevelWithoutAward int `json:"max_level_without_award"`
	Messages             struct {
		MinCharacters int `json:"min_characters"`
		MinWords      int `json:"min_words"`
		FloodSeconds  int `json:"flood_seconds"`
		RepeatSeconds int `json:"repeat_seconds"`
	} `json:"messages"`
	Reactions struct {
		Thanks  []string `json:"thanks"`
		Helpful []string `json:"helpful"`
	} `json:"reactions"`
	Leaderboard struct {
		PublicSize    int `json:"public_size"`
		OrganizerSize int `json:"organizer_size"`
		ReportSize    int `json:"report_size"`
		RosterSize    int `json:"roster_size"`
	} `json:"leaderboard"`
}

// Load reads and validates a rules file. Unknown keys are an error.
func Load(path string) (*Rules, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open rules: %w", err)
	}
	defer f.Close()
	r := &Rules{}
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if err := d.Decode(r); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := r.Validate(); err != nil {
		return nil, fmt.Errorf("invalid %s: %w", path, err)
	}
	return r, nil
}

var awardName = regexp.MustCompile(`^[a-z]{2,20}$`)

// Validate rejects rules under which scoring would misbehave.
func (r *Rules) Validate() error {
	var problems []error
	check := func(ok bool, format string, args ...any) {
		if !ok {
			problems = append(problems, fmt.Errorf(format, args...))
		}
	}
	check(len(r.Levels) >= 2, "at least two levels are required")
	for i, l := range r.Levels {
		check(strings.TrimSpace(l.Title) != "", "level %d needs a title", i+1)
		if i == 0 {
			check(l.Crumbs == 0, "level 1 must start at 0 crumbs")
		} else {
			check(l.Crumbs > r.Levels[i-1].Crumbs, "level %d must need more crumbs than level %d", i+1, i)
		}
	}
	check(r.Beyond.Growth > 1, "beyond_top_level.growth must be above 1")
	check(r.Beyond.RoundTo > 0, "beyond_top_level.round_to must be positive")
	if len(problems) == 0 {
		// Rounding can flatten the levels past the list if growth is very small.
		for level := len(r.Levels) + 1; level <= len(r.Levels)+50; level++ {
			if r.Threshold(level) <= r.Threshold(level-1) {
				check(false, "beyond_top_level: level %d needs no more than level %d", level, level-1)
				break
			}
		}
	}
	for name, c := range map[string]Curve{"message": r.Weekly.Message, "thanks": r.Weekly.Thanks, "helpful": r.Weekly.Helpful} {
		check(c.Weight >= 0 && c.Per > 0, "weekly.%s needs weight >= 0 and per > 0", name)
	}
	check(r.Weekly.ActiveDay.Crumbs >= 0 && r.Weekly.ActiveDay.Cap >= 0, "weekly.active_day cannot be negative")
	seen := map[Kind]bool{Message: true, Thanks: true, Helpful: true}
	for _, a := range r.Awards {
		check(awardName.MatchString(string(a.Name)), "award name %q must be 2-20 lowercase letters", a.Name)
		check(!seen[a.Name], "award name %q is already used", a.Name)
		check(a.Crumbs > 0, "award %q must be worth more than 0", a.Name)
		seen[a.Name] = true
	}
	check(r.MaxLevelWithoutAward >= 0, "max_level_without_award cannot be negative")
	check(r.MaxLevelWithoutAward == 0 || len(r.Awards) > 0, "a level gate needs at least one award")
	check(r.Messages.MinCharacters >= 0 && r.Messages.MinWords >= 0 && r.Messages.FloodSeconds >= 0 && r.Messages.RepeatSeconds >= 0,
		"messages limits cannot be negative")
	for _, e := range r.Reactions.Thanks {
		check(!slices.Contains(r.Reactions.Helpful, e), "reaction %q cannot mean both thanks and helpful", e)
	}
	l := r.Leaderboard
	// Slack truncates very long messages.
	for _, n := range []int{l.PublicSize, l.OrganizerSize, l.ReportSize, l.RosterSize} {
		check(n >= 1 && n <= 100, "leaderboard sizes must be between 1 and 100")
	}
	return errors.Join(problems...)
}

// Threshold is the number of crumbs needed to reach a level.
func (r *Rules) Threshold(level int) float64 {
	switch {
	case level <= 1:
		return 0
	case level <= len(r.Levels):
		return r.Levels[level-1].Crumbs
	}
	top := r.Levels[len(r.Levels)-1].Crumbs
	grown := top * math.Pow(r.Beyond.Growth, float64(level-len(r.Levels)))
	return math.Round(grown/r.Beyond.RoundTo) * r.Beyond.RoundTo
}

// Title names a level. Levels past the list keep the highest title.
func (r *Rules) Title(level int) string {
	return r.Levels[min(max(level, 1), len(r.Levels))-1].Title
}

func (r *Rules) ungated(crumbs float64) int {
	level := 1
	for level < 1000 && r.Threshold(level+1) <= crumbs {
		level++
	}
	return level
}

// Entry is one live (not revoked) ledger entry.
type Entry struct {
	Kind Kind
	Week string
	Day  string
}

// Week summarizes one ISO week of activity.
type Week struct {
	Messages, ActiveDays, Thanks, Helpful int
	Crumbs                                float64
}

// Standing is where a member is, derived from their ledger.
type Standing struct {
	Crumbs float64
	Level  int
	// Gated is true when only a missing award keeps the level down.
	Gated bool
	Weeks map[string]Week
}

// Standing derives a member's crumbs and level.
func (r *Rules) Standing(entries []Entry) Standing {
	s := Standing{Weeks: map[string]Week{}}
	days := map[string]bool{}
	awarded := false
	total := 0.0
	for _, e := range entries {
		if i := slices.IndexFunc(r.Awards, func(a Award) bool { return a.Name == e.Kind }); i >= 0 {
			total += r.Awards[i].Crumbs
			awarded = true
			continue
		}
		w := s.Weeks[e.Week]
		switch e.Kind {
		case Message:
			w.Messages++
			if !days[e.Day] {
				days[e.Day] = true
				w.ActiveDays++
			}
		case Thanks:
			w.Thanks++
		case Helpful:
			w.Helpful++
		default:
			continue
		}
		s.Weeks[e.Week] = w
	}
	// Sum in a fixed order: floating point addition depends on it.
	keys := make([]string, 0, len(s.Weeks))
	for k := range s.Weeks {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		w := s.Weeks[k]
		w.Crumbs = r.Weekly.Message.score(w.Messages) + r.Weekly.Thanks.score(w.Thanks) + r.Weekly.Helpful.score(w.Helpful) +
			math.Min(r.Weekly.ActiveDay.Crumbs*float64(w.ActiveDays), r.Weekly.ActiveDay.Cap)
		s.Weeks[k] = w
		total += w.Crumbs
	}
	s.Crumbs = math.Round(total*10) / 10
	s.Level = r.ungated(s.Crumbs)
	if gate := r.MaxLevelWithoutAward; gate > 0 && !awarded && s.Level > gate {
		s.Level, s.Gated = gate, true
	}
	return s
}

// WeekKey is the ISO week of t in the given location, for example "2026-W52".
func WeekKey(t time.Time, loc *time.Location) string {
	year, week := t.In(loc).ISOWeek()
	return fmt.Sprintf("%d-W%02d", year, week)
}

// DayKey is the calendar day of t in the given location.
func DayKey(t time.Time, loc *time.Location) string {
	return t.In(loc).Format("2006-01-02")
}

var (
	slackToken = regexp.MustCompile(`<[^>]*>`)
	shortcode  = regexp.MustCompile(`:[a-z0-9_+\-]*[a-z_][a-z0-9_+\-]*:`)
	bareURL    = regexp.MustCompile(`https?://\S+`)
)

// Normalize strips mentions, links and emoji, leaving the words that count.
func Normalize(text string) string {
	for _, re := range []*regexp.Regexp{slackToken, bareURL, shortcode} {
		text = re.ReplaceAllString(text, " ")
	}
	return strings.ToLower(strings.Join(strings.Fields(text), " "))
}

// Qualifies reports whether normalized text is substantial enough to score.
func (r *Rules) Qualifies(normalized string) bool {
	return utf8.RuneCountInString(normalized) >= r.Messages.MinCharacters &&
		len(strings.Fields(normalized)) >= r.Messages.MinWords
}

// Describe explains the current rules to the model, so what Goose says cannot
// drift from what the code does.
func (r *Rules) Describe() string {
	var levels, awards []string
	// Levels that share a title are listed as one range, to keep this short.
	for first := 0; first < len(r.Levels); {
		last := first
		for last+1 < len(r.Levels) && r.Levels[last+1].Title == r.Levels[first].Title {
			last++
		}
		levels = append(levels, fmt.Sprintf("%s is PL.%d to %d, from %g", r.Levels[first].Title, first+1, last+1, r.Levels[first].Crumbs))
		first = last + 1
	}
	for _, a := range r.Awards {
		awards = append(awards, fmt.Sprintf("%s +%g", a.Name, a.Crumbs))
	}
	emoji := func(names []string) string {
		if len(names) == 0 {
			return "none"
		}
		return ":" + strings.Join(names, ": :") + ":"
	}
	thanks := "thanks that only chosen people give with `goose thank @person`"
	if len(r.Reactions.Thanks) > 0 {
		thanks = fmt.Sprintf("thanks reactions from others (%s)", emoji(r.Reactions.Thanks))
	}
	out := fmt.Sprintf("Pond Levels count only activity in the official channel, after a member types `goose join`. "+
		"Crumbs come from real messages, active days, %s, "+
		"a helpful reaction from whoever started a thread (%s), and organizer awards (%s). "+
		"Titles by Pond Level, with the crumbs where each starts: %s. ",
		thanks, emoji(r.Reactions.Helpful), strings.Join(awards, ", "), strings.Join(levels, ", "))
	if r.MaxLevelWithoutAward > 0 {
		out += fmt.Sprintf("Without an award a member stops at PL.%d. ", r.MaxLevelWithoutAward)
	}
	return out + "Members use `goose me` for their own card and `goose leaderboard` for the board. There are no slash commands. " +
		"Never calculate or guess anyone's crumbs or level."
}
