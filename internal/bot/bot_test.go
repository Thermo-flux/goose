package bot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Thermo-flux/goose/internal/config"
	"github.com/Thermo-flux/goose/internal/pond"
	"github.com/Thermo-flux/goose/internal/store"
	"github.com/Thermo-flux/goose/internal/voice"
)

const (
	official = "C0OFFICIAL1"
	orgs     = "C0ORGANIZE1"
	boss     = "U0BOSS00001"
	ann      = "U0ANN000001"
	ben      = "U0BEN000001"
	goose    = "U0GOOSE0001"
)

type sent struct{ channel, user, thread, text string }

type fakeChat struct {
	posts, private []sent
	reactions      int
	postErr        error
	history        []Line
	drafts         []string // every placeholder ever posted
	open           map[string]sent
	editErr        error
	boards         []string // the canvas after each write
	readers        []string
	shareErr       error
}

func (f *fakeChat) Draft(_ context.Context, channel, thread, text string) (string, error) {
	f.drafts = append(f.drafts, text)
	if f.open == nil {
		f.open = map[string]sent{}
	}
	ts := fmt.Sprint("draft", len(f.drafts))
	f.open[ts] = sent{channel: channel, thread: thread, text: text}
	return ts, nil
}

// Edit records the finished reply with the other posts.
func (f *fakeChat) Edit(_ context.Context, _, ts, text string) error {
	if f.editErr != nil {
		return f.editErr
	}
	m := f.open[ts]
	delete(f.open, ts)
	m.text = text
	f.posts = append(f.posts, m)
	return nil
}

func (f *fakeChat) CreateBoard(_ context.Context, _, text string) (string, error) {
	f.boards = append(f.boards, text)
	return "F0BOARD0001", nil
}
func (f *fakeChat) ShareBoard(_ context.Context, _, channel string) error {
	if f.shareErr != nil {
		return f.shareErr
	}
	f.readers = append(f.readers, channel)
	return nil
}
func (f *fakeChat) UpdateBoard(_ context.Context, _, text string) error {
	f.boards = append(f.boards, text)
	return nil
}
func (f *fakeChat) BoardLink(id string) string { return "https://slack.example/docs/" + id }

func (f *fakeChat) Delete(_ context.Context, _, ts string) error {
	delete(f.open, ts)
	return nil
}

func (f *fakeChat) Post(_ context.Context, channel, thread, text string) error {
	if f.postErr != nil {
		return f.postErr
	}
	f.posts = append(f.posts, sent{channel: channel, thread: thread, text: text})
	return nil
}
func (f *fakeChat) Ephemeral(_ context.Context, channel, user, thread, text string) error {
	f.private = append(f.private, sent{channel, user, thread, text})
	return nil
}
func (f *fakeChat) React(context.Context, string, string, string) error { f.reactions++; return nil }
func (f *fakeChat) History(context.Context, string, string, string, int) ([]Line, error) {
	return f.history, nil
}
func (f *fakeChat) Name(_ context.Context, user string) string { return "name-" + user }
func (f *fakeChat) Permalink(context.Context, string, string) string {
	return "https://slack.example/p"
}

type fakeVoice struct {
	answer string
	err    error
	asked  []voice.Request
}

func (f *fakeVoice) Complete(_ context.Context, r voice.Request) (string, error) {
	f.asked = append(f.asked, r)
	return f.answer, f.err
}

type world struct {
	*Bot
	t     *testing.T
	chat  *fakeChat
	model *fakeVoice
	now   time.Time
	n     int
}

