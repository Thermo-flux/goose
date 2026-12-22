package voice

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFilterKeepsWords(t *testing.T) {
	f := NewFilter(400, []string{"https://loadout.example/"}, []string{"cash"})
	for _, same := range []string{"It is based on fried rice.", "Meet at 10:30:45 today.", "I cooked noodles for you."} {
		if got, ok := f.Apply(same); !ok || got != same {
			t.Errorf("Apply(%q) = %q", same, got)
		}
	}
	cases := map[string]string{
		"See [the docs](https://loadout.example/gear).": "See <https://loadout.example/gear|the docs>.",
		"Go to https://evil.example/x now":              "Go to  now",
		"Hi <!channel> and <@U123>":                     "Hi  and",
		"a < b":                                         "a &lt; b",
		"<think>hmm</think>Done":                        "Done",
	}
	for in, want := range cases {
		if got, _ := f.Apply(in); got != want {
			t.Errorf("Apply(%q) = %q, want %q", in, got, want)
		}
	}
	if got, ok := f.Apply("Win CASH now"); ok {
		t.Errorf("blocked reply returned %q", got)
	}
}

func TestLinkPrefixStopsAtBoundary(t *testing.T) {
	f := NewFilter(400, []string{"https://loadout.example"}, nil)
	if got, _ := f.Apply("x https://loadout.example.evil.net/a"); got != "x" {
		t.Errorf("got %q", got)
	}
}

func TestKnowledge(t *testing.T) {
	k, err := LoadKnowledge()
	if err != nil {
		t.Fatal(err)
	}
	if k.Lookup("how do I join loadout?", 9000) == "" {
		t.Error("no documentation for a program question")
	}
	for _, q := range []string{"what level of spice?", "open the boba shop"} {
		if k.Lookup(q, 9000) != "" {
			t.Errorf("%q pulled documentation", q)
		}
	}
}

func TestAnthropicRequestAndResponse(t *testing.T) {
	var body map[string]any
	stop := "end_turn"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &body); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"m","type":"message","role":"assistant","model":"claude-haiku-5-5","stop_reason":"`+stop+`",
			"content":[{"type":"thinking","thinking":"","signature":"s"},{"type":"text","text":"Quack."}],
			"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer server.Close()
	p := NewAnthropic("test-key", "claude-haiku-5-5", server.URL)

	got, err := p.Complete(context.Background(), Request{Stable: "persona", Extra: "docs", User: "hi"})
	if err != nil || got != "Quack." {
		t.Fatalf("Complete = %q, %v", got, err)
	}
	for _, rejected := range []string{"temperature", "top_p", "top_k"} {
		if _, ok := body[rejected]; ok {
			t.Errorf("request sends %s, which Haiku 5.5 rejects", rejected)
		}
	}
	system, _ := json.Marshal(body["system"])
	if body["model"] != "claude-haiku-5-5" || !strings.Contains(string(system), `"cache_control"`) {
		t.Errorf("request = %v", body)
	}

	stop = "refusal"
	if _, err := p.Complete(context.Background(), Request{Stable: "p", User: "hi"}); !errors.Is(err, ErrRefused) {
		t.Fatalf("refusal gave %v", err)
	}
}
