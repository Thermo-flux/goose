// Package bot is Goose's behaviour, independent of the Slack library.
package bot

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Thermo-flux/goose/internal/config"
	"github.com/Thermo-flux/goose/internal/pond"
	"github.com/Thermo-flux/goose/internal/safety"
	"github.com/Thermo-flux/goose/internal/scoring"
	"github.com/Thermo-flux/goose/internal/store"
	"github.com/Thermo-flux/goose/internal/voice"
)

// Message is an incoming Slack message.
type Message struct {
	Channel, User, Text, TS, ThreadTS string
	DM                                bool
}

// Line is a message from conversation history.
type Line struct{ User, Text, TS string }

// Chat is what the bot needs from Slack.
type Chat interface {
	Post(ctx context.Context, channel, threadTS, text string) error
	// Draft posts like Post and returns the message's ts, so that Edit or
	// Delete can change it later.
	Draft(ctx context.Context, channel, threadTS, text string) (string, error)
	Edit(ctx context.Context, channel, ts, text string) error
	Delete(ctx context.Context, channel, ts string) error
	// Ephemeral shows text to one user only.
	Ephemeral(ctx context.Context, channel, user, threadTS, text string) error
	React(ctx context.Context, channel, ts, name string) error
	// History returns up to limit messages before ts, oldest first. With a
	// threadTS it reads that thread instead of the channel.
	History(ctx context.Context, channel, threadTS, beforeTS string, limit int) ([]Line, error)
	Name(ctx context.Context, user string) string
	Permalink(ctx context.Context, channel, ts string) string
	// CreateBoard makes a canvas owned by the bot and returns its ID.
	CreateBoard(ctx context.Context, title, markdown string) (string, error)
	// ShareBoard lets a channel's members read the canvas, not edit it.
	ShareBoard(ctx context.Context, id, channel string) error
	UpdateBoard(ctx context.Context, id, markdown string) error
	BoardLink(id string) string
}

// Deps are the bot's collaborators. Voice may be nil, which mutes chat.
type Deps struct {
	Config  *config.Config
	Store   *store.Store
	Rules   *pond.Rules
	Chat    Chat
	Voice   voice.Provider
	Persona string
	Log     *slog.Logger
	BotID   string
	Now     func() time.Time
	// ReplyTimeout bounds one model reply; 0 means 30 seconds.
	ReplyTimeout time.Duration
}

// Bot handles events. Its methods are safe for concurrent use.
type Bot struct {
	Deps
	scores   *scoring.Service
	filter   voice.Filter
	commands []command

	replies  chan struct{} // bounds replies running or waiting
	calls    chan struct{} // bounds model calls in flight
	inFlight sync.WaitGroup

	mu     sync.Mutex
	seen   map[string]time.Time   // recently handled events
	recent map[string][]time.Time // sliding windows: reactions, goose meter
	emoted map[string]bool        // whether the last reply in a channel had an emote
}

const (
	queueLimit   = 16
	parallel     = 3
	replyTimeout = 30 * time.Second
	sendTimeout  = 10 * time.Second
	// thinking stands in for a reply while the model writes it.
	thinking = "Thinking..."
)

// New builds a bot. It fails if the rules define an award whose name is taken
// by a command.
func New(d Deps) (*Bot, error) {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.ReplyTimeout == 0 {
		d.ReplyTimeout = replyTimeout
	}
	b := &Bot{
		Deps:    d,
		scores:  &scoring.Service{Store: d.Store, Rules: d.Rules, Zone: d.Config.Location, Now: d.Now},
		filter:  voice.NewFilter(d.Config.Voice.MaxChars, d.Config.Voice.AllowedLinks, d.Config.Voice.BlockedWords),
		replies: make(chan struct{}, queueLimit),
		calls:   make(chan struct{}, parallel),
		seen:    map[string]time.Time{},
		recent:  map[string][]time.Time{},
		emoted:  map[string]bool{},
	}
	var err error
	b.commands, err = b.commandTable()
	return b, err
}

// flagged and wasFlagged remember, until restart, messages the model judged
// worrying, so they are not sent to it again as history.
func (b *Bot) flagged(m Message) {
	b.count("concern:"+m.Channel+":"+m.TS, 24*time.Hour, true)
}

func (b *Bot) wasFlagged(channel, ts string) bool {
	return b.count("concern:"+channel+":"+ts, 24*time.Hour, false) > 0
}

