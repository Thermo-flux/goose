package slackio

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// The Python bot handled reactions it had never subscribed to. This keeps the
// manifest and the code in step.
func TestManifestCoversWhatTheCodeUses(t *testing.T) {
	b, err := os.ReadFile("../../slack_manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		OAuth struct {
			Scopes struct {
				Bot []string `json:"bot"`
			} `json:"scopes"`
		} `json:"oauth_config"`
		Settings struct {
			Events struct {
				Bot []string `json:"bot_events"`
			} `json:"event_subscriptions"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"message.channels", "message.groups", "message.im", "reaction_added", "reaction_removed"} {
		if !slices.Contains(m.Settings.Events.Bot, event) {
			t.Errorf("manifest does not subscribe to %s", event)
		}
	}
	for _, scope := range []string{"chat:write", "channels:history", "groups:history", "im:history",
		"channels:read", "groups:read", "reactions:read", "reactions:write", "users:read"} {
		if !slices.Contains(m.OAuth.Scopes.Bot, scope) {
			t.Errorf("manifest lacks the %s scope", scope)
		}
	}
}
