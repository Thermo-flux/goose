package bot

import (
	"context"
	"fmt"
	"strings"

	"github.com/Thermo-flux/goose/internal/pond"
	"github.com/Thermo-flux/goose/internal/scoring"
	"github.com/Thermo-flux/goose/internal/store"
)

func (b *Bot) memberCommands() []command {
	return []command{
		{name: "help", help: "this list", accepts: none, run: b.cmdHelp},
		{name: "join", help: "start earning crumbs", accepts: none, run: b.cmdJoin},
		{name: "leave", help: "stop earning; your crumbs are kept", accepts: none, run: b.cmdLeave},
		{name: "me", aliases: []string{"card", "level", "rank"}, help: "your private level card",
			accepts: func(a []string) bool { return none(a) || oneMention(a) }, run: b.cmdMe},
		{name: "leaderboard", aliases: []string{"top"}, help: "the standings", accepts: none, run: b.cmdTop},
		{name: "thank", aliases: []string{"thanks"}, usage: "@person [reason]", help: "thank someone (chosen thankers only)",
			accepts: mentionThenText, run: b.cmdThank},
		{name: "history", help: "your latest entries and their IDs", accepts: none, run: b.cmdHistory},
		{name: "show", help: "appear on the public board", accepts: none, run: b.cmdShow},
		{name: "hide", help: "leave the public board", accepts: none, run: b.cmdHide},
		{name: "quiet", usage: "on|off", help: "no reactions from me", accepts: onOff, run: b.cmdQuiet},
		{name: "mute", help: "say it in a thread and I stay out of that thread", accepts: none, run: b.cmdMute(true)},
		{name: "unmute", help: "let me back into a muted thread", accepts: none, run: b.cmdMute(false)},
		{name: "report", usage: "<what happened>", help: "tell the organizers (DM me to keep it private)",
			accepts: func(a []string) bool { return len(a) >= 1 }, run: b.cmdReport},
		{name: "appeal", usage: "<entry id> [reason]", help: "dispute one of your entries", accepts: idThenText, run: b.cmdAppeal},
	}
}

func (b *Bot) levelLine(lead string, level int) string {
	return fmt.Sprintf("%s Pond Level %d, %s.", lead, level, b.Rules.Title(level))
}

func (b *Bot) card(ctx context.Context, user string) (string, error) {
	s, err := b.scores.Standing(ctx, user)
	if err != nil {
		return "", err
	}
	member, err := b.Store.Member(ctx, user)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	if !member.OptedIn {
		out.WriteString("_Not joined - `goose join` starts earning crumbs._\n")
	}
	next := s.Level + 1
	fmt.Fprintf(&out, "*Level card for <@%s>*\n• PL.%d %s\n• Crumbs: %g\n• Next: PL.%d %s at %g",
		user, s.Level, b.Rules.Title(s.Level), s.Crumbs, next, b.Rules.Title(next), b.Rules.Threshold(next))
	if gate := b.Rules.MaxLevelWithoutAward; s.Gated || (gate > 0 && s.Level == gate) {
		fmt.Fprintf(&out, "\n• Going past PL.%d needs at least one organizer award.", gate)
	}
	if w, ok := s.Weeks[b.scores.Week(b.Now())]; ok {
		fmt.Fprintf(&out, "\n_This week: scoring messages %d, active days %d, thanks %d, helpful %d_",
			w.Messages, w.ActiveDays, w.Thanks, w.Helpful)
	}
	return out.String(), nil
}

func (b *Bot) update(ctx context.Context, user string, change func(*store.Member)) error {
	member, err := b.Store.Member(ctx, user)
	if err != nil {
		return err
	}
	change(&member)
	return b.Store.SetMember(ctx, member)
}

func (b *Bot) cmdJoin(ctx context.Context, m Message, _ []string) (string, error) {
	if err := b.update(ctx, m.User, func(x *store.Member) { x.OptedIn = true }); err != nil {
		return "", err
	}
	card, err := b.card(ctx, m.User)
	return "You're in the pond. You stay off the public board until you say `goose show`.\n" + card, err
}

