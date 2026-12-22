package safety

import "testing"

func TestDistress(t *testing.T) {
	for _, s := range []string{"I want to die", "i've been feeling suicidal", "I can’t go on anymore",
		"thinking about killing myself", "i was assaulted last night", "I keep hurting myself"} {
		if !Distress(s) {
			t.Errorf("missed %q", s)
		}
	}
	for _, s := range []string{"I'm starving, boba time", "that bug is gonna kill me",
		"this API is abused by bots", "I can't go on the call today", "the end of the sprint"} {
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
