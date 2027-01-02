package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPanelFeaturesOperatorDisable(t *testing.T) {
	dsn := os.Getenv("ICESLAB_FEATURES_DSN")
	if dsn == "" {
		t.Skip("requires isolated ICESLAB_FEATURES_DSN")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/iceslab_features_test" || u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("dedicated loopback fixture required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 390*time.Second)
	defer cancel()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open isolated fixture")
	}
	t.Cleanup(db.Close)
	var fresh bool
	if err := db.QueryRow(ctx, `SELECT current_database()='iceslab_features_test' AND NOT EXISTS(SELECT FROM users) AND NOT EXISTS(SELECT FROM nodes) AND NOT EXISTS(SELECT FROM panel.river_job)`).Scan(&fresh); err != nil || !fresh {
		t.Fatal("expected fresh migrated operator fixture")
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	writers, err := newUserManagementWriter(db, settings.Notifications{}, log)
	if err != nil {
		t.Fatal("initialize test writer")
	}
	// The stats poll is a barrier after an acknowledged add. No quota is set.
	startFeatureTraffic(t, ctx, db, writers, log)
	done := make(chan error, 1)
	go func() {
		// A worker starts a periodic job. Wait until the fixture has passed its
		// empty-queue guard and committed its synthetic user before starting it.
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				done <- ctx.Err()
				return
			case <-ticker.C:
				var ready bool
				if err := db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM users WHERE username LIKE 'anna-%')").Scan(&ready); err != nil {
					done <- err
					return
				}
				if ready {
					done <- membership.Run(ctx, db, log)
					return
				}
			}
		}
	}()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Error("membership worker failed")
			}
		case <-time.After(15 * time.Second):
			t.Error("membership worker did not stop")
		}
	}()
	runAgentFeature(t, filepath.Join("subscribers", "operator-disable.feature"), false, false, "оператор отключает активного пользователя")
	wait, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	for {
		var ok bool
		err := db.QueryRow(wait, `WITH receipts AS (
 SELECT j.id,j.state,j.metadata->'output'->>'action' AS action,j.metadata->'output'->>'state' AS outcome
 FROM panel.river_job j JOIN users u ON u.id::text=j.args->>'userId'
 JOIN nodes n ON n.id::text=j.args->>'nodeId'
 WHERE j.kind='membership_node' AND u.username LIKE 'anna-%' AND u.status='active' AND n.name='de-1-' || substr(u.username,6)
 )
 SELECT COALESCE(min(id) FILTER (WHERE action='add' AND outcome='acknowledged') <
 max(id) FILTER (WHERE action='remove' AND outcome='acknowledged') AND
 max(id) FILTER (WHERE action='remove' AND outcome='acknowledged') <
 max(id) FILTER (WHERE action='add' AND outcome='acknowledged') AND bool_and(state='completed'),false) FROM receipts`).Scan(&ok)
		if err != nil {
			t.Fatal("verify operator delivery receipts")
		}
		if ok {
			return
		}
		select {
		case <-wait.Done():
			t.Fatal("missing scoped add/remove/add acknowledgements")
		case <-time.After(100 * time.Millisecond):
		}
	}
}
