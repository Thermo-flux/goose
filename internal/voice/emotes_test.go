package voice

import (
	"strings"
	"testing"
)

func TestOneListedEmotePerReply(t *testing.T) {
	f := NewFilter(400, nil, nil)
	for in, want := range map[string]string{
		"WAH it live :duck-dance:":          "WAH it live :duck-dance:",
		"go eat :bread: :bread: :hii:":      "go eat :bread:",
		"nice :sparkles: :3c:":              "nice  :3c:",
		"Meet at 10:30:45 \U0001F600 today": "Meet at 10:30:45  today",
	} {
		if got, _ := f.Apply(in); got != want {
			t.Errorf("Apply(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEveryGuideLineIsAnEmote(t *testing.T) {
	lines := strings.Count(EmoteGuide, "\n- `:")
	if len(emotes) != lines || lines < 38 {
		t.Fatalf("%d emotes from %d lines", len(emotes), lines)
	}
}
