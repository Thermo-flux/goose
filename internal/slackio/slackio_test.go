package slackio

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Thermo-flux/goose/internal/bot"
	"github.com/Thermo-flux/goose/internal/config"
	"github.com/Thermo-flux/goose/internal/pond"
	"github.com/Thermo-flux/goose/internal/store"
	"github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
)

// Feeds JSON shaped like Slack's through the real parser and dispatcher, with a
// stand-in for Slack's web API.
func TestSlackEventsReachTheBot(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		mu.Lock()
		calls = append(calls, strings.TrimPrefix(r.URL.Path, "/")+" "+r.Form.Get("channel")+" "+r.Form.Get("user"))
		mu.Unlock()
		io.WriteString(w, `{"ok":true,"message_ts":"9.000009","ts":"9.000009"}`)
	}))
	defer api.Close()

	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "goose.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rules, err := pond.Load("../../rules.json")
	if err != nil {
		t.Fatal(err)
	}
	rules.Reactions.Thanks = []string{"duck"} // off as shipped
	cfg := &config.Config{OfficialChannel: "C0OFFICIAL1", OrganizerChannel: "C0ORGANIZE1", Location: time.UTC}
	chat := &Client{API: slack.New("test", slack.OptionAPIURL(api.URL+"/")), Log: log}
	goose, err := bot.New(bot.Deps{Config: cfg, Store: db, Rules: rules, Chat: chat, Log: log, BotID: "U0GOOSE0001"})
	if err != nil {
		t.Fatal(err)
	}

	send := func(inner string) {
		t.Helper()
		event, err := slackevents.ParseEvent(json.RawMessage(`{"type":"event_callback","event":`+inner+`}`), slackevents.OptionNoVerifyToken())
		if err != nil {
			t.Fatal(err)
		}
		dispatch(ctx, goose, event.InnerEvent.Data, log)
	}
	send(`{"type":"message","channel":"C0OFFICIAL1","channel_type":"channel","user":"U0ANN000001","text":"goose join","ts":"1.000001"}`)
	send(`{"type":"message","channel":"C0OFFICIAL1","channel_type":"channel","user":"U0ANN000001","text":"soldering the new board tonight","ts":"2.000002"}`)
	send(`{"type":"reaction_added","user":"U0BEN000001","item_user":"U0ANN000001","reaction":"duck","item":{"type":"message","channel":"C0OFFICIAL1","ts":"2.000002"}}`)

	week := func() pond.Week {
		live, err := db.Live(ctx, "U0ANN000001")
		if err != nil {
			t.Fatal(err)
		}
		s := rules.Standing(live["U0ANN000001"])
		return s.Weeks[pond.WeekKey(time.Now(), time.UTC)]
	}
	if w := week(); w.Messages != 1 || w.Thanks != 1 {
		t.Fatalf("after message and reaction: %+v", w)
	}

	send(`{"type":"reaction_removed","user":"U0BEN000001","item_user":"U0ANN000001","reaction":"duck","item":{"type":"message","channel":"C0OFFICIAL1","ts":"2.000002"}}`)
	send(`{"type":"message","subtype":"message_deleted","channel":"C0OFFICIAL1","deleted_ts":"2.000002","ts":"3.000003"}`)
	if w := week(); w.Messages != 0 || w.Thanks != 0 {
		t.Fatalf("after removal and deletion: %+v", w)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(calls) == 0 || calls[0] != "chat.postEphemeral C0OFFICIAL1 U0ANN000001" {
		t.Fatalf("calls = %v", calls)
	}
}