func (b *Bot) cmdLeave(ctx context.Context, m Message, _ []string) (string, error) {
	err := b.update(ctx, m.User, func(x *store.Member) { x.OptedIn = false })
	return "You're out of the pond. Your crumbs stay saved; `goose join` brings you back.", err
}

func (b *Bot) cmdShow(ctx context.Context, m Message, _ []string) (string, error) {
	err := b.update(ctx, m.User, func(x *store.Member) { x.Public = true })
	return "You're on the public board.", err
}

func (b *Bot) cmdHide(ctx context.Context, m Message, _ []string) (string, error) {
	err := b.update(ctx, m.User, func(x *store.Member) { x.Public = false })
	return "You're hidden from the public board.", err
}

func (b *Bot) cmdQuiet(ctx context.Context, m Message, args []string) (string, error) {
	var on bool
	err := b.update(ctx, m.User, func(x *store.Member) {
		if len(args) == 0 {
			x.Quiet = !x.Quiet
		} else {
			x.Quiet = args[0] == "on"
		}
		on = x.Quiet
	})
	if on {
		return "Quiet mode on: no reactions from me.", err
	}
	return "Quiet mode off.", err
}

func muteKey(channel, threadTS string) string { return "mute:" + channel + ":" + threadTS }

// cmdMute switches chat and reactions off or on for the thread it is said in.
func (b *Bot) cmdMute(on bool) func(context.Context, Message, []string) (string, error) {
	return func(ctx context.Context, m Message, _ []string) (string, error) {
		if m.ThreadTS == "" {
			return "Muting works on one thread. Say it inside the thread you want me out of.", nil
		}
		value, answer := "0", "I am back in this thread."
		if on {
			value, answer = "1", "Okay, I stay out of this thread. `goose unmute` here brings me back."
		}
		return answer, b.Store.SetState(ctx, muteKey(m.Channel, m.ThreadTS), value)
	}
}

func (b *Bot) cmdMe(ctx context.Context, m Message, args []string) (string, error) {
	user := m.User
	if len(args) == 1 && target(args[0]) != m.User {
		if !b.Config.IsOrganizer(m.User) {
			return "Only organizers can look up someone else's card.", nil
		}
		user = target(args[0])
	}
	return b.card(ctx, user)
}

func (b *Bot) formatBoard(title string, members []scoring.Member) string {
	out := []string{"*" + title + "*"}
	for i, m := range members {
		out = append(out, fmt.Sprintf("%d. <@%s> - PL.%d %s - %g crumbs", i+1, m.ID, m.Level, b.Rules.Title(m.Level), m.Crumbs))
	}
	return strings.Join(out, "\n")
}

func (b *Bot) cmdTop(ctx context.Context, m Message, _ []string) (string, error) {
	q := scoring.Query{Include: func(x store.Member) bool { return x.Public && b.ranked(x) }, Limit: b.Rules.Leaderboard.PublicSize}
	if b.Config.IsOrganizer(m.User) {
		q = scoring.Query{Include: b.ranked, Limit: b.Rules.Leaderboard.OrganizerSize}
	}
	top, _, err := b.scores.Leaderboard(ctx, q)
	if err != nil {
		return "", err
	}
	if len(top) == 0 {
		return "Nobody to show yet. Members appear after they `goose join`, earn crumbs and say `goose show`.", nil
	}
	return b.formatBoard("Pond standings", top), nil
}

// ranked reports whether a member competes on the leaderboards.
func (b *Bot) ranked(m store.Member) bool { return !b.Config.IsThanker(m.ID) }

