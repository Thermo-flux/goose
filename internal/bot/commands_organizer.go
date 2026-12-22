package bot

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Thermo-flux/goose/internal/pond"
	"github.com/Thermo-flux/goose/internal/scoring"
	"github.com/Thermo-flux/goose/internal/store"
)

func (b *Bot) organizerCommands() []command {
	return []command{
		{name: "revoke", usage: "<entry id> [reason]", help: "undo an entry", admin: true, accepts: idThenText, run: b.cmdRevoke},
		{name: "roster", help: "everyone who joined", admin: true, accepts: none, run: b.cmdRoster},
		{name: "appeals", help: "open appeals", admin: true, accepts: none, run: b.cmdAppeals},
		{name: "resolve", usage: "<appeal id> [note]", help: "close an appeal", admin: true, accepts: idThenText, run: b.cmdResolve},
		{name: "pause", help: "stop everything except safety", admin: true, accepts: none, run: b.cmdSwitch("paused", true)},
		{name: "resume", help: "undo pause", admin: true, accepts: none, run: b.cmdSwitch("paused", false)},
		{name: "freeze", help: "stop scoring", admin: true, accepts: none, run: b.cmdSwitch("frozen", true)},
		{name: "unfreeze", help: "resume scoring", admin: true, accepts: none, run: b.cmdSwitch("frozen", false)},
		{name: "voice", usage: "on|off", help: "model chat", admin: true, accepts: onOff, run: b.cmdVoice},
		{name: "status", help: "what is switched on", admin: true, accepts: none, run: b.cmdStatus},
	}
}

func (b *Bot) cmdAward(kind pond.Kind) func(context.Context, Message, []string) (string, error) {
	return func(ctx context.Context, m Message, args []string) (string, error) {
		user := target(args[0])
		if user == m.User || user == b.BotID {
			return "Awards go to other people.", nil
		}
		member, err := b.Store.Member(ctx, user)
		if err != nil {
			return "", err
		}
		if !member.OptedIn {
			return fmt.Sprintf("<@%s> has not joined the pond yet. Ask them to `goose join` first.", user), nil
		}
		reason := strings.Join(args[1:], " ")
		change, err := b.scores.Add(ctx, store.Record{UserID: user, Kind: kind, Actor: m.User, Reason: reason})
		if err != nil {
			return "", err
		}
		if err := b.Store.Audit(ctx, m.User, string(kind), fmt.Sprintf("entry #%d to %s: %s", change.EntryID, user, reason), b.Now()); err != nil {
			b.Log.Error("audit", "err", err)
		}
		b.celebrate(ctx, m.Channel, "", change)
		return b.levelLine(fmt.Sprintf("Entry #%d logged. <@%s> is", change.EntryID, user), change.After.Level), nil
	}
}

func (b *Bot) cmdRevoke(ctx context.Context, m Message, args []string) (string, error) {
	id, _ := number(args[0])
	record, ok, err := b.Store.Record(ctx, id)
	if err != nil {
		return "", err
	}
	if !ok {
		return fmt.Sprintf("There is no entry #%d.", id), nil
	}
	reason := strings.Join(args[1:], " ")
	change, voided, err := b.scores.Revoke(ctx, id, record.UserID, reason)
	if err != nil {
		return "", err
	}
	if !voided {
		return fmt.Sprintf("Entry #%d was already revoked.", id), nil
	}
	if err := b.Store.Audit(ctx, m.User, "revoke", fmt.Sprintf("entry #%d: %s", id, reason), b.Now()); err != nil {
		b.Log.Error("audit", "err", err)
	}
	// Only tell the member when their level actually dropped.
	if change.LevelDown() {
		b.private(ctx, m.Channel, record.UserID, "", b.levelLine("Heads up: you are now", change.After.Level)+" No drama, just the ledger.")
	}
	return b.levelLine(fmt.Sprintf("Revoked #%d. <@%s> is", id, record.UserID), change.After.Level), nil
}

func (b *Bot) cmdAppeals(ctx context.Context, _ Message, _ []string) (string, error) {
	open, err := b.Store.OpenAppeals(ctx)
	if err != nil || len(open) == 0 {
		return "No open appeals.", err
	}
	out := []string{fmt.Sprintf("*Open appeals: %d*", len(open))}
	for _, a := range open[:min(len(open), 20)] {
		out = append(out, fmt.Sprintf("#%d <@%s> entry #%d: %s", a.ID, a.UserID, a.LedgerID, a.Reason))
	}
	return strings.Join(out, "\n"), nil
}

func (b *Bot) cmdResolve(ctx context.Context, m Message, args []string) (string, error) {
	id, _ := number(args[0])
	note := strings.Join(args[1:], " ")
	user, ok, err := b.Store.ResolveAppeal(ctx, id, note)
	if err != nil {
		return "", err
	}
	if !ok {
		return fmt.Sprintf("There is no open appeal #%d.", id), nil
	}
	if err := b.Store.Audit(ctx, m.User, "resolve", fmt.Sprintf("appeal #%d: %s", id, note), b.Now()); err != nil {
		b.Log.Error("audit", "err", err)
	}
	b.private(ctx, m.Channel, user, "", fmt.Sprintf("Your appeal #%d was reviewed. %s", id, note))
	return fmt.Sprintf("Appeal #%d closed. This does not change the ledger; use `goose revoke` for that.", id), nil
}

func (b *Bot) cmdSwitch(key string, on bool) func(context.Context, Message, []string) (string, error) {
	return func(ctx context.Context, m Message, _ []string) (string, error) {
		value := "0"
		if on {
			value = "1"
		}
		if err := b.Store.SetState(ctx, key, value); err != nil {
			return "", err
		}
		if err := b.Store.Audit(ctx, m.User, key, value, b.Now()); err != nil {
			b.Log.Error("audit", "err", err)
		}
		return b.cmdStatus(ctx, m, nil)
	}
}

func (b *Bot) cmdVoice(ctx context.Context, m Message, args []string) (string, error) {
	if len(args) == 0 {
		return b.cmdStatus(ctx, m, nil)
	}
	// Stored as "muted" so that the default, nothing stored, means voice on.
	return b.cmdSwitch("muted", args[0] == "off")(ctx, m, nil)
}

func (b *Bot) voiceOn(ctx context.Context) bool {
	return b.Config.Voice.Enabled && b.Voice != nil && !b.flag(ctx, "muted")
}

func (b *Bot) cmdStatus(ctx context.Context, _ Message, _ []string) (string, error) {
	onoff := map[bool]string{true: "on", false: "off"}
	return fmt.Sprintf("Paused: %s | scoring frozen: %s | voice: %s | time: %s",
		onoff[b.flag(ctx, "paused")], onoff[b.flag(ctx, "frozen")], onoff[b.voiceOn(ctx)],
		b.Now().In(b.Config.Location).Format(time.RFC1123)), nil
}

func (b *Bot) cmdRoster(ctx context.Context, _ Message, _ []string) (string, error) {
	members, err := b.Store.Members(ctx)
	if err != nil || len(members) == 0 {
		return "Nobody has joined yet.", err
	}
	all, _, err := b.scores.Leaderboard(ctx, scoring.Query{Score: func(m scoring.Member) float64 { return m.Crumbs + 1 }})
	if err != nil {
		return "", err
	}
	shown := all[:min(len(all), b.Rules.Leaderboard.RosterSize)]
	return b.formatBoard(fmt.Sprintf("Pond roster (%d of %d)", len(shown), len(members)), shown), nil
}
