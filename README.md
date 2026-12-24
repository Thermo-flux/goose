# Goose Lee

A Slack bot that tracks community activity, keeps a leaderboard and chats when called. Goose is funny company, not tech support: it speaks fluent English with a second-language speaker's slips, does not answer questions about code or the LOADOUT program, and points people to `#loadout-help`. Its character is `internal/voice/assets/persona.md`. Written in Go, stored in SQLite.

## Set up

1. Create or update the Slack app from `slack_manifest.json`, then **reinstall** it.
2. Invite Goose to the official channel, the chat channels and a private organizer channel.
3. In `config.json`, set `organizer_channel_id` and `organizer_user_ids`. Goose will not start without them.
4. Copy `.env.example` to `.env` and fill in the tokens and model key.
5. Check the configuration, then run:

```sh
go build -o goose ./cmd/goose
./goose check
./goose
```

Or `docker compose up -d --build`. For systemd, put the binary, `config.json`, `rules.json`, `.env` and an empty `data/` folder in `/opt/goose` and use `deploy/goose.service`.

## Moving from the Python bot

Stop the Python bot first, then import once into an empty database:

```sh
./goose import /path/to/community_karma.db
```

The old file is only read. Members, the ledger, open appeals and the pause, freeze and voice switches carry over. Keep the old file until you are satisfied.

## Changing how scoring works

Everything is in `rules.json`: levels and titles, point values, the award gate, message limits, which emoji count, and leaderboard sizes. Restart to apply.

Scores are recalculated from the ledger, so **a change applies to past activity too** and can move members down as well as up. Look before applying:

```sh
./goose preview new-rules.json
```

A new entry under `awards` becomes an organizer command by itself (`goose <name> @person`). Removing an award that is in use stops the bot from starting, instead of silently dropping those crumbs. Run `go test ./...` after editing: it checks the shipped rules.

## Trying it without Slack

`go run ./cmd/goosesim` runs the real bot against a pretend Slack on `127.0.0.1:8787`; the requests are listed at the top of `cmd/goosesim/main.go`. Member names are made up and `boss` is the organizer. With `AI_API_KEY` set it calls the real model.

## Emotes

`internal/voice/assets/emotes.md` lists the workspace emotes Goose may use, what each looks like and when to use it. Only names listed there are posted, at most one per reply, and not in two replies in a row in a channel. `reactions.emote_for` in `config.json` picks the automatic reaction for each trigger word.

## Layout

| Path | Holds |
|---|---|
| `internal/pond` | Rules and scoring arithmetic. No storage, no Slack. |
| `internal/scoring` | Awarding, standings, leaderboards. |
| `internal/store` | All SQL and migrations. |
| `internal/bot` | Behaviour. `commands.go` is the command table. |
| `internal/voice` | Model providers, persona, reply filter. |
| `internal/safety` | Distress detection and credential redaction. |
| `internal/slackio` | The only code that knows the Slack library. |

To add a command, add a row in `commands_member.go` or `commands_organizer.go` and write its method. To change the schema, append a migration; never edit an old one. The persona is `internal/voice/assets/persona.md` and is built into the binary.

## Behaviour that differs from the Python bot

**Commands and privacy**
- A command must match exactly. `goose help me pick a track` is chat.
- Cards are private. Only organizers can look up someone else. Slash commands are gone.
- Targets are @mentions only. Nicknames and partial names are not accepted.
- `goose leaderboard` (or `goose top`) replaces `results`. The public board lists only members who said `goose show`.
- Command answers are private and appear where you typed.

**Scoring**
- Thanks come from the people in `thanker_user_ids` with `goose thank @person` (as often as they like); they are left off the leaderboards. Emoji thanks are off unless listed in `rules.json`.
- One thanks per person per message. Removing a reaction or deleting a message takes the points back.
- A revoked thanks cannot be restored by reacting again.
- Awards go only to members who joined, never to yourself.
- Weeks and days follow the `timezone` setting.

**Safety**
- Alerts name the member and link the message. Goose says organizers were told only if they were.
- Distress replies still work while paused.
- The keyword list is narrower, to cut false alarms. It will miss things; it is not a safety system on its own.
- `distress.scope: "all"` also checks messages not addressed to Goose. The text stays on your server.

**Chat**
- The model sees who said what.
- Blocked words withhold the reply. Only links under `allowed_link_prefixes` are posted.
- No "writing a reply" placeholder. The default limit is 30 replies per member per hour.

**Removed**
- LOADOUT documentation lookup and answers.
- Roasts, which contradicted the persona's own rule against teasing.
- Seasons (`season`, `set-end`), which only displayed a date.
- The old XP system.

**Other**
- The weekly report covers the week that ended, and retries if posting fails.
- A backup is taken daily into `data/backups` (14 kept), even while paused. It is on the same disk, so copy it elsewhere too.
