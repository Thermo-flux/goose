package safety

import "testing"

func TestDistress(t *testing.T) {
	for _, s := range []string{"I want to die", "i've been feeling suicidal", "I can’t go on anymore",
		"thinking about killing myself",
		"everyone would be better off if im not around", "i feel like a burden to everyone",
		"im so tired of existing", "i keep thinking about not waking up", "i wish i could just disappear forever",
		"nobody would even notice if i disappeared",
		"I don't want to be here anymore", "i dont wanna be alive", "I wish I was dead",
		"i've been feeling hopeless about school", "everyone would be better off without me", "i was assaulted last night", "I keep hurting myself"} {
		if !Distress(s) {
			t.Errorf("missed %q", s)
		}
	}
	for _, s := range []string{"I'm starving, boba time", "that bug is gonna kill me",
		"this API is abused by bots", "I can't go on the call today",
		"I don't want to be here for the meeting", "i don't want to live in Delhi", "I'm hopeless at soldering", "the end of the sprint"} {
		if Distress(s) {
			t.Errorf("false alarm %q", s)
		}
	}
}

func TestRedact(t *testing.T) {
	for _, s := range []string{"xapp-1-A0123-456-abcdefgh", "xoxb-1234567890-abc", "sk-proj-abcdefghijklmnop1234", "AKIAABCDEFGHIJKLMNOP"} {
		if got := Redact(s); got != "[redacted]" {
			t.Errorf("Redact(%q) = %q", s, got)
		}
	}
	if s := "skateboarding-tonight with the crew"; Redact(s) != s {
		t.Errorf("redacted ordinary words: %q", Redact(s))
	}
}