// paceEmotes keeps two replies in a row in one channel from both carrying an
// emote, unless the emote is the whole reply.
func (b *Bot) paceEmotes(channel, text string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.emoted[channel] && voice.HasEmote(text) {
		// "Here is one:" needs its emote.
		if plain := voice.WithoutEmotes(text); plain != "" && !strings.HasSuffix(plain, ":") {
			text = plain
		}
	}
	b.emoted[channel] = voice.HasEmote(text)
	return text
}

// Wait blocks until queued replies have finished.
func (b *Bot) Wait() { b.inFlight.Wait() }

// first reports whether this event has not been handled recently. Slack
// redelivers events it believes were lost.
func (b *Bot) first(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.Now()
	for k, at := range b.seen {
		if now.Sub(at) > 10*time.Minute {
			delete(b.seen, k)
		}
	}
	if _, ok := b.seen[key]; ok {
		return false
	}
	b.seen[key] = now
	return true
}

// count adds a hit to a sliding window and returns how many are in it.
func (b *Bot) count(key string, window time.Duration, add bool) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.Now()
	hits := b.recent[key]
	for len(hits) > 0 && now.Sub(hits[0]) > window {
		hits = hits[1:]
	}
	if add {
		hits = append(hits, now)
	}
	b.recent[key] = hits
	return len(hits)
}

func (b *Bot) flag(ctx context.Context, key string) bool {
	v, err := b.Store.State(ctx, key)
	if err != nil {
		b.Log.Error("read state", "key", key, "err", err)
		// Fail closed: if the pause switch cannot be read, stay quiet.
		return true
	}
	return v == "1"
}

func (b *Bot) private(ctx context.Context, channel, user, threadTS, text string) {
	// A private note is never retried as a public message.
	if err := b.Chat.Ephemeral(ctx, channel, user, threadTS, text); err != nil {
		b.Log.Error("send private note", "user", user, "err", err)
	}
}

var (
	mention = regexp.MustCompile(`<@([UW][A-Z0-9]+)(?:\|[^>]*)?>`)
	// A name is a call at the start ("goose, ...", "hey goose ...") or closing
	// a sentence ("..., goose?"). "that goose is loud" is not a call.
	called      = regexp.MustCompile(`(?i)^\s*(?:(?:hey|yo|hi|hello|sup|ok|okay|gm)[\s,]+)?@?(?:goose(?:[- ]?lee)?\b|duck\s*[,:!?])|(?:,\s*|\b(?:hey|hi|thanks|yo)\s+)@?goose(?:[- ]?lee)?\s*[?!.]*\s*$`)
	leadingName = regexp.MustCompile(`(?i)^\s*(?:(?:hey|yo|hi|hello|sup|ok|okay|gm)[\s,]+)?@?(?:goose(?:[- ]?lee)?|duck)\b[\s,:!]*`)
)

// HandleMessage processes one new message. Mentions arrive here too, so there
// is deliberately no separate mention handler to double up.
func (b *Bot) HandleMessage(ctx context.Context, m Message) {
	if m.User == "" || m.User == b.BotID || (!m.DM && !b.Config.Watches(m.Channel)) {
		return
	}
	if !b.first("msg:" + m.Channel + ":" + m.TS) {
		return
	}
	text := strings.TrimSpace(m.Text)
	mentioned := b.BotID != "" && strings.Contains(text, "<@"+b.BotID)
	body := text
	if mentioned {
		body = strings.TrimSpace(mention.ReplaceAllStringFunc(body, func(s string) string {
			if mention.FindStringSubmatch(s)[1] == b.BotID {
				return ""
			}
			return s
		}))
	}
	named := called.MatchString(body)
	cmdText, bang := strings.CutPrefix(body, "!")
	if named {
		cmdText = leadingName.ReplaceAllString(body, "")
	}
	addressed := m.DM || mentioned || named

	followUp := false
	if !addressed && m.ThreadTS != "" && !strings.HasPrefix(text, "<@") {
		in, err := b.Store.InThread(ctx, m.Channel, m.ThreadTS)
		if err != nil {
			b.Log.Error("check thread", "err", err)
		}
		followUp = in
	}

	// Safety comes before everything, including the pause switch.
	if safety.Distress(text) && (addressed || followUp || b.Config.Distress.Scope == "all") {
		b.distress(ctx, m)
		return
	}

	if m.Channel == b.Config.OfficialChannel {
		if err := b.Store.SeeMessage(ctx, m.Channel, m.TS, m.User, m.ThreadTS, b.Now()); err != nil {
			b.Log.Error("remember message", "err", err)
		}
	}

	// A command is "goose <command>", "!<command>", "@Goose <command>" or, in a
	// DM, the bare command. It must match exactly; anything else is chat.
	if addressed || bang {
		cmd, args, ok := b.parse(cmdText)
		if ok {
			if b.flag(ctx, "paused") && !b.Config.IsOrganizer(m.User) {
				return
			}
			b.run(ctx, cmd, m, args)
			return
		}
		// An organizer who mistypes an admin command needs the usage, not banter.
		if cmd.admin && cmd.usage != "" && b.Config.IsOrganizer(m.User) {
			b.private(ctx, m.Channel, m.User, m.ThreadTS,
				"Nothing was done. Use `goose "+cmd.name+" "+cmd.usage+"` (pick people with an @mention).")
			return
		}
	}
	if b.flag(ctx, "paused") {
		return
	}

	b.score(ctx, m)
	// A muted thread still scores, and safety was handled above.
	muted := m.ThreadTS != "" && b.flag(ctx, muteKey(m.Channel, m.ThreadTS))
	if !muted {
		b.react(ctx, m)
	}
	if strings.Contains(strings.ToLower(text), "goose") {
		b.count("meter:"+m.Channel, 24*time.Hour, true)
	}

	if !muted && (addressed || followUp) {
		if cmdText == "" {
			cmdText = "Hello!"
		}
		b.enqueue(ctx, m, cmdText, !addressed)
	}
}

