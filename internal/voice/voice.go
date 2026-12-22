// Package voice turns a request into a short reply from a language model.
package voice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

// Request is one model call. Stable is identical across calls (so it can be
// cached); Extra and User change per message.
type Request struct {
	Stable, Extra, User string
}

// Provider is a model backend.
type Provider interface {
	Complete(ctx context.Context, r Request) (string, error)
}

// ErrRefused means the model declined to answer.
var ErrRefused = errors.New("model declined the request")

var errEmpty = errors.New("model returned no text")

// Thinking counts toward this limit, so it is well above the length of a reply.
const maxTokens = 2048

type claude struct {
	client anthropic.Client
	model  string
}

// NewAnthropic returns a provider for the Claude API.
func NewAnthropic(key, model, baseURL string) Provider {
	opts := []option.RequestOption{option.WithAPIKey(key), option.WithMaxRetries(1)}
	if baseURL != "" {
		opts = append(opts, option.WithBaseURL(baseURL))
	}
	return &claude{anthropic.NewClient(opts...), model}
}

func (c *claude) Complete(ctx context.Context, r Request) (string, error) {
	system := []anthropic.TextBlockParam{{Text: r.Stable, CacheControl: anthropic.NewCacheControlEphemeralParam()}}
	if r.Extra != "" {
		system = append(system, anthropic.TextBlockParam{Text: r.Extra})
	}
	msg, err := c.client.Messages.New(ctx, anthropic.MessageNewParams{
		Model:     anthropic.Model(c.model),
		MaxTokens: maxTokens,
		System:    system,
		Messages:  []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(r.User))},
		// Low effort suits short chat. No sampling parameters: Haiku 5.5 rejects them.
		OutputConfig: anthropic.OutputConfigParam{Effort: anthropic.OutputConfigEffortLow},
	})
	if err != nil {
		return "", err
	}
	if msg.StopReason == anthropic.StopReasonRefusal {
		return "", ErrRefused
	}
	var text strings.Builder
	for _, block := range msg.Content {
		if t, ok := block.AsAny().(anthropic.TextBlock); ok {
			text.WriteString(t.Text)
		}
	}
	if strings.TrimSpace(text.String()) == "" {
		return "", fmt.Errorf("%w (stop reason %q)", errEmpty, msg.StopReason)
	}
	return text.String(), nil
}

type openAI struct {
	key, model, url string
	http            *http.Client
}

// NewOpenAICompatible returns a provider for a /chat/completions endpoint, such
// as a proxy.
func NewOpenAICompatible(key, model, baseURL string) Provider {
	return &openAI{key, model, strings.TrimRight(baseURL, "/") + "/chat/completions", &http.Client{Timeout: 30 * time.Second}}
}

func (o *openAI) Complete(ctx context.Context, r Request) (string, error) {
	type message struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	system := r.Stable
	if r.Extra != "" {
		system += "\n\n" + r.Extra
	}
	body, err := json.Marshal(map[string]any{
		"model":      o.model,
		"max_tokens": maxTokens,
		"messages":   []message{{"system", system}, {"user", r.User}},
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.url, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+o.key)
	req.Header.Set("Content-Type", "application/json")
	res, err := o.http.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("model API returned %s: %.300s", res.Status, data)
	}
	var out struct {
		Choices []struct {
			Message      message `json:"message"`
			FinishReason string  `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return "", fmt.Errorf("decode model response: %w", err)
	}
	if len(out.Choices) == 0 || strings.TrimSpace(out.Choices[0].Message.Content) == "" {
		return "", errEmpty
	}
	if out.Choices[0].FinishReason == "content_filter" {
		return "", ErrRefused
	}
	return out.Choices[0].Message.Content, nil
}
