// Package safety holds the text checks that do not depend on a model: distress
// detection and credential redaction.
package safety

import (
	"regexp"
	"strings"
)

// The list favours first-person statements. Bare words such as "kill me",
// "abuse" or "starving" fire on everyday chat about bugs and food, which teaches
// organizers to ignore alerts. It is still only a keyword net and will miss things.
var distress = regexp.MustCompile(`\b(?:` +
	`kill(?:ing)? myself|suicidal|(?:commit|committing|attempt(?:ed)?) suicide|` +
	`end(?:ing)? my (?:own )?life|end it all|take my own life|` +
	`(?:don'?t|do not) (?:want to|wanna) (?:be alive|(?:be here|exist|live|wake up) any ?more)|` +
	`wish i (?:was|were) (?:dead|never born)|wish i wasn'?t (?:alive|born)|` +
	`no point (?:in )?(?:living|being alive)|tired of (?:living|being alive)|everyone would be better off without me|` +
	`(?:i feel|i'?m feeling|i am feeling|i'?ve been feeling|i have been feeling) (?:so |really )?hopeless|` +
	`better off (?:if (?:i'?m|i am|i was|i were) (?:not (?:around|here|alive)|gone|dead)|with ?out me)|` +
	`(?:i'?m|i am|i feel like|feel like i'?m) (?:such )?a burden|tired of existing|` +
	`(?:thinking about|wish i (?:could|would)) (?:just )?(?:not waking up|never waking up|disappear(?: forever)?)|` +
	`no ?(?:body| one) would (?:even )?(?:notice|care) if i (?:disappeared|died|was gone|were gone)|` +
	`(?:want|wanna|going) to die|wanna die|better off dead|(?:no|nothing) (?:reason )?to live for|no reason to live|` +
	`self[- ]?harm(?:ing|ed)?|(?:hurt|cut|cutting|hurting) myself|` +
	`can'?t go on (?:anymore|any more|like this)|` +
	`(?:i am|i'?m|i have been|i'?ve been|i was|i got) (?:being )?(?:abused|assaulted|raped|beaten|overdosing)|` +
	`(?:i am|i'?m|i have|i'?ve) (?:been )?overdosed?` +
	`)\b`)

// Distress reports whether a message suggests its writer needs a human.
func Distress(text string) bool {
	text = strings.ToLower(strings.ReplaceAll(text, "’", "'"))
	return distress.MatchString(strings.Join(strings.Fields(text), " "))
}

var secrets = []*regexp.Regexp{
	regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`),
	regexp.MustCompile(`\bx(?:ox[a-z]|app)-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_\-]{16,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_\-]{16,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_\-]{30,})`),
	regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/\-]{16,}=*`),
}

// Redact removes common credential formats before text leaves the server.
func Redact(text string) string {
	for _, re := range secrets {
		text = re.ReplaceAllString(text, "[redacted]")
	}
	return text
}
