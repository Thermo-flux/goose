package bot

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Thermo-flux/goose/internal/scoring"
)

// Maintain backs up and prunes the database and posts the report for the last
// completed week once. It is safe to call as often as you like.
func (b *Bot) Maintain(ctx context.Context) {
	now := b.Now()
	// Backups run even while paused: that is when something may be wrong.
	if err := b.Store.Backup(ctx, filepath.Join(filepath.Dir(b.Config.DBPath), "backups"), now, b.Config.BackupsToKeep); err != nil {
		b.Log.Error("backup failed", "err", err)
	}
	if err := b.Store.Prune(ctx, now); err != nil {
		b.Log.Error("prune failed", "err", err)
	}
	if err := b.weeklyReport(ctx); err != nil {
		b.Log.Error("weekly report failed, will retry", "err", err)
	}
}

func (b *Bot) weeklyReport(ctx context.Context) error {
	if b.flag(ctx, "paused") {
		return nil
	}
	week := b.scores.Week(b.Now().AddDate(0, 0, -7))
	done, err := b.Store.State(ctx, "last_report")
	if err != nil || done == week {
		return err
	}
	top, _, err := b.scores.Leaderboard(ctx, scoring.Query{Include: b.ranked, Score: scoring.ThisWeek(week), Limit: b.Rules.Leaderboard.ReportSize})
	if err != nil {
		return err
	}
	out := []string{fmt.Sprintf("*Pond Report %s* for <#%s>", week, b.Config.OfficialChannel)}
	for i, m := range top {
		out = append(out, fmt.Sprintf("%d. <@%s> - %.1f crumbs (PL.%d %s)", i+1, m.ID, m.Weeks[week].Crumbs, m.Level, b.Rules.Title(m.Level)))
	}
	if len(top) == 0 {
		out = append(out, "No qualifying activity.")
	}
	if err := b.Chat.Post(ctx, b.Config.OrganizerChannel, "", strings.Join(out, "\n")); err != nil {
		return err
	}
	return b.Store.SetState(ctx, "last_report", week)
}
