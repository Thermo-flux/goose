package voice

import (
	_ "embed" // for the emote guide
	"regexp"
	"strings"
)

// EmoteGuide tells the model what each workspace emote looks like and when to
// use it. It is also the list of emotes Goose may post: add a line to add one.
//
//go:embed assets/emotes.md
var EmoteGuide string

var (
	shortcode = regexp.MustCompile(`:[a-z0-9_+\-]*[a-z_][a-z0-9_+\-]*:`)
	// The guide writes emotes in backticks and the model sometimes copies that,
	// or uses quotes: Slack then shows code, and dropping the emote would leave
	// the marks behind.
	quoted     = regexp.MustCompile("[`'\"]+ *(" + shortcode.String() + ") *[`'\"]+")
	emptyMarks = regexp.MustCompile("[ \t]*(` *`|' *'(?:[ \t]|$))")
	pictograph = regexp.MustCompile(`[\x{1F000}-\x{1FAFF}\x{2600}-\x{27BF}\x{FE0F}\x{200D}]`)

	emotes = func() map[string]bool {
		out := map[string]bool{}
		for _, line := range strings.Split(EmoteGuide, "\n") {
			if rest, ok := strings.CutPrefix(line, "- `:"); ok {
				name, _, _ := strings.Cut(rest, ":`")
				out[":"+name+":"] = true
			}
		}
		return out
	}()
)

// limitEmotes keeps the first listed emote and drops the rest, along with
// invented names and Unicode emoji. The guide asks for restraint; this makes
// sure of it.
func limitEmotes(text string) string {
	kept := false
	text = quoted.ReplaceAllString(text, "$1")
	text = shortcode.ReplaceAllStringFunc(text, func(s string) string {
		if kept || !emotes[s] {
			return ""
		}
		kept = true
		return s
	})
	text = pictograph.ReplaceAllString(text, "")
	return emptyMarks.ReplaceAllString(text, "")
}

// HasEmote reports whether text carries an emote.
func HasEmote(text string) bool { return shortcode.MatchString(text) }

// WithoutEmotes removes every emote.
func WithoutEmotes(text string) string {
	return strings.TrimSpace(shortcode.ReplaceAllString(text, ""))
}
