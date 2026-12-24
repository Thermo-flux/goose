package bot

import (
	"context"
	"fmt"
	"strings"
	"unicode"

	"github.com/Thermo-flux/goose/internal/scoring"
	"github.com/Thermo-flux/goose/internal/store"
)

// boardSize caps the names listed on the canvas.
const boardSize = 100

// RefreshBoard keeps the leaderboard canvas current. The canvas belongs to
// Goose, members of the official channel can only read it, and it names people
// in plain text so that editing it cannot notify anyone. It is safe to call as
// often as you like, but not concurrently.
func (b *Bot) RefreshBoard(ctx context.Context) {
	if !b.Config.Board.Enabled {
		return
	}
	if err := b.refreshBoard(ctx); err != nil {
		b.Log.Warn("leaderboard canvas not updated, will retry", "err", err)
	}
}

func (b *Bot) refreshBoard(ctx context.Context) error {
	listed, _, err := b.scores.Leaderboard(ctx, scoring.Query{
		Include: func(m store.Member) bool { return m.OptedIn && m.Public && b.ranked(m) },
		Limit:   boardSize,
	})
	if err != nil {
		return err
	}
	text := b.boardText(ctx, listed)

	id, err := b.Store.State(ctx, "board_id")
	if err != nil {
		return err
	}
	if id == "" {
		if id, err = b.Chat.CreateBoard(ctx, "Pond Leaderboard", text); err != nil {
			return fmt.Errorf("create: %w", err)
		}
		if err := b.Store.SetState(ctx, "board_id", id); err != nil {
			return err
		}
		if err := b.Store.SetState(ctx, "board_text", text); err != nil {
			return err
		}
	}
	// Separate from creating, so a failure here cannot make a second canvas.
	shared, err := b.Store.State(ctx, "board_shared")
	if err != nil {
		return err
	}
	if shared != id {
		if err := b.Chat.ShareBoard(ctx, id, b.Config.OfficialChannel); err != nil {
			return fmt.Errorf("share: %w", err)
		}
		if err := b.Store.SetState(ctx, "board_shared", id); err != nil {
			return err
		}
	}
	last, err := b.Store.State(ctx, "board_text")
	if err != nil {
		return err
	}
	if last != text {
		if err := b.Chat.UpdateBoard(ctx, id, text); err != nil {
			return fmt.Errorf("edit: %w", err)
		}
		if err := b.Store.SetState(ctx, "board_text", text); err != nil {
			return err
		}
	}
	return b.tagNewcomers(ctx, id, listed)
}

// tagNewcomers mentions each member once, ever, when they first appear on the
// board. They are recorded before the message is sent: if sending fails they
// are never tagged, which is better than being tagged twice.
func (b *Bot) tagNewcomers(ctx context.Context, id string, listed []scoring.Member) error {
	if !b.Config.Board.TagOnce || b.flag(ctx, "paused") {
		return nil
	}
	var fresh []string
	for _, m := range listed {
		tagged, err := b.Store.State(ctx, "tagged:"+m.ID)
		if err != nil {
			return err
		}
		if tagged == "" && !m.Quiet {
			fresh = append(fresh, m.ID)
		}
	}
	if len(fresh) == 0 {
		return nil
	}
	mentions := make([]string, len(fresh))
	for i, user := range fresh {
		if err := b.Store.SetState(ctx, "tagged:"+user, "1"); err != nil {
			return err
		}
		mentions[i] = "<@" + user + ">"
	}
	return b.Chat.Post(ctx, b.Config.OfficialChannel, "", fmt.Sprintf(
		"%s you're on the <%s|pond leaderboard>. Say `goose hide` if you'd rather not be listed.",
		strings.Join(mentions, " "), b.Chat.BoardLink(id)))
}

func (b *Bot) boardText(ctx context.Context, listed []scoring.Member) string {
	var out strings.Builder
	out.WriteString("## Standings\n\n")
	if len(listed) == 0 {
		out.WriteString("Nobody is listed yet.\n")
	}
	for i, m := range listed {
		fmt.Fprintf(&out, "%d. %s: PL.%d %s, %g crumbs\n",
			i+1, plain(b.Chat.Name(ctx, m.ID)), m.Level, b.Rules.Title(m.Level), m.Crumbs)
	}
	fmt.Fprintf(&out, "\n## How to take part\n\n"+
		"- `goose join` starts earning crumbs in <#%s>, `goose leave` stops\n"+
		"- `goose show` lists you here, `goose hide` takes you off\n"+
		"- `goose me` shows your own card, only to you\n", b.Config.OfficialChannel)
	out.WriteString("\n## Earning crumbs\n\n- Real messages and active days\n")
	for _, r := range []struct {
		names []string
		what  string
	}{{b.Rules.Reactions.Thanks, "Someone thanks you by reacting with"}, {b.Rules.Reactions.Helpful, "Whoever started a thread marks your reply helpful with"}} {
		if len(r.names) > 0 {
			fmt.Fprintf(&out, "- %s :%s:\n", r.what, strings.Join(r.names, ": or :"))
		}
	}
	if len(b.Config.Thankers) > 0 {
		out.WriteString("- A thank from one of the chosen thankers\n")
	}
	out.WriteString("- Organizer awards\n\n## Privacy\n\n" +
		"Goose reads messages in the channels it is in. When it chats, recent messages there are sent to an AI service. " +
		"Only members who joined earn crumbs.\n")
	return out.String()
}

// plain strips what a display name could use to add a mention, a link or
// formatting to the canvas.
func plain(name string) string {
	name = strings.Map(func(r rune) rune {
		switch {
		case strings.ContainsRune("@<>[]()!*_~`#|\\:", r):
			return -1
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, name)
	if name = strings.TrimSpace(name); name == "" {
		return "A member"
	}
	return name
}
