// Package slackio adapts the Slack library to the bot.
package slackio

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/Thermo-flux/goose/internal/bot"
	"github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"
)

// Client implements bot.Chat.
type Client struct {
	API *slack.Client
	Log *slog.Logger
	// Workspace URL and team ID, from auth.test, for canvas links.
	Workspace, TeamID string

	mu    sync.Mutex
	names map[string]string
}

var _ bot.Chat = (*Client)(nil)

func options(threadTS, text string) []slack.MsgOption {
	o := []slack.MsgOption{slack.MsgOptionText(text, false), slack.MsgOptionDisableLinkUnfurl(), slack.MsgOptionDisableMediaUnfurl()}
	if threadTS != "" {
		o = append(o, slack.MsgOptionTS(threadTS))
	}
	return o
}

// Post sends a public message.
func (c *Client) Post(ctx context.Context, channel, threadTS, text string) error {
	_, _, err := c.API.PostMessageContext(ctx, channel, options(threadTS, text)...)
	return err
}

// Draft sends a public message and returns its ts.
func (c *Client) Draft(ctx context.Context, channel, threadTS, text string) (string, error) {
	_, ts, err := c.API.PostMessageContext(ctx, channel, options(threadTS, text)...)
	return ts, err
}

// Edit replaces the text of one of the bot's messages.
func (c *Client) Edit(ctx context.Context, channel, ts, text string) error {
	_, _, _, err := c.API.UpdateMessageContext(ctx, channel, ts, options("", text)...)
	return err
}

// Delete removes one of the bot's messages.
func (c *Client) Delete(ctx context.Context, channel, ts string) error {
	_, _, err := c.API.DeleteMessageContext(ctx, channel, ts)
	return err
}

// Ephemeral sends a message only one user sees. In a DM everything is already
// private, and Slack keeps a normal message, so that is used there.
func (c *Client) Ephemeral(ctx context.Context, channel, user, threadTS, text string) error {
	if len(channel) > 0 && channel[0] == 'D' {
		return c.Post(ctx, channel, threadTS, text)
	}
	_, err := c.API.PostEphemeralContext(ctx, channel, user, options(threadTS, text)...)
	return err
}

// React adds an emoji.
func (c *Client) React(ctx context.Context, channel, ts, name string) error {
	return c.API.AddReactionContext(ctx, name, slack.NewRefToMessage(channel, ts))
}

// History returns messages before beforeTS, oldest first.
func (c *Client) History(ctx context.Context, channel, threadTS, beforeTS string, limit int) ([]bot.Line, error) {
	var messages []slack.Message
	if threadTS == "" {
		res, err := c.API.GetConversationHistoryContext(ctx, &slack.GetConversationHistoryParameters{
			ChannelID: channel, Latest: beforeTS, Limit: limit,
		})
		if err != nil {
			return nil, err
		}
		messages = res.Messages // newest first
		slices.Reverse(messages)
	} else {
		cursor := ""
		// Replies come oldest first, so page to the end and keep the newest.
		for page := 0; page < 10; page++ {
			batch, more, next, err := c.API.GetConversationRepliesContext(ctx, &slack.GetConversationRepliesParameters{
				ChannelID: channel, Timestamp: threadTS, Cursor: cursor, Limit: 200,
			})
			if err != nil {
				return nil, err
			}
			messages = append(messages, batch...)
			if !more || next == "" {
				break
			}
			cursor = next
		}
	}
	var lines []bot.Line
	for _, m := range messages {
		// Slack timestamps have a fixed width, so they compare as strings.
		if m.User != "" && (beforeTS == "" || m.Timestamp < beforeTS) {
			lines = append(lines, bot.Line{User: m.User, Text: m.Text, TS: m.Timestamp})
		}
	}
	if threadTS != "" && len(lines) > limit {
		if beforeTS == "" { // looking for the start of the thread
			return lines[:limit], nil
		}
		// Keep the question that started the thread and the latest replies.
		lines = append(lines[:1:1], lines[len(lines)-limit+1:]...)
	}
	return lines, nil
}

