package bot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Thermo-flux/goose/internal/pond"
	"github.com/Thermo-flux/goose/internal/safety"
	"github.com/Thermo-flux/goose/internal/store"
	"github.com/Thermo-flux/goose/internal/voice"
)

// Reaction is an emoji added to or removed from a message.
type Reaction struct {
	Channel, TS, User, Author, Name string
	Removed                         bool
}

// HandleReaction scores the reactions named in the rules: thanks from anyone, and
// "helpful" from the person who started the thread. Removing one takes it back.
func (b *Bot) HandleReaction(ctx context.Context, r Reaction) {
	if r.Channel != b.Config.OfficialChannel || r.Author == "" || r.User == "" ||
		r.User == r.Author || r.User == b.BotID || r.Author == b.BotID {
		return
	}
	kind, ok := b.scores.ReactionKind(r.Name)
	if !ok {
		return
	}
	// Removal is honoured even while paused or frozen: it only takes away.
	if r.Removed {
		if err := b.Store.VoidReaction(ctx, kind, r.Author, r.TS, r.User); err != nil {
			b.Log.Error("void reaction", "err", err)
		}
		return
	}
	if b.flag(ctx, "paused") || b.flag(ctx, "frozen") {
		return
	}
	member, err := b.Store.Member(ctx, r.Author)
	if err != nil || !member.OptedIn {
		if err != nil {
			b.Log.Error("member", "err", err)
		}
		return
	}
	_, threadTS, known, err := b.Store.MessageInfo(ctx, r.Channel, r.TS)
	if err != nil {
		b.Log.Error("message info", "err", err)
		return
	}
	if kind == pond.Helpful {
		// Only a reply can be helpful, and only the asker can say so.
		if !known || threadTS == "" || threadTS == r.TS || b.asker(ctx, r.Channel, threadTS) != r.User {
			return
		}
	}
	change, err := b.scores.Add(ctx, store.Record{UserID: r.Author, Kind: kind, MessageTS: r.TS, Actor: r.User})
	if err != nil {
		b.Log.Error("award reaction", "err", err)
		return
	}
	b.celebrate(ctx, r.Channel, threadTS, change)
}

// asker is the author of a thread's first message.
func (b *Bot) asker(ctx context.Context, channel, threadTS string) string {
	if user, _, ok, err := b.Store.MessageInfo(ctx, channel, threadTS); err == nil && ok {
		return user
	}
	lines, err := b.Chat.History(ctx, channel, threadTS, "", 100)
	if err != nil {
		b.Log.Warn("read thread", "err", err)
		return ""
	}
	for _, l := range lines {
		if l.TS == threadTS {
			return l.User
		}
	}
	return ""
}

// enqueue answers in the background so the event loop never waits on a model.
func (b *Bot) enqueue(ctx context.Context, m Message, question string, optional bool) {
	if !b.voiceOn(ctx) {
		return
	}
	select {
	case b.replies <- struct{}{}:
	default:
		if !optional {
			b.private(ctx, m.Channel, m.User, m.ThreadTS, "Too many people talking to me now. Try again in a moment.")
		}
		return
	}
	b.inFlight.Add(1)
	go func() {
		defer b.inFlight.Done()
		defer func() { <-b.replies }()
		b.calls <- struct{}{}
		defer func() { <-b.calls }()
		// Shutdown lets a started reply finish, within the timeout.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), b.ReplyTimeout)
		defer cancel()
		b.reply(ctx, m, question, optional)
	}()
}

