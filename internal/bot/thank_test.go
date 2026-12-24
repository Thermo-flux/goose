package bot

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Thermo-flux/goose/internal/pond"
)

func TestOnlyThankersThankAndTheyAreNotRanked(t *testing.T) {
	w := newWorld(t)
	const giver = "U0THANKER01"
	w.Config.Thankers = []string{giver}
	w.say(ann, "goose join")
	w.say(giver, "goose join")
	week := pond.WeekKey(w.now, time.UTC)

	w.say(ben, "goose thank <@"+ann+">")
	w.say(boss, "goose thank <@"+ann+">")
	if got := w.stand(ann).Weeks[week].Thanks; got != 0 {
		t.Fatalf("someone else gave thanks: %d", got)
	}
	posts := len(w.chat.posts)
	w.say(giver, "goose thank <@"+ann+"> great help")
	w.say(giver, "goose thank <@"+ann+">")
	if got := w.stand(ann).Weeks[week].Thanks; got != 2 {
		t.Fatalf("thanks = %d, reply %q", got, w.lastPrivate())
	}
	if len(w.chat.posts) != posts+2 || strings.Contains(w.chat.posts[posts].text, "<@") {
		t.Fatalf("want one public note without a mention: %+v", w.chat.posts[posts:])
	}

	w.say(ann, "goose thank <@"+giver+">")
	members, err := w.Store.Members(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		if m.ID == giver && w.ranked(m) {
			t.Fatal("a thanker is still ranked")
		}
	}
}
