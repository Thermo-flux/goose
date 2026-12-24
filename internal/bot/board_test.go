package bot

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Thermo-flux/goose/internal/store"
)

func (w *world) listed(user string) {
	w.t.Helper()
	ctx := context.Background()
	if err := w.Store.SetMember(ctx, store.Member{ID: user, OptedIn: true, Public: true}); err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.Store.Add(ctx, store.Record{UserID: user, Kind: "star", Week: "2026-W52", Day: "2026-12-23", Actor: boss, Created: w.now}); err != nil {
		w.t.Fatal(err)
	}
}

func TestBoardTagsEachMemberOnce(t *testing.T) {
	w := newWorld(t)
	w.Config.Board.Enabled, w.Config.Board.TagOnce = true, true
	ctx := context.Background()
	w.listed(ann)
	w.RefreshBoard(ctx)
	w.RefreshBoard(ctx) // nothing changed
	w.listed(ann)       // score changes
	w.RefreshBoard(ctx)

	if len(w.chat.posts) != 1 || !strings.Contains(w.chat.posts[0].text, "<@"+ann+">") {
		t.Fatalf("want one tag, got %+v", w.chat.posts)
	}
	if len(w.chat.boards) != 2 || len(w.chat.readers) != 1 || w.chat.readers[0] != official {
		t.Fatalf("boards %d readers %v", len(w.chat.boards), w.chat.readers)
	}
	for _, text := range w.chat.boards {
		if strings.Contains(text, "@") {
			t.Fatalf("the canvas must not mention anyone: %s", text)
		}
	}

	w.listed(ben)
	w.RefreshBoard(ctx)
	last := w.chat.posts[len(w.chat.posts)-1].text
	if len(w.chat.posts) != 2 || strings.Contains(last, ann) || !strings.Contains(last, ben) {
		t.Fatalf("only the newcomer is tagged: %+v", w.chat.posts)
	}
}

func TestBoardWithoutTagsSaysNothing(t *testing.T) {
	w := newWorld(t)
	w.Config.Board.Enabled = true
	w.listed(ann)
	w.chat.shareErr = errors.New("nope")
	w.RefreshBoard(context.Background())
	w.chat.shareErr = nil
	w.RefreshBoard(context.Background())
	if len(w.chat.posts) != 0 || len(w.chat.boards) != 1 || len(w.chat.readers) != 1 {
		t.Fatalf("posts %v boards %d readers %v", w.chat.posts, len(w.chat.boards), w.chat.readers)
	}
}

func TestPlainNames(t *testing.T) {
	if got := plain("![](@U123)\n# x"); strings.ContainsAny(got, "@![]()#\n") {
		t.Fatalf("got %q", got)
	}
}
