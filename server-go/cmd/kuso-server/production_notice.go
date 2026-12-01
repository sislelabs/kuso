package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"kuso/server/internal/db"
	"kuso/server/internal/notify"
)

const productionNoticeSetting = "access.productionRuleAnnounced"

// announceProductionRule tells admins, once per instance, which editors the
// production rule took production from.
func announceProductionRule(ctx context.Context, d *db.DB, emit func(notify.Event), logger *slog.Logger) {
	done, err := d.GetSetting(ctx, productionNoticeSetting)
	if err != nil || done != "" {
		return
	}
	open, err := d.EditorsMayEditProduction(ctx)
	var editors []db.ProductionEditor
	if err == nil && !open {
		editors, err = d.ProductionEditors(ctx)
	}
	if err != nil {
		logger.Warn("production rule notice: will try again at the next start", "err", err)
		return
	}
	if len(editors) > 0 {
		who := make([]string, len(editors))
		for i, e := range editors {
			who[i] = fmt.Sprintf("%s (%s)", e.Username, strings.Join(e.Projects, ", "))
		}
		emit(notify.ProductionRule(who))
	}
	if err := d.SetSetting(ctx, productionNoticeSetting, "true", "system"); err != nil {
		logger.Warn("production rule notice: not marked as sent", "err", err)
	}
}
