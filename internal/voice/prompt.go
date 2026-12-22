package voice

import (
	"cmp"
	"embed"
	"io/fs"
	"math"
	"regexp"
	"slices"
	"strings"
)

//go:embed assets/persona.md assets/knowledge/*.md
var assets embed.FS

// DefaultPersona is the built-in persona, the single source of Goose's character.
func DefaultPersona() (string, error) {
	b, err := assets.ReadFile("assets/persona.md")
	return string(b), err
}

type page struct{ title, text string }

// Knowledge looks up program documentation relevant to a question.
type Knowledge struct{ pages []page }

// LoadKnowledge reads the embedded documentation, split at level-one headings.
func LoadKnowledge() (*Knowledge, error) {
	k := &Knowledge{}
	files, err := fs.Glob(assets, "assets/knowledge/*.md")
	if err != nil {
		return nil, err
	}
	heading := regexp.MustCompile(`(?m)^# `)
	for _, f := range files {
		b, err := assets.ReadFile(f)
		if err != nil {
			return nil, err
		}
		for _, chunk := range heading.Split(string(b), -1) {
			if chunk = strings.TrimSpace(chunk); chunk != "" {
				title, _, _ := strings.Cut(chunk, "\n")
				k.pages = append(k.pages, page{strings.ToLower(title), "# " + chunk})
			}
		}
	}
	return k, nil
}

// Only words specific to the program; generic ones such as "level" or "open"
// pulled thousands of characters of docs into unrelated chat.
var about = regexp.MustCompile(`(?i)\b(?:loadout|ysws|hack ?club|requisitions?|hackatime|rsvp|lapse|ore|eligib\w*|track xp|field requisition|custom orders?|era points)\b`)

var word = regexp.MustCompile(`[a-z0-9]{3,}`)

// Lookup returns the most relevant pages, or "" when the question is not about
// the program. Rare words weigh more than common ones.
func (k *Knowledge) Lookup(question string, maxChars int) string {
	if !about.MatchString(question) {
		return ""
	}
	words := word.FindAllString(strings.ToLower(question), -1)
	slices.Sort(words)
	words = slices.Compact(words)

	scores := make([]float64, len(k.pages))
	lower := make([]string, len(k.pages))
	for i, p := range k.pages {
		lower[i] = strings.ToLower(p.text)
	}
	for _, w := range words {
		found := 0
		for _, text := range lower {
			if strings.Contains(text, w) {
				found++
			}
		}
		if found == 0 {
			continue
		}
		weight := math.Log1p(float64(len(k.pages)) / float64(found))
		for i, p := range k.pages {
			n := min(strings.Count(lower[i], w), 5) + 5*strings.Count(p.title, w)
			scores[i] += weight * float64(n)
		}
	}
	order := make([]int, len(k.pages))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(scores[b], scores[a]) })

	var out strings.Builder
	for _, i := range order {
		if scores[i] == 0 {
			break
		}
		if out.Len()+len(k.pages[i].text) <= maxChars {
			out.WriteString(k.pages[i].text + "\n\n")
		}
	}
	return out.String()
}
