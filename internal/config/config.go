// Package config loads settings from config.json and secrets from the environment.
// It refuses to start on anything that would make the bot silently misbehave.
package config

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // the Docker image has no system time zone database
)

// Config is the whole runtime configuration. Unknown keys in config.json are an
// error, so a typo cannot silently fall back to a default.
type Config struct {
	OfficialChannel  string   `json:"official_channel_id"`
	ChatChannels     []string `json:"chat_channel_ids"`
	OrganizerChannel string   `json:"organizer_channel_id"`
	Organizers       []string `json:"organizer_user_ids"`
	// Thankers are the only people who can `goose thank`, and are left off the
	// leaderboards.
	Thankers []string `json:"thanker_user_ids"`
	Timezone string   `json:"timezone"`

	Voice struct {
		Enabled      bool     `json:"enabled"`
		HourlyLimit  int      `json:"hourly_limit_per_member"`
		MaxChars     int      `json:"max_reply_chars"`
		AllowedLinks []string `json:"allowed_link_prefixes"`
		BlockedWords []string `json:"blocked_words"`
	} `json:"voice"`

	Distress struct {
		// Scope is "addressed" (only messages sent to Goose) or "all" (every
		// message in a watched channel; checked locally, never sent to a model).
		Scope string `json:"scope"`
		Reply string `json:"reply"`
	} `json:"distress"`

	Reactions struct {
		PerHour  int      `json:"budget_per_hour"`
		Triggers []string `json:"trigger_words"`
		// Emotes picks the reaction for a trigger word; the default is duck.
		Emotes map[string]string `json:"emote_for"`
	} `json:"reactions"`

	// Board is the read-only leaderboard canvas. It needs the canvases:write
	// scope. TagOnce mentions each listed member a single time.
	Board struct {
		Enabled bool `json:"enabled"`
		TagOnce bool `json:"tag_once"`
	} `json:"board"`

	BackupsToKeep int `json:"backups_to_keep"`

	// From the environment only.
	SlackBotToken string         `json:"-"`
	SlackAppToken string         `json:"-"`
	AIProvider    string         `json:"-"`
	AIKey         string         `json:"-"`
	AIModel       string         `json:"-"`
	AIBaseURL     string         `json:"-"`
	DBPath        string         `json:"-"`
	PersonaPath   string         `json:"-"`
	RulesPath     string         `json:"-"`
	Location      *time.Location `json:"-"`
}

var (
	channelID = regexp.MustCompile(`^[CG][A-Z0-9]{6,}$`)
	userID    = regexp.MustCompile(`^[UW][A-Z0-9]{6,}$`)
)

// LoadDotEnv sets variables from a KEY=VALUE file without overriding ones that
// are already set. A missing file is not an error.
func LoadDotEnv(path string) error {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if _, set := os.LookupEnv(key); !set {
			if err := os.Setenv(key, strings.Trim(strings.TrimSpace(value), `"'`)); err != nil {
				return err
			}
		}
	}
	return s.Err()
}

// Load reads and validates the configuration.
func Load(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open config: %w", err)
	}
	defer f.Close()

	c := &Config{}
	c.Voice.Enabled = true
	c.Voice.HourlyLimit = 30
	c.Voice.MaxChars = 400
	c.Distress.Scope = "addressed"
	c.Reactions.PerHour = 6
	c.BackupsToKeep = 14
	c.Timezone = "UTC"

	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if err := d.Decode(c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}

	env := func(key, fallback string) string {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
		return fallback
	}
	c.SlackBotToken = env("SLACK_BOT_TOKEN", "")
	c.SlackAppToken = env("SLACK_APP_TOKEN", "")
	c.AIProvider = strings.ToLower(env("AI_PROVIDER", "anthropic"))
	if c.AIProvider == "custom" { // what the Python bot called it
		c.AIProvider = "openai"
	}
	c.AIKey = env("AI_API_KEY", "")
	c.AIModel = env("AI_MODEL", "claude-haiku-5-5")
	c.AIBaseURL = env("AI_BASE_URL", "")
	c.DBPath = env("DB_PATH", "data/goose.db")
	c.PersonaPath = env("PERSONA_PATH", "")
	c.RulesPath = env("RULES_PATH", "rules.json")

	return c, c.validate()
}

func (c *Config) validate() error {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	if !channelID.MatchString(c.OfficialChannel) {
		add("official_channel_id must be a Slack channel ID")
	}
	for _, id := range c.ChatChannels {
		if !channelID.MatchString(id) {
			add("chat_channel_ids: %q is not a channel ID", id)
		}
	}
	// Distress alerts and reports must have somewhere to go.
	if !channelID.MatchString(c.OrganizerChannel) {
		add("organizer_channel_id is required: safety alerts and reports are sent there")
	}
	if len(c.Organizers) == 0 {
		add("organizer_user_ids is required: without it nobody can give stars or pause the bot")
	}
	for _, id := range c.Organizers {
		if !userID.MatchString(id) {
			add("organizer_user_ids: %q is not a user ID", id)
		}
	}
	for _, id := range c.Thankers {
		if !userID.MatchString(id) {
			add("thanker_user_ids: %q is not a user ID", id)
		}
	}
	loc, err := time.LoadLocation(c.Timezone)
	if err != nil {
		add("timezone %q is unknown", c.Timezone)
	}
	c.Location = loc
	if c.Distress.Scope != "addressed" && c.Distress.Scope != "all" {
		add(`distress.scope must be "addressed" or "all"`)
	}
	if strings.TrimSpace(c.Distress.Reply) == "" {
		add("distress.reply must not be empty")
	}
	if c.Voice.MaxChars < 100 || c.Voice.MaxChars > 3000 {
		add("voice.max_reply_chars must be between 100 and 3000")
	}
	if c.BackupsToKeep < 1 {
		add("backups_to_keep must be at least 1")
	}
	switch c.AIProvider {
	case "anthropic":
	case "openai":
		if c.AIBaseURL == "" {
			add("AI_BASE_URL is required when AI_PROVIDER=openai")
		}
	default:
		add("AI_PROVIDER must be anthropic or openai")
	}
	if c.Voice.Enabled && c.AIKey == "" {
		add("AI_API_KEY is required while voice.enabled is true")
	}

	if len(problems) > 0 {
		return errors.New("invalid configuration:\n  - " + strings.Join(problems, "\n  - "))
	}
	return nil
}

// IsOrganizer reports whether the user may run organizer commands.
func (c *Config) IsOrganizer(user string) bool {
	for _, id := range c.Organizers {
		if id == user {
			return true
		}
	}
	return false
}

// IsThanker reports whether the user may give thanks.
func (c *Config) IsThanker(user string) bool { return slices.Contains(c.Thankers, user) }

// Watches reports whether Goose listens in a (non-DM) channel.
func (c *Config) Watches(channel string) bool {
	if channel == c.OfficialChannel {
		return true
	}
	for _, id := range c.ChatChannels {
		if id == channel {
			return true
		}
	}
	return false
}