// cmdThank records a thank, as often as a thanker likes. The public note names
// people in plain text, so it notifies nobody.
func (b *Bot) cmdThank(ctx context.Context, m Message, args []string) (string, error) {
	if !b.Config.IsThanker(m.User) {
		return "Only the chosen thankers can give thanks.", nil
	}
	user := target(args[0])
	if user == m.User || user == b.BotID {
		return "Thanks go to other people.", nil
	}
	member, err := b.Store.Member(ctx, user)
	if err != nil {
		return "", err
	}
	if !member.OptedIn {
		return fmt.Sprintf("<@%s> has not joined the pond yet. Ask them to `goose join` first.", user), nil
	}
	reason := strings.Join(args[1:], " ")
	change, err := b.scores.Add(ctx, store.Record{UserID: user, Kind: pond.Thanks, Actor: m.User, Reason: reason,
		// The command's own timestamp: a redelivered event counts once.
		MessageTS: "thank:" + m.TS})
	if err != nil {
		return "", err
	}
	if change.EntryID == 0 {
		return "That thank is already logged.", nil
	}
	if err := b.Store.Audit(ctx, m.User, "thank", fmt.Sprintf("entry #%d to %s: %s", change.EntryID, user, reason), b.Now()); err != nil {
		b.Log.Error("audit", "err", err)
	}
	b.celebrate(ctx, m.Channel, "", change)
	if !m.DM {
		note := fmt.Sprintf("%s got a thank from %s.", plain(b.Chat.Name(ctx, user)), plain(b.Chat.Name(ctx, m.User)))
		if err := b.Chat.Post(ctx, m.Channel, m.ThreadTS, note); err != nil {
			b.Log.Error("announce thank", "err", err)
		}
	}
	return fmt.Sprintf("Entry #%d logged: you thanked <@%s>.", change.EntryID, user), nil
}

func (b *Bot) cmdHistory(ctx context.Context, m Message, _ []string) (string, error) {
	records, err := b.Store.Recent(ctx, m.User, 10)
	if err != nil || len(records) == 0 {
		return "No entries yet.", err
	}
	out := []string{"*Your latest entries*"}
	for _, r := range records {
		line := fmt.Sprintf("#%d %s - %s", r.ID, r.Day, r.Kind)
		if r.Voided {
			line += " (revoked)"
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n"), nil
}

func (b *Bot) cmdReport(ctx context.Context, m Message, args []string) (string, error) {
	text := strings.NewReplacer("<!", "&lt;!").Replace(strings.Join(args, " "))
	if err := b.Chat.Post(ctx, b.Config.OrganizerChannel, "", fmt.Sprintf(":memo: Report from <@%s>: %s", m.User, text)); err != nil {
		b.Log.Error("report not delivered", "err", err)
		return "I could not deliver that. Please message an organizer directly.", nil
	}
	return "Passed to the organizers.", nil
}

func (b *Bot) cmdAppeal(ctx context.Context, m Message, args []string) (string, error) {
	id, _ := number(args[0])
	record, ok, err := b.Store.Record(ctx, id)
	if err != nil {
		return "", err
	}
	if !ok || record.UserID != m.User {
		return fmt.Sprintf("You have no entry #%d. `goose history` lists yours.", id), nil
	}
	appeal, err := b.Store.AddAppeal(ctx, store.Appeal{UserID: m.User, LedgerID: id, Reason: strings.Join(args[1:], " ")}, b.Now())
	if err != nil {
		return "", err
	}
	if appeal == 0 {
		return "An appeal for that entry is already open.", nil
	}
	if err := b.Chat.Post(ctx, b.Config.OrganizerChannel, "", fmt.Sprintf(":scales: Appeal #%d from <@%s> about entry #%d.", appeal, m.User, id)); err != nil {
		b.Log.Error("appeal notice not delivered", "err", err)
		return fmt.Sprintf("Appeal #%d is saved, but I could not notify the organizers. Please tell one.", appeal), nil
	}
	return fmt.Sprintf("Appeal #%d filed about entry #%d. An organizer will look.", appeal, id), nil
}