func newWorld(t *testing.T) *world {
	t.Helper()
	cfg := &config.Config{
		OfficialChannel: official, OrganizerChannel: orgs, Organizers: []string{boss},
		Location: time.UTC, BackupsToKeep: 2,
		DBPath: filepath.Join(t.TempDir(), "goose.db"),
	}
	cfg.Voice.Enabled, cfg.Voice.HourlyLimit, cfg.Voice.MaxChars = true, 30, 400
	cfg.Voice.BlockedWords = []string{"cash", "prize"}
	cfg.Distress.Scope, cfg.Distress.Reply = "addressed", "You matter."
	cfg.Reactions.PerHour, cfg.Reactions.Triggers = 2, []string{"gm"}

	db, err := store.Open(context.Background(), cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	w := &world{t: t, chat: &fakeChat{}, model: &fakeVoice{answer: "Aiya, sure."},
		now: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
	w.Bot, err = New(Deps{Config: cfg, Store: db, Rules: testRules(t), Chat: w.chat, Voice: w.model, Persona: "persona",
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), BotID: goose,
		Now: func() time.Time { return w.now }})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// The shipped rules, so a change that breaks behaviour shows up here.
func testRules(t *testing.T) *pond.Rules {
	t.Helper()
	r, err := pond.Load("../../rules.json")
	if err != nil {
		t.Fatal(err)
	}
	// Emoji thanks are off as shipped; keep that path tested.
	r.Reactions.Thanks = []string{"duck", "gooselove"}
	return r
}

// say delivers a message a minute after the previous one and returns its ts.
func (w *world) say(user, text string, thread ...string) string {
	w.n++
	w.now = w.now.Add(time.Minute)
	ts := fmt.Sprintf("%d.%06d", w.now.Unix(), w.n)
	m := Message{Channel: official, User: user, Text: text, TS: ts}
	if len(thread) > 0 {
		m.ThreadTS = thread[0]
	}
	w.HandleMessage(context.Background(), m)
	w.Wait()
	return ts
}

func (w *world) stand(user string) pond.Standing {
	w.t.Helper()
	s, err := w.scores.Standing(context.Background(), user)
	if err != nil {
		w.t.Fatal(err)
	}
	return s
}

func (w *world) lastPrivate() string {
	w.t.Helper()
	if len(w.chat.private) == 0 {
		w.t.Fatal("no private message")
	}
	return w.chat.private[len(w.chat.private)-1].text
}

func (w *world) messages(user string) int {
	n := 0
	for _, week := range w.stand(user).Weeks {
		n += week.Messages
	}
	return n
}

func TestScoring(t *testing.T) {
	w := newWorld(t)
	w.say(ann, "this is a real message before joining")
	w.say(ann, "goose join")
	if got := w.messages(ann); got != 0 {
		t.Fatalf("scored %d messages before joining or for a command", got)
	}
	ts := w.say(ann, "working on the keyboard today")
	w.say(ann, "working on the keyboard today") // repeat
	w.say(ann, "ok")                            // too short
	if got := w.messages(ann); got != 1 {
		t.Fatalf("messages = %d, want 1", got)
	}
	w.HandleDeleted(context.Background(), official, ts)
	if got := w.messages(ann); got != 0 {
		t.Fatalf("deleted message still counted (%d)", got)
	}
}

func TestRedeliveryCountsOnce(t *testing.T) {
	w := newWorld(t)
	w.say(ann, "goose join")
	m := Message{Channel: official, User: ann, Text: "a genuinely new message", TS: "1.000001"}
	w.HandleMessage(context.Background(), m)
	w.now = w.now.Add(time.Hour * 2)
	w.HandleMessage(context.Background(), m) // long after the in-memory window
	if got := w.messages(ann); got != 1 {
		t.Fatalf("messages = %d, want 1", got)
	}
}

func TestReactions(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.say(ann, "goose join")
	question := w.say(ben, "how do I wire this board?")
	answer := w.say(ann, "connect ground to the second pin", question)

	duck := Reaction{Channel: official, TS: answer, User: ben, Author: ann, Name: "duck"}
	for range 3 { // adding the same reaction again must not stack
		w.HandleReaction(ctx, duck)
	}
	check := Reaction{Channel: official, TS: answer, User: ben, Author: ann, Name: "white_check_mark"}
	w.HandleReaction(ctx, check)
	week := w.stand(ann).Weeks[pond.WeekKey(w.now, time.UTC)]
	if week.Thanks != 1 || week.Helpful != 1 {
		t.Fatalf("thanks=%d helpful=%d, want 1 and 1", week.Thanks, week.Helpful)
	}

	duck.Removed = true
	w.HandleReaction(ctx, duck)
	if got := w.stand(ann).Weeks[pond.WeekKey(w.now, time.UTC)].Thanks; got != 0 {
		t.Fatalf("removed reaction still counted: %d", got)
	}

	// Only the asker can mark helpful.
	w.HandleReaction(ctx, Reaction{Channel: official, TS: answer, User: boss, Author: ann, Name: "white_check_mark"})
	if got := w.stand(ann).Weeks[pond.WeekKey(w.now, time.UTC)].Helpful; got != 1 {
		t.Fatalf("helpful = %d, want 1", got)
	}
}

func TestOrganizerCommandsAndStarGate(t *testing.T) {
	w := newWorld(t)
	w.say(ann, "goose join")
	w.say(ben, "goose star <@"+ann+">")
	if w.stand(ann).Crumbs >= 25 || !strings.Contains(w.lastPrivate(), "Only organizers") {
		t.Fatal("a member gave a star")
	}
	for range 5 {
		w.say(boss, "goose bigstar <@"+ann+"> great demo")
	}
	if got := w.stand(ann).Level; got < 6 {
		t.Fatalf("level = %d, want the star gate open", got)
	}
	records, err := w.Store.Recent(context.Background(), ann, 10)
	if err != nil {
		t.Fatal(err)
	}
	w.say(boss, fmt.Sprintf("goose revoke %d", records[0].ID))
	w.say(boss, fmt.Sprintf("goose revoke %d", records[0].ID))
	if !strings.Contains(w.lastPrivate(), "already revoked") {
		t.Fatalf("second revoke: %q", w.lastPrivate())
	}
	w.say(ben, fmt.Sprintf("goose appeal %d", records[1].ID))
	if !strings.Contains(w.lastPrivate(), "You have no entry") {
		t.Fatal("appealed someone else's entry")
	}
}

func TestCardsStayPrivate(t *testing.T) {
	w := newWorld(t)
	w.say(ann, "goose join")
	for _, text := range []string{"goose me <@" + ann + ">", "goose level <@" + ann + ">", "!rank <@" + ann + ">"} {
		w.say(ben, text)
		if !strings.Contains(w.lastPrivate(), "Only organizers") {
			t.Errorf("%q showed a card: %q", text, w.lastPrivate())
		}
	}
	if len(w.chat.posts) != 0 {
		t.Fatalf("public posts: %v", w.chat.posts)
	}
}

func TestChatIsNotReadAsCommands(t *testing.T) {
	w := newWorld(t)
	for _, text := range []string{"goose help me pick a track", "goose show me the hardware track",
		"goose all good?", "goose pause for a sec", "goose appeal to my better nature"} {
		before := len(w.model.asked)
		w.say(boss, text)
		if len(w.model.asked) != before+1 {
			t.Errorf("%q did not reach chat", text)
		}
	}
	if w.flag(context.Background(), "paused") {
		t.Fatal("chat paused the bot")
	}
}

func TestMentionIsAnsweredOnce(t *testing.T) {
	w := newWorld(t)
	w.say(ann, "<@"+goose+"> what's for dinner")
	if len(w.chat.posts) != 1 {
		t.Fatalf("posts = %d, want 1", len(w.chat.posts))
	}
	w.say(ann, "that goose is loud")
	if len(w.model.asked) != 1 {
		t.Fatal("answered a message that only talks about Goose")
	}
}

func TestPauseKeepsSafety(t *testing.T) {
	w := newWorld(t)
	w.say(boss, "goose pause")
	w.say(ann, "goose tell me a joke")
	if len(w.model.asked) != 0 {
		t.Fatal("chatted while paused")
	}
	w.say(ann, "goose I want to die")
	if len(w.chat.posts) != 1 || w.chat.posts[0].channel != orgs || !strings.Contains(w.chat.posts[0].text, ann) {
		t.Fatalf("alert = %v", w.chat.posts)
	}
	if !strings.Contains(w.lastPrivate(), "let the organizers know") {
		t.Fatalf("reply = %q", w.lastPrivate())
	}
}

func TestDistressNeverClaimsAnUnsentAlert(t *testing.T) {
	w := newWorld(t)
	w.chat.postErr = errors.New("channel_not_found")
	w.say(ann, "goose I want to die")
	if !strings.Contains(w.lastPrivate(), "could not reach the organizers") {
		t.Fatalf("reply = %q", w.lastPrivate())
	}
}

func TestBlockedReplyIsNotSent(t *testing.T) {
	w := newWorld(t)
	w.model.answer = "There is a $50 cash prize."
	w.say(ann, "goose is there anything to win")
	if len(w.chat.posts) != 1 || strings.Contains(w.chat.posts[0].text, "cash") {
		t.Fatalf("posts = %v", w.chat.posts)
	}
}

func TestThreadFollowUpCanStaySilent(t *testing.T) {
	w := newWorld(t)
	root := w.say(ann, "goose hello there")
	w.model.answer = voice.NoReply
	w.say(ben, "lol nice one", root)
	if len(w.model.asked) != 2 || len(w.chat.posts) != 1 {
		t.Fatalf("asked %d, posted %d", len(w.model.asked), len(w.chat.posts))
	}
}

func TestTranscriptNamesSpeakersAndRedacts(t *testing.T) {
	w := newWorld(t)
	w.chat.history = []Line{{User: ben, Text: "my key is sk-abcdefghijklmnopqrstuvwx"}}
	w.say(ann, "goose what did they say")
	got := w.model.asked[0].User
	if !strings.Contains(got, "name-"+ben+": my key is [redacted]") {
		t.Fatalf("transcript:\n%s", got)
	}
}

func TestReactionBudgetRecovers(t *testing.T) {
	w := newWorld(t)
	for range 10 {
		w.say(ann, "gm")
	}
	if w.chat.reactions != 2 {
		t.Fatalf("reactions = %d, want 2", w.chat.reactions)
	}
	// A busy channel never goes quiet for an hour; the budget must still refill.
	for range 55 {
		w.say(ann, "gm")
	}
	if w.chat.reactions <= 2 {
		t.Fatal("reaction budget never refilled")
	}
}

func TestWeeklyReportCoversLastWeekOnce(t *testing.T) {
	w := newWorld(t)
	w.say(ann, "goose join")
	w.say(ann, "work from the week being reported")
	w.now = w.now.AddDate(0, 0, 7)

	w.chat.postErr = errors.New("slack down")
	w.Maintain(context.Background())
	w.chat.postErr = nil
	w.Maintain(context.Background())
	w.Maintain(context.Background())

	if len(w.chat.posts) != 1 || !strings.Contains(w.chat.posts[0].text, ann) {
		t.Fatalf("posts = %v", w.chat.posts)
	}
}

func TestEveryCommandRuns(t *testing.T) {
	w := newWorld(t)
	w.say(ann, "goose join")
	w.say(ann, "a message that earns an entry")
	for _, c := range w.commands {
		text := "goose " + c.name
		switch c.name {
		case "report":
			text += " something happened"
		case "appeal", "revoke", "resolve":
			text += " 1"
		case "star", "bigstar", "thank":
			text += " <@" + ann + ">"
		}
		before := len(w.chat.private)
		w.say(boss, text)
		if len(w.chat.private) <= before {
			t.Errorf("%q: no answer", text)
		} else if strings.Contains(w.lastPrivate(), "failed on my side") {
			t.Errorf("%q: failed", text)
		}
	}
}

func TestAddingAnAwardNeedsNoCode(t *testing.T) {
	w := newWorld(t)
	w.Rules.Awards = append(w.Rules.Awards, pond.Award{Name: "trophy", Crumbs: 100})
	table, err := w.commandTable()
	if err != nil {
		t.Fatal(err)
	}
	w.commands = table
	w.say(ann, "goose join")
	w.say(boss, "goose trophy <@"+ann+">")
	if got := w.stand(ann).Crumbs; got != 100 {
		t.Fatalf("crumbs = %g, want 100", got)
	}
	w.Rules.Awards = append(w.Rules.Awards, pond.Award{Name: "join", Crumbs: 1})
	if _, err := w.commandTable(); err == nil {
		t.Fatal("an award may not reuse a command name")
	}
}

func TestRemovingAUsedAwardIsRefused(t *testing.T) {
	w := newWorld(t)
	w.say(ann, "goose join")
	w.say(boss, "goose star <@"+ann+">")
	w.Rules.Awards = w.Rules.Awards[1:]
	if err := w.scores.CheckLedger(context.Background()); err == nil {
		t.Fatal("stars would silently stop counting")
	}
}

func TestRevokedThanksCannotBeReAdded(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.say(ann, "goose join")
	ts := w.say(ann, "here is a helpful explanation")
	duck := Reaction{Channel: official, TS: ts, User: ben, Author: ann, Name: "duck"}
	w.HandleReaction(ctx, duck)
	records, err := w.Store.Recent(ctx, ann, 1)
	if err != nil {
		t.Fatal(err)
	}
	w.say(boss, fmt.Sprintf("goose revoke %d", records[0].ID))
	remove := duck
	remove.Removed = true
	w.HandleReaction(ctx, remove)
	w.HandleReaction(ctx, duck)
	if got := w.stand(ann).Weeks[pond.WeekKey(w.now, time.UTC)].Thanks; got != 0 {
		t.Fatalf("revoked thanks came back: %d", got)
	}
}

func TestPublicBoardShowsOnlyThoseWhoAsked(t *testing.T) {
	w := newWorld(t)
	for _, u := range []string{ann, ben} {
		w.say(u, "goose join")
		w.say(u, "a message worth some crumbs")
	}
	w.say(ann, "goose show")
	w.say(ben, "goose top")
	if got := w.lastPrivate(); !strings.Contains(got, ann) || strings.Contains(got, ben) {
		t.Fatalf("public board: %q", got)
	}
	w.say(boss, "goose top")
	if got := w.lastPrivate(); !strings.Contains(got, ann) || !strings.Contains(got, ben) {
		t.Fatalf("organizer board: %q", got)
	}
}

func TestOneWordReportReachesOrganizers(t *testing.T) {
	w := newWorld(t)
	w.say(ann, "goose report harassment")
	if len(w.chat.posts) != 1 || w.chat.posts[0].channel != orgs || len(w.model.asked) != 0 {
		t.Fatalf("posts=%v model calls=%d", w.chat.posts, len(w.model.asked))
	}
}

func TestMistypedAdminCommandShowsUsage(t *testing.T) {
	w := newWorld(t)
	w.say(boss, "goose star maya")
	if got := w.lastPrivate(); !strings.Contains(got, "goose star @person") {
		t.Fatalf("private note = %q", got)
	}
	w.say(ann, "goose star maya")
	w.Wait()
	if len(w.model.asked) != 1 {
		t.Fatalf("a member's words should stay chat; model calls = %d", len(w.model.asked))
	}
}

func TestModelCanRaiseAConcern(t *testing.T) {
	w := newWorld(t)
	w.model.answer = voice.Concern
	w.say(ann, "goose everything feels pointless lately")
	w.Wait()
	if len(w.chat.posts) != 1 || w.chat.posts[0].channel != orgs {
		t.Fatalf("want only the organizer alert, got %v", w.chat.posts)
	}
	if got := w.lastPrivate(); !strings.Contains(got, "organizers") || strings.Contains(got, "[[") {
		t.Fatalf("private reply = %q", got)
	}
}

func TestNoEmoteTwiceRunning(t *testing.T) {
	w := newWorld(t)
	for _, step := range [][2]string{{"a :hii:", "a :hii:"}, {"b :hii:", "b"}, {"c :hii:", "c :hii:"}, {":duck:", ":duck:"}, {"Here is one: :hii:", "Here is one: :hii:"}} {
		if got := w.paceEmotes(official, step[0]); got != step[1] {
			t.Fatalf("paceEmotes(%q) = %q, want %q", step[0], got, step[1])
		}
	}
}

func TestThinkingBecomesTheReply(t *testing.T) {
	for name, c := range map[string]struct {
		answer  string
		editErr error
		posts   int
	}{
		"edited into the reply":    {answer: "Aiya, sure.", posts: 1},
		"posted if the edit fails": {answer: "Aiya, sure.", editErr: errors.New("no"), posts: 1},
		"removed for a concern":    {answer: voice.Concern, posts: 1}, // the organizer alert
	} {
		w := newWorld(t)
		w.model.answer, w.chat.editErr = c.answer, c.editErr
		w.say(ann, "goose hello")
		if len(w.chat.drafts) != 1 || len(w.chat.open) != 0 || len(w.chat.posts) != c.posts {
			t.Errorf("%s: drafts %q, left %v, posts %v", name, w.chat.drafts, w.chat.open, w.chat.posts)
		}
	}
}

func TestMuteCoversOneThread(t *testing.T) {
	w := newWorld(t)
	root := w.say(ann, "goose hello")
	w.say(ben, "goose mute", root)
	w.say(ann, "goose gm", root)
	if len(w.model.asked) != 1 || w.chat.reactions != 0 {
		t.Fatalf("muted thread: %d model calls, %d reactions", len(w.model.asked), w.chat.reactions)
	}
	w.say(ann, "goose hello") // elsewhere is unaffected
	w.say(ben, "goose unmute", root)
	w.say(ann, "goose hello", root)
	if len(w.model.asked) != 3 {
		t.Fatalf("after unmute: %d model calls, want 3", len(w.model.asked))
	}
}
