// Command goosesim runs the real bot against a pretend Slack on localhost, so
// behaviour can be tried without a workspace. It is a development tool.
//
//	POST /say    {"user":"ann","text":"goose me","channel":"official","thread":""}
//	POST /react  {"user":"ben","ts":"...","name":"duck","removed":false}
//	POST /delete {"ts":"..."}
//	GET  /feed?user=ann&after=0      what that member can see
//	GET  /model/next                 next model request (waits), for a stand-in model
//	POST /model/answer {"id":1,"text":"..."}
//
// Channels are "official", "chat" and "dm". The member "boss" is the organizer.
// Model requests are answered over /model unless AI_API_KEY is set.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Thermo-flux/goose/internal/bot"
	"github.com/Thermo-flux/goose/internal/config"
	"github.com/Thermo-flux/goose/internal/pond"
	"github.com/Thermo-flux/goose/internal/store"
	"github.com/Thermo-flux/goose/internal/voice"
)

const (
	official = "C0OFFICIAL1"
	chatRoom = "C0CHATROOM1"
	orgRoom  = "C0ORGANIZE1"
	botID    = "U0GOOSE0001"
	boss     = "boss"
)

var channels = map[string]string{"official": official, "chat": chatRoom, "organizers": orgRoom}

// event is one thing that happened, and who may see it.
type event struct {
	Seq     int    `json:"seq"`
	Kind    string `json:"kind"` // message, private, reaction
	Channel string `json:"channel"`
	TS      string `json:"ts"`
	Thread  string `json:"thread,omitempty"`
	From    string `json:"from"`
	To      string `json:"to,omitempty"` // only this member sees it
	Text    string `json:"text"`
}

type pending struct {
	ID     int    `json:"id"`
	System string `json:"system"`
	User   string `json:"user"`
	answer chan string
}

type sim struct {
	mu     sync.Mutex
	events []event
	clock  int
	log    *os.File
	nextID int
	queue  chan *pending
	open   map[int]*pending
}

var userMention = regexp.MustCompile(`<@U0([A-Z0-9]+)>`)

// id turns a short name into a Slack-shaped user ID; name reverses it.
func id(name string) string {
	if name == "goose" {
		return botID
	}
	return "U0" + strings.ToUpper(name) + "000000"
}

func name(user string) string {
	if user == botID {
		return "goose"
	}
	return strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(user, "U0"), "000000"))
}

func (s *sim) add(e event) event {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clock++
	e.Seq = s.clock
	if e.TS == "" {
		e.TS = fmt.Sprintf("%d.%06d", time.Now().Unix(), s.clock)
	}
	e.Text = userMention.ReplaceAllStringFunc(e.Text, func(m string) string { return "@" + name(m[2:len(m)-1]) })
	s.events = append(s.events, e)
	line, _ := json.Marshal(e)
	fmt.Fprintln(s.log, string(line))
	return e
}

func (s *sim) Post(_ context.Context, channel, thread, text string) error {
	s.add(event{Kind: "message", Channel: channel, Thread: thread, From: "goose", Text: text})
	return nil
}

// A placeholder shows in the feed as "thinking"; the edit that replaces it
// shows as the message.
func (s *sim) Draft(_ context.Context, channel, thread, text string) (string, error) {
	return s.add(event{Kind: "thinking", Channel: channel, Thread: thread, From: "goose", Text: text}).TS, nil
}

func (s *sim) Edit(_ context.Context, channel, ts, text string) error {
	s.add(event{Kind: "message", Channel: channel, Thread: s.threadOf(ts), TS: ts, From: "goose", Text: text})
	return nil
}

func (s *sim) Delete(_ context.Context, channel, ts string) error {
	s.add(event{Kind: "deleted", Channel: channel, Thread: s.threadOf(ts), TS: ts, From: "goose"})
	return nil
}

func (s *sim) CreateBoard(_ context.Context, _, markdown string) (string, error) {
	s.add(event{Kind: "board", From: "goose", Text: markdown})
	return "F0SIMBOARD", nil
}

func (s *sim) ShareBoard(context.Context, string, string) error { return nil }

func (s *sim) UpdateBoard(_ context.Context, _, markdown string) error {
	s.add(event{Kind: "board", From: "goose", Text: markdown})
	return nil
}

func (s *sim) BoardLink(id string) string { return "https://sim.invalid/docs/" + id }

func (s *sim) threadOf(ts string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.events {
		if e.TS == ts {
			return e.Thread
		}
	}
	return ""
}