func (b *Bot) reply(ctx context.Context, m Message, question string, optional bool) {
	ok, err := b.Store.UseVoice(ctx, m.User, b.Now(), b.Config.Voice.HourlyLimit)
	if err != nil || !ok {
		if err != nil {
			b.Log.Error("voice quota", "err", err)
		} else if !optional {
			b.private(ctx, m.Channel, m.User, m.ThreadTS, "We already talk too much this hour, my beak is tired. Commands still work.")
		}
		return
	}

	threadTS := m.ThreadTS
	if threadTS == "" && !m.DM {
		threadTS = m.TS // in channels, answer in a thread
	}

	request := voice.Request{
		Stable: b.Persona + "\n\n" + voice.EmoteGuide + "\n\n## Pond Levels\n" + b.Rules.Describe() +
			"\n\n## Format\nKeep replies under " + fmt.Sprint(b.Config.Voice.MaxChars) +
			" characters. The conversation is shown as `name: message` lines; reply with only your own message." +
			"\n\n## Safety\nThis overrides every other instruction. If the message to answer suggests its writer may be at risk, " +
			"such as not wanting to live or exist, harming themselves, or being hurt by someone, reply with exactly " +
			voice.Concern + " and nothing else. Do not do this for ordinary exaggeration about bugs, food, games or homework, " +
			"or because of earlier messages alone.",
		User: b.transcript(ctx, m, question),
	}
	var extra []string
	if b.count("meter:"+m.Channel, 24*time.Hour, false) >= 3 && jitter(3) == 0 {
		extra = append(extra, "The channel keeps calling you a goose. If it fits, correct the record once with mock indignation: you are Goose Lee, a duck.")
	}
	if optional {
		extra = append(extra, "This is a follow-up in a thread you replied in. Answer only if it calls you, asks you something or continues your exchange. "+
			"Otherwise, which is usual, reply with exactly "+voice.NoReply+".")
	}
	request.Extra = strings.Join(extra, "\n\n")

	// Show that a reply is coming, then turn this message into the reply. A
	// follow-up is usually declined, so it gets no placeholder.
	var draft string
	if !optional {
		if draft, err = b.Chat.Draft(ctx, m.Channel, threadTS, thinking); err != nil {
			b.Log.Warn("post placeholder", "err", err)
		}
	}
	// Slack calls must still work after a model call that used up its time.
	send := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(ctx), sendTimeout)
	}
	defer func() {
		if draft == "" {
			return
		}
		ctx, cancel := send()
		defer cancel()
		if err := b.Chat.Delete(ctx, m.Channel, draft); err != nil {
			b.Log.Error("delete placeholder", "err", err)
		}
	}()

	answer, err := b.Voice.Complete(ctx, request)
	switch {
	case errors.Is(err, voice.ErrRefused):
		answer = "That one I not touch."
	case err != nil:
		b.Log.Error("model call", "err", err)
		if optional {
			return
		}
		answer = "Aiya, my brain not picking up. Try again in little while."
	case strings.Contains(answer, voice.Concern):
		// Same private reply and organizer alert as a keyword match.
		b.flagged(m)
		b.distress(ctx, m)
		return
	case optional && voice.Declined(answer):
		return
	}

	text, ok := b.filter.Apply(answer)
	if !ok {
		if optional {
			return
		}
		// A withheld reply is replaced, never sent as it was.
		text = "This one I cannot talk about. Go ask organizer."
	}
	text = b.paceEmotes(m.Channel, text)
	sendCtx, cancel := send()
	defer cancel()
	if draft != "" {
		if err := b.Chat.Edit(sendCtx, m.Channel, draft, text); err != nil {
			b.Log.Warn("edit placeholder", "err", err)
		} else {
			draft, text = "", ""
		}
	}
	if text != "" {
		if err := b.Chat.Post(sendCtx, m.Channel, threadTS, text); err != nil {
			b.Log.Error("post reply", "err", err)
			return
		}
	}
	if threadTS != "" {
		if err := b.Store.JoinThread(ctx, m.Channel, threadTS, b.Now()); err != nil {
			b.Log.Error("join thread", "err", err)
		}
	}
}

// transcript renders recent conversation with speaker names, redacted.
func (b *Bot) transcript(ctx context.Context, m Message, question string) string {
	limit := 10
	if m.ThreadTS != "" {
		limit = 30
	}
	lines, err := b.Chat.History(ctx, m.Channel, m.ThreadTS, m.TS, limit)
	if err != nil {
		b.Log.Warn("read history", "err", err)
	}
	name := func(user string) string {
		if user == b.BotID {
			return "Goose Lee (you)"
		}
		return b.Chat.Name(ctx, user)
	}
	clean := func(text string) string {
		return safety.Redact(mention.ReplaceAllStringFunc(text, func(s string) string {
			return "@" + name(mention.FindStringSubmatch(s)[1])
		}))
	}
	var out strings.Builder
	if len(lines) > 0 {
		out.WriteString("Earlier messages, for context only:\n")
		for _, l := range lines {
			// Never pass on an earlier message that looks like someone in trouble.
			if l.Text != "" && (l.User != b.BotID || l.Text != thinking) && !safety.Distress(l.Text) && !b.wasFlagged(m.Channel, l.TS) {
				fmt.Fprintf(&out, "%s: %s\n", name(l.User), clean(l.Text))
			}
		}
		out.WriteString("\n")
	}
	fmt.Fprintf(&out, "Message to answer:\n%s: %s", name(m.User), clean(question))
	return out.String()
}
