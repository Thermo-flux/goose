// Command goose runs the Goose Lee Slack bot.
//
//	goose                     run the bot
//	goose check               validate configuration and exit
//	goose import <old.db>     copy data from the Python bot, once
//	goose preview <rules.json> show whose level a rules change would move
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Thermo-flux/goose/internal/bot"
	"github.com/Thermo-flux/goose/internal/config"
	"github.com/Thermo-flux/goose/internal/pond"
	"github.com/Thermo-flux/goose/internal/scoring"
	"github.com/Thermo-flux/goose/internal/slackio"
	"github.com/Thermo-flux/goose/internal/store"
	"github.com/Thermo-flux/goose/internal/voice"
	"github.com/slack-go/slack"
	"github.com/slack-go/slack/socketmode"
)

func main() {
	configPath := flag.String("config", "config.json", "path to config.json")
	envPath := flag.String("env", ".env", "path to the .env file")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, log, *configPath, *envPath, flag.Args()); err != nil {
		log.Error(err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger, configPath, envPath string, args []string) error {
	if err := config.LoadDotEnv(envPath); err != nil {
		return fmt.Errorf("read %s: %w", envPath, err)
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}

	rules, err := pond.Load(cfg.RulesPath)
	if err != nil {
		return err
	}

	command := ""
	if len(args) > 0 {
		command = args[0]
	}
	switch command {
	case "check":
		log.Info("configuration is valid")
		return nil
	case "", "import", "preview":
	default:
		return fmt.Errorf("unknown command %q", command)
	}

	db, err := store.Open(ctx, cfg.DBPath)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer db.Close()

	if command == "import" {
		if len(args) != 2 {
			return errors.New("usage: goose import <path to community_karma.db>")
		}
		res, err := db.Import(ctx, args[1])
		if err != nil {
			return fmt.Errorf("import: %w", err)
		}
		log.Info("imported", "members", res.Members, "entries", res.Entries, "open_appeals", res.Appeals)
		return nil
	}

	scores := &scoring.Service{Store: db, Rules: rules, Zone: cfg.Location, Now: time.Now}
	if command == "preview" {
		if len(args) != 2 {
			return errors.New("usage: goose preview <new rules.json>")
		}
		next, err := pond.Load(args[1])
		if err != nil {
			return err
		}
		changes, err := scores.Preview(ctx, next)
		if err != nil {
			return err
		}
		for _, c := range changes {
			fmt.Printf("%s: PL.%d -> PL.%d\n", c.UserID, c.Before.Level, c.After.Level)
		}
		fmt.Printf("%d member(s) would change level\n", len(changes))
		return nil
	}
	if err := scores.CheckLedger(ctx); err != nil {
		return err
	}

	if cfg.SlackBotToken == "" || cfg.SlackAppToken == "" {
		return errors.New("SLACK_BOT_TOKEN and SLACK_APP_TOKEN are required")
	}
	api := slack.New(cfg.SlackBotToken, slack.OptionAppLevelToken(cfg.SlackAppToken))
	auth, err := api.AuthTestContext(ctx)
	if err != nil {
		return fmt.Errorf("sign in to Slack: %w", err)
	}
	chat := &slackio.Client{API: api, Log: log}
	channels := append([]string{cfg.OfficialChannel, cfg.OrganizerChannel}, cfg.ChatChannels...)
	if err := chat.Verify(ctx, channels...); err != nil {
		return err
	}

	var model voice.Provider
	if cfg.Voice.Enabled {
		if cfg.AIProvider == "openai" {
			model = voice.NewOpenAICompatible(cfg.AIKey, cfg.AIModel, cfg.AIBaseURL)
		} else {
			model = voice.NewAnthropic(cfg.AIKey, cfg.AIModel, cfg.AIBaseURL)
		}
	}
	persona, err := voice.DefaultPersona()
	if cfg.PersonaPath != "" {
		var b []byte
		b, err = os.ReadFile(cfg.PersonaPath)
		persona = string(b)
	}
	if err != nil {
		return fmt.Errorf("read persona: %w", err)
	}
	knowledge, err := voice.LoadKnowledge()
	if err != nil {
		return fmt.Errorf("load documentation: %w", err)
	}

	goose, err := bot.New(bot.Deps{
		Config: cfg, Store: db, Rules: rules, Chat: chat, Voice: model,
		Persona: persona, Knowledge: knowledge, Log: log, BotID: auth.UserID,
	})

	if err != nil {
		return err
	}

	maintenance := make(chan struct{})
	go func() {
		defer close(maintenance)
		tick := time.NewTicker(time.Hour)
		defer tick.Stop()
		for {
			goose.Maintain(ctx)
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()

	log.Info("goose is starting", "user", auth.User, "model", cfg.AIModel)
	err = slackio.Run(ctx, socketmode.New(api), goose, log)
	if ctx.Err() != nil {
		<-maintenance
	}
	return err
}
