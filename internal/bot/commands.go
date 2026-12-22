package bot

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// A command is one row of the table below. To add a feature, add a row and a
// method; parsing, permissions and help follow from it.
type command struct {
	name    string
	aliases []string
	usage   string // arguments, as shown in help
	help    string
	admin   bool // organizers only
	// accepts decides whether the words after the name fit this command. If
	// not, the message is ordinary chat.
	accepts func(args []string) bool
	run     func(ctx context.Context, m Message, args []string) (string, error)
}

func none(args []string) bool { return len(args) == 0 }

func onOff(args []string) bool {
	return len(args) == 0 || len(args) == 1 && (args[0] == "on" || args[0] == "off")
}

func oneMention(args []string) bool { return len(args) == 1 && isMention(args[0]) }

func isMention(s string) bool {
	m := mention.FindString(s)
	return m != "" && m == s
}

func mentionThenText(args []string) bool { return len(args) >= 1 && isMention(args[0]) }

func number(s string) (int64, bool) {
	n, err := strconv.ParseInt(strings.TrimPrefix(s, "#"), 10, 64)
	return n, err == nil && n > 0
}

func idThenText(args []string) bool {
	if len(args) == 0 {
		return false
	}
	_, ok := number(args[0])
	return ok
}

// commandTable lists every command. Organizer awards come from the rules, so a
// new award needs no code.
func (b *Bot) commandTable() ([]command, error) {
	table := append(b.memberCommands(), b.organizerCommands()...)
	for _, a := range b.Rules.Awards {
		table = append(table, command{name: string(a.Name), usage: "@person [reason]", admin: true,
			help: fmt.Sprintf("+%g crumbs", a.Crumbs), accepts: mentionThenText, run: b.cmdAward(a.Name)})
	}
	seen := map[string]bool{}
	for _, c := range table {
		for _, name := range append([]string{c.name}, c.aliases...) {
			if seen[name] {
				return nil, fmt.Errorf("two commands are called %q; rename the award in the rules file", name)
			}
			seen[name] = true
		}
	}
	return table, nil
}

// parse matches text against the command table.
func (b *Bot) parse(text string) (command, []string, bool) {
	words := strings.Fields(text)
	if len(words) == 0 {
		return command{}, nil, false
	}
	name, args := strings.ToLower(words[0]), words[1:]
	for _, c := range b.commands {
		if c.name != name && !slices.Contains(c.aliases, name) {
			continue
		}
		if c.name == "quiet" || c.name == "voice" {
			for i := range args {
				args[i] = strings.ToLower(args[i])
			}
		}
		return c, args, c.accepts(args)
	}
	return command{}, nil, false
}

func (b *Bot) run(ctx context.Context, c command, m Message, args []string) {
	var reply string
	var err error
	if c.admin && !b.Config.IsOrganizer(m.User) {
		reply = "Only organizers can do that."
	} else {
		reply, err = c.run(ctx, m, args)
	}
	if err != nil {
		b.Log.Error("command failed", "command", c.name, "user", m.User, "err", err)
		reply = "That failed on my side. Nothing is confirmed; please try again or tell an organizer."
	}
	b.private(ctx, m.Channel, m.User, m.ThreadTS, reply)
}

func target(arg string) string { return mention.FindStringSubmatch(arg)[1] }

func (b *Bot) cmdHelp(_ context.Context, m Message, _ []string) (string, error) {
	var out strings.Builder
	out.WriteString("*Goose commands* (`goose <command>` or `!<command>`)")
	for _, c := range b.commands {
		if c.admin && !b.Config.IsOrganizer(m.User) {
			continue
		}
		name := c.name
		if c.usage != "" {
			name += " " + c.usage
		}
		fmt.Fprintf(&out, "\n`%s` - %s", name, c.help)
	}
	return out.String(), nil
}