// HandleDeleted takes back what a deleted message earned.
func (b *Bot) HandleDeleted(ctx context.Context, channel, ts string) {
	if channel != b.Config.OfficialChannel {
		return
	}
	if err := b.Store.VoidMessage(ctx, ts); err != nil {
		b.Log.Error("void deleted message", "err", err)
	}
}

func (b *Bot) distress(ctx context.Context, m Message) {
	alert := ":rotating_light: <@" + m.User + "> may need a real check-in"
	if !m.DM {
		alert += " (in <#" + m.Channel + ">) " + b.Chat.Permalink(ctx, m.Channel, m.TS)
	} else {
		alert += " (from a direct message to Goose)"
	}
	reply := strings.TrimSpace(b.Config.Distress.Reply)
	// Only claim the organizers know if they actually do.
	if err := b.Chat.Post(ctx, b.Config.OrganizerChannel, "", alert); err != nil {
		b.Log.Error("DISTRESS ALERT NOT DELIVERED", "user", m.User, "channel", m.Channel, "err", err)
		reply += "\nI could not reach the organizers just now, so please message one of them directly."
	} else {
		reply += "\nI've also let the organizers know so a real person can check on you."
	}
	b.private(ctx, m.Channel, m.User, m.ThreadTS, reply)
}

// score records a message in the official channel for members who joined.
func (b *Bot) score(ctx context.Context, m Message) {
	if m.Channel != b.Config.OfficialChannel || b.flag(ctx, "frozen") {
		return
	}
	change, err := b.scores.Message(ctx, m.User, m.Text, m.TS)
	if err != nil {
		b.Log.Error("score message", "err", err)
		return
	}
	b.celebrate(ctx, m.Channel, m.ThreadTS, change)
}

// celebrate privately announces a level-up.
func (b *Bot) celebrate(ctx context.Context, channel, threadTS string, c scoring.Change) {
	if c.LevelUp() {
		b.private(ctx, channel, c.UserID, threadTS,
			b.levelLine("You reached", c.After.Level)+" I write it down with very serious face.")
	}
}

func (b *Bot) react(ctx context.Context, m Message) {
	if m.DM {
		return
	}
	member, err := b.Store.Member(ctx, m.User)
	if err != nil || member.Quiet {
		return
	}
	lower := " " + strings.Join(strings.FieldsFunc(strings.ToLower(m.Text), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	}), " ") + " "
	for _, w := range b.Config.Reactions.Triggers {
		if strings.Contains(lower, " "+strings.ToLower(w)+" ") {
			key := "react:" + m.Channel
			if b.count(key, time.Hour, false) >= b.Config.Reactions.PerHour {
				return
			}
			b.count(key, time.Hour, true)
			emote := b.Config.Reactions.Emotes[w]
			if emote == "" {
				emote = "duck"
			}
			if err := b.Chat.React(ctx, m.Channel, m.TS, emote); err != nil {
				b.Log.Warn("add reaction", "err", err)
			}
			return
		}
	}
}

// jitter is replaced in tests.
var jitter = func(n int) int { return rand.IntN(n) }
