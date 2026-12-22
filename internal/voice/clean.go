package voice

import (
	"regexp"
	"strings"
)

// NoReply is what the model sends to stay quiet in a thread.
const NoReply = "[[NO_REPLY]]"

// Concern is what the model is asked to send when the writer may be at risk.
// The keyword list only catches set phrases; the model reads meaning.
const Concern = "[[CONCERN]]"

// Declined reports whether the model chose silence. The match is on the exact
// token, so a sentence containing "no reply" is still delivered.
func Declined(reply string) bool { return strings.Contains(reply, NoReply) }

var (
	think     = regexp.MustCompile(`(?is)<think>.*?(?:</think>|$)`)
	mdLink    = regexp.MustCompile(`\[([^\]\n]+)\]\((https?://[^\s)]+)\)`)
	mdBold    = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
	angled    = regexp.MustCompile(`<[^<>\n]*>`)
	plainLink = regexp.MustCompile(`https?://[^\s<>|]+`)
)

// Filter is the last gate before a model reply reaches Slack.
type Filter struct {
	MaxChars     int
	AllowedLinks []string
	blocked      *regexp.Regexp
}

// NewFilter builds a filter. Replies containing a blocked word are withheld.
func NewFilter(maxChars int, allowedLinks, blockedWords []string) Filter {
	f := Filter{MaxChars: maxChars, AllowedLinks: allowedLinks}
	var quoted []string
	for _, w := range blockedWords {
		if w = strings.TrimSpace(w); w != "" {
			quoted = append(quoted, regexp.QuoteMeta(w))
		}
	}
	if len(quoted) > 0 {
		f.blocked = regexp.MustCompile(`(?i)\b(?:` + strings.Join(quoted, "|") + `)\b`)
	}
	return f
}

// Apply returns the text to send, or false if the reply must not be sent. It
// converts formatting and removes unsafe constructs, but never rewrites words.
func (f Filter) Apply(reply string) (string, bool) {
	reply = think.ReplaceAllString(reply, "")
	reply = mdLink.ReplaceAllString(reply, "<$2|$1>")
	reply = mdBold.ReplaceAllString(reply, "*$1*")
	if f.blocked != nil && f.blocked.MatchString(reply) {
		return "", false
	}

	// Angle brackets are how Slack pings people and channels. Only allowed
	// links survive in that form.
	var keep []string
	reply = angled.ReplaceAllStringFunc(reply, func(s string) string {
		url, label, _ := strings.Cut(s[1:len(s)-1], "|")
		if f.allowed(url) {
			keep = append(keep, s)
			return "\x00"
		}
		return label
	})
	reply = strings.NewReplacer("<", "&lt;", ">", "&gt;").Replace(reply)
	reply = plainLink.ReplaceAllStringFunc(reply, func(url string) string {
		if f.allowed(url) {
			return url
		}
		return ""
	})
	reply = truncate(strings.TrimSpace(limitEmotes(reply)), f.MaxChars)
	for _, s := range keep {
		reply = strings.Replace(reply, "\x00", s, 1)
	}
	reply = strings.ReplaceAll(reply, "\x00", "")
	return reply, reply != ""
}

func (f Filter) allowed(url string) bool {
	url = strings.TrimRight(url, ".,;:!?)") // sentence punctuation
	for _, p := range f.AllowedLinks {
		if p == "" || !strings.HasPrefix(url, p) {
			continue
		}
		// The prefix must end at a boundary, so example.com does not allow
		// example.com.evil.net.
		rest := url[len(p):]
		if rest == "" || strings.HasSuffix(p, "/") || strings.ContainsRune("/?#", rune(rest[0])) {
			return true
		}
	}
	return false
}

// truncate shortens to a whole sentence or word, counting characters not bytes.
func truncate(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	cut := string(r[:limit-1])
	if i := strings.LastIndexAny(cut, ".!?"); i >= len(cut)/2 {
		return cut[:i+1]
	}
	if i := strings.LastIndexByte(cut, ' '); i > 0 {
		cut = cut[:i]
	}
	return cut + "…"
}