func (s *sim) Ephemeral(_ context.Context, channel, user, thread, text string) error {
	s.add(event{Kind: "private", Channel: channel, Thread: thread, From: "goose", To: name(user), Text: text})
	return nil
}

func (s *sim) React(_ context.Context, channel, ts, emoji string) error {
	s.add(event{Kind: "reaction", Channel: channel, Thread: ts, From: "goose", Text: emoji})
	return nil
}

func (s *sim) History(_ context.Context, channel, thread, before string, limit int) ([]bot.Line, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []bot.Line
	for _, e := range s.events {
		if e.Kind != "message" || e.Channel != channel || e.TS == before {
			continue
		}
		if thread != "" && e.TS != thread && e.Thread != thread || thread == "" && e.Thread != "" {
			continue
		}
		out = append(out, bot.Line{User: id(e.From), Text: e.Text, TS: e.TS})
	}
	return out[max(0, len(out)-limit):], nil
}

func (s *sim) Name(_ context.Context, user string) string       { return name(user) }
func (s *sim) Permalink(_ context.Context, _, ts string) string { return "(message " + ts + ")" }

// Complete hands the request to whoever is polling /model/next.
func (s *sim) Complete(ctx context.Context, r voice.Request) (string, error) {
	s.mu.Lock()
	s.nextID++
	p := &pending{ID: s.nextID, System: r.Stable + "\n\n" + r.Extra, User: r.User, answer: make(chan string, 1)}
	s.open[p.ID] = p
	s.mu.Unlock()
	select {
	case s.queue <- p:
	default:
		return "", errors.New("stand-in model queue is full")
	}
	select {
	case text := <-p.answer:
		return text, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func main() {
	listen := flag.String("listen", "127.0.0.1:8787", "address, localhost only")
	data := flag.String("data", "data/sim", "directory for the database and transcript")
	flag.Parse()
	if err := run(*listen, *data); err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}
}

func run(listen, data string) error {
	if !strings.HasPrefix(listen, "127.0.0.1:") {
		return errors.New("the simulator has no authentication; it only listens on 127.0.0.1")
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	rules, err := pond.Load("rules.json")
	if err != nil {
		return err
	}
	// The shipped settings with pretend IDs.
	raw, err := os.ReadFile("config.json")
	if err != nil {
		return err
	}
	cfg := &config.Config{}
	if err := json.Unmarshal(raw, cfg); err != nil {
		return err
	}
	cfg.OfficialChannel, cfg.ChatChannels = official, []string{chatRoom}
	cfg.OrganizerChannel, cfg.Organizers = orgRoom, []string{id(boss)}
	cfg.Location, cfg.DBPath = time.UTC, filepath.Join(data, "goose.db")

	if err := os.MkdirAll(data, 0o700); err != nil {
		return err
	}
	transcript, err := os.OpenFile(filepath.Join(data, "transcript.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer transcript.Close()
	ctx := context.Background()
	db, err := store.Open(ctx, cfg.DBPath)
	if err != nil {
		return err
	}
	defer db.Close()

	s := &sim{log: transcript, queue: make(chan *pending, 64), open: map[int]*pending{}}
	var model voice.Provider = s
	wait := 5 * time.Minute // a stand-in model is slow
	if key := os.Getenv("AI_API_KEY"); key != "" {
		name, url := os.Getenv("AI_MODEL"), os.Getenv("AI_BASE_URL")
		if os.Getenv("AI_PROVIDER") == "openai" || os.Getenv("AI_PROVIDER") == "custom" {
			model = voice.NewOpenAICompatible(key, name, url)
		} else {
			model = voice.NewAnthropic(key, name, url)
		}
		wait = 0
	}
	goose, err := bot.New(bot.Deps{Config: cfg, Store: db, Rules: rules, Chat: s, Voice: model, ReplyTimeout: wait,
		Persona: voice.DefaultPersona, Log: log, BotID: botID})
	if err != nil {
		return err
	}

	memberName := regexp.MustCompile(`^[a-z][a-z0-9]{1,11}$`)
	atName := regexp.MustCompile(`@([a-z][a-z0-9]{1,11})\b`)
	mux := http.NewServeMux()
	post := func(path string, handle func(w http.ResponseWriter, in map[string]any) error) {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			// Browsers cannot send this content type across origins without asking.
			if r.Header.Get("Content-Type") != "application/json" {
				http.Error(w, "send Content-Type: application/json", http.StatusUnsupportedMediaType)
				return
			}
			in := map[string]any{}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
				http.Error(w, "bad JSON: "+err.Error(), http.StatusBadRequest)
				return
			}
			if err := handle(w, in); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
			}
		})
	}
	str := func(in map[string]any, key string) string { v, _ := in[key].(string); return v }
	find := func(ts string) (event, bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		i := slices.IndexFunc(s.events, func(e event) bool { return e.TS == ts && e.Kind == "message" })
		if i < 0 {
			return event{}, false
		}
		return s.events[i], true
	}

	post("/say", func(w http.ResponseWriter, in map[string]any) error {
		user, text, where := str(in, "user"), str(in, "text"), str(in, "channel")
		if where == "" {
			where = "official"
		}
		dm := where == "dm"
		channel := channels[where]
		if dm {
			channel = "D0" + strings.ToUpper(user)
		}
		if !memberName.MatchString(user) || user == "goose" || text == "" || channel == "" {
			return errors.New(`need user (short lowercase name), text, and channel "official", "chat" or "dm"`)
		}
		sent := s.add(event{Kind: "message", Channel: channel, Thread: str(in, "thread"), From: user, Text: text})
		wire := atName.ReplaceAllStringFunc(text, func(m string) string { return "<@" + id(m[1:]) + ">" })
		goose.HandleMessage(ctx, bot.Message{Channel: channel, User: id(user), Text: wire, TS: sent.TS, ThreadTS: sent.Thread, DM: dm})
		return json.NewEncoder(w).Encode(sent)
	})
	post("/react", func(w http.ResponseWriter, in map[string]any) error {
		user, removed := str(in, "user"), in["removed"] == true
		msg, ok := find(str(in, "ts"))
		if !ok || !memberName.MatchString(user) {
			return errors.New("need user and the ts of a message")
		}
		goose.HandleReaction(ctx, bot.Reaction{Channel: msg.Channel, TS: msg.TS, User: id(user), Author: id(msg.From),
			Name: str(in, "name"), Removed: removed})
		if !removed {
			s.add(event{Kind: "reaction", Channel: msg.Channel, Thread: msg.TS, From: user, Text: str(in, "name")})
		}
		fmt.Fprintln(w, "ok")
		return nil
	})
	post("/delete", func(w http.ResponseWriter, in map[string]any) error {
		msg, ok := find(str(in, "ts"))
		if !ok || msg.From != str(in, "user") {
			return errors.New("you can only delete your own message")
		}
		goose.HandleDeleted(ctx, msg.Channel, msg.TS)
		s.add(event{Kind: "deleted", Channel: msg.Channel, Thread: msg.TS, From: msg.From})
		fmt.Fprintln(w, "ok")
		return nil
	})
	post("/model/answer", func(w http.ResponseWriter, in map[string]any) error {
		n, _ := in["id"].(float64)
		s.mu.Lock()
		p := s.open[int(n)]
		delete(s.open, int(n))
		s.mu.Unlock()
		if p == nil {
			return errors.New("no such open request")
		}
		p.answer <- str(in, "text")
		fmt.Fprintln(w, "ok")
		return nil
	})
	mux.HandleFunc("GET /model/next", func(w http.ResponseWriter, r *http.Request) {
		select {
		case p := <-s.queue:
			json.NewEncoder(w).Encode(p)
		case <-time.After(90 * time.Second):
			w.WriteHeader(http.StatusNoContent)
		case <-r.Context().Done():
		}
	})
	mux.HandleFunc("GET /feed", func(w http.ResponseWriter, r *http.Request) {
		user := r.URL.Query().Get("user")
		after, _ := strconv.Atoi(r.URL.Query().Get("after"))
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, e := range s.events {
			where := e.Channel
			for short, real := range channels {
				if real == e.Channel {
					where = short
				}
			}
			visible := e.Seq > after && (e.To == "" || e.To == user) &&
				(e.Channel != orgRoom || user == boss) &&
				(!strings.HasPrefix(e.Channel, "D0") || e.Channel == "D0"+strings.ToUpper(user))
			if !visible {
				continue
			}
			mark := ""
			if e.To != "" {
				mark = " (only you see this)"
			}
			if e.Thread != "" {
				mark += " [thread " + e.Thread + "]"
			}
			fmt.Fprintf(w, "%d ts=%s #%s %s %s%s: %s\n", e.Seq, e.TS, where, e.Kind, e.From, mark, e.Text)
		}
	})

	log.Info("simulator listening", "address", listen, "data", data)
	server := &http.Server{Addr: listen, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	return server.ListenAndServe()
}