// Name returns a display name, cached, or the ID if it cannot be looked up.
func (c *Client) Name(ctx context.Context, user string) string {
	c.mu.Lock()
	name, ok := c.names[user]
	c.mu.Unlock()
	if ok {
		return name
	}
	u, err := c.API.GetUserInfoContext(ctx, user)
	if err != nil {
		c.Log.Warn("look up user", "err", err)
		return user
	}
	name = u.Profile.DisplayName
	if name == "" {
		name = u.RealName
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.names == nil {
		c.names = map[string]string{}
	}
	c.names[user] = name
	return name
}

// Permalink links to a message, or returns "".
func (c *Client) Permalink(ctx context.Context, channel, ts string) string {
	link, err := c.API.GetPermalinkContext(ctx, &slack.PermalinkParameters{Channel: channel, Ts: ts})
	if err != nil {
		c.Log.Warn("permalink", "err", err)
	}
	return link
}

// CreateBoard makes a standalone canvas, which only Goose can edit until
// someone is given access.
func (c *Client) CreateBoard(ctx context.Context, title, markdown string) (string, error) {
	return c.API.CreateCanvasContext(ctx, title, slack.DocumentContent{Type: "markdown", Markdown: markdown})
}

// ShareBoard gives a channel read access to a canvas.
func (c *Client) ShareBoard(ctx context.Context, id, channel string) error {
	return c.API.SetCanvasAccessContext(ctx, slack.SetCanvasAccessParams{CanvasID: id, AccessLevel: "read", ChannelIDs: []string{channel}})
}

// UpdateBoard replaces the whole canvas.
func (c *Client) UpdateBoard(ctx context.Context, id, markdown string) error {
	return c.API.EditCanvasContext(ctx, slack.EditCanvasParams{CanvasID: id, Changes: []slack.CanvasChange{{
		Operation: "replace", DocumentContent: slack.DocumentContent{Type: "markdown", Markdown: markdown},
	}}})
}

// BoardLink is the address of a canvas in this workspace.
func (c *Client) BoardLink(id string) string { return c.Workspace + "docs/" + c.TeamID + "/" + id }

// Verify checks at startup that Goose can see every configured channel, so a
// wrong ID fails loudly instead of being ignored.
func (c *Client) Verify(ctx context.Context, channels ...string) error {
	var problems []error
	for _, id := range channels {
		info, err := c.API.GetConversationInfoContext(ctx, &slack.GetConversationInfoInput{ChannelID: id})
		switch {
		case err != nil:
			problems = append(problems, fmt.Errorf("channel %s: %w", id, err))
		case !info.IsMember:
			problems = append(problems, fmt.Errorf("goose is not a member of #%s; invite it", info.Name))
		}
	}
	return errors.Join(problems...)
}

// Run receives events over Socket Mode until ctx is cancelled.
func Run(ctx context.Context, sm *socketmode.Client, b *bot.Bot, log *slog.Logger) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// One worker keeps events in order: a reaction is handled after the message
	// it is on. Model calls run elsewhere, so this stays fast.
	work := make(chan any, 256)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for inner := range work {
			dispatch(context.WithoutCancel(ctx), b, inner, log)
		}
	}()

	result := make(chan error, 1)
	go func() { result <- sm.RunContext(ctx) }()

	finish := func(err error) error {
		close(work)
		<-done
		b.Wait()
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return finish(nil)
		case err := <-result:
			if ctx.Err() != nil {
				err = nil
			}
			return finish(err)
		case evt := <-sm.Events:
			switch evt.Type {
			case socketmode.EventTypeConnected:
				log.Info("connected to Slack")
			case socketmode.EventTypeConnectionError:
				log.Warn("Slack connection error, retrying")
			case socketmode.EventTypeInvalidAuth:
				return finish(errors.New("slack rejected the app token"))
			case socketmode.EventTypeEventsAPI:
				api, ok := evt.Data.(slackevents.EventsAPIEvent)
				if !ok || evt.Request == nil {
					continue
				}
				select {
				case work <- api.InnerEvent.Data:
					// Acknowledge only what was accepted; Slack redelivers the rest.
					if err := sm.Ack(*evt.Request); err != nil {
						log.Warn("acknowledge event", "err", err)
					}
				default:
					log.Error("event queue full, leaving event for redelivery")
				}
			}
		}
	}
}

func dispatch(ctx context.Context, b *bot.Bot, inner any, log *slog.Logger) {
	// One bad event must not take the bot down.
	defer func() {
		if r := recover(); r != nil {
			log.Error("event handler panicked", "panic", r)
		}
	}()
	switch e := inner.(type) {
	case *slackevents.MessageEvent:
		switch e.SubType {
		case "", "thread_broadcast", "file_share", "me_message":
			if e.BotID == "" {
				b.HandleMessage(ctx, bot.Message{
					Channel: e.Channel, User: e.User, Text: e.Text,
					TS: e.TimeStamp, ThreadTS: e.ThreadTimeStamp, DM: e.ChannelType == "im",
				})
			}
		case "message_deleted":
			b.HandleDeleted(ctx, e.Channel, e.DeletedTimeStamp)
		}
	case *slackevents.ReactionAddedEvent:
		if e.Item.Type == "message" {
			b.HandleReaction(ctx, bot.Reaction{Channel: e.Item.Channel, TS: e.Item.Timestamp, User: e.User, Author: e.ItemUser, Name: e.Reaction})
		}
	case *slackevents.ReactionRemovedEvent:
		if e.Item.Type == "message" {
			b.HandleReaction(ctx, bot.Reaction{Channel: e.Item.Channel, TS: e.Item.Timestamp, User: e.User, Author: e.ItemUser, Name: e.Reaction, Removed: true})
		}
	}
}
