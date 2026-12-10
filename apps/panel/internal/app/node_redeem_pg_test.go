package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodeticket"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func TestNetworkBootstrapRedeemOnPostgres(t *testing.T) {
	dsn := os.Getenv("NODE_REDEEM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated migrated iceslab_node_redeem_test")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/iceslab_node_redeem_test" {
		t.Fatal("expected dedicated loopback database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("connect fixture")
	}
	defer db.Close()
	var ready bool
	if err = db.QueryRow(ctx, "SELECT current_database()='iceslab_node_redeem_test' AND NOT EXISTS(SELECT FROM nodes) AND NOT EXISTS(SELECT FROM keygen_ca)").Scan(&ready); err != nil || !ready {
		t.Fatal("expected freshly migrated fixture")
	}
	id := uuid.New()
	const origin = "https://fixture.example.test"
	_, err = db.Exec(ctx, `INSERT INTO nodes(id,name,address,protocol,intended_engines,heartbeat_secret,updated_at,core_versions) VALUES($1,'fixture','node.example.test','none','{}',decode(repeat('02',32),'hex'),now(),'{"caddy-naive":"missing"}')`, id)
	if err != nil {
		t.Fatal("seed node")
	}
	var ticket nodeticket.Ticket
	err = pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var e error
		ticket, e = nodeticket.Issue(ctx, tx, id, kernel.SystemClock{})
		return e
	})
	if err != nil {
		t.Fatal("issue fixture ticket")
	}
	if _, err = redeemNode(ctx, db, "", ticket.Token); !errors.Is(err, errBootstrapOrigin) {
		t.Fatal("accepted unconfigured origin")
	}
	payload, err := redeemNode(ctx, db, origin, ticket.Token)
	status, code, msg := bootstrapRefusal(err)
	if payload != "" || code != "CORE_VERSION_NOT_LISTED" || status != 409 || strings.Count(msg, "Put that core back on the pin") != 1 {
		t.Fatal("stale catalog must be refused with one recovery instruction")
	}
	if _, err = db.Exec(ctx, "UPDATE nodes SET core_versions='{}' WHERE id=$1", id); err != nil {
		t.Fatal("restore fixture catalog")
	}
	var statuses [2]int
	var payloads [2]string
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range statuses {
		wg.Go(func() {
			<-start
			p, e := redeemNode(ctx, db, origin, ticket.Token)
			if e != nil {
				statuses[i], _, _ = bootstrapRefusal(e)
				return
			}
			statuses[i] = 200
			payloads[i] = p
		})
	}
	close(start)
	wg.Wait()
	if !((statuses[0] == 200 && statuses[1] == 410) || (statuses[1] == 200 && statuses[0] == 410)) {
		t.Fatalf("unexpected race statuses %v", statuses)
	}
	raw, err := base64.RawURLEncoding.DecodeString(payloads[0] + payloads[1])
	if err != nil {
		t.Fatal("invalid envelope encoding")
	}
	var data struct {
		NodeID    string `json:"nodeId"`
		PanelURL  string `json:"panelUrl"`
		NodeKey   string `json:"nodeKeyPem"`
		CA        string `json:"caCertPem"`
		Pin       string `json:"panelClientFingerprint"`
		Heartbeat string `json:"heartbeatToken"`
	}
	if json.Unmarshal(raw, &data) != nil || data.NodeID != id.String() || data.PanelURL != origin || data.NodeKey == "" || data.CA == "" || len(data.Pin) != 64 || !strings.HasPrefix(data.Heartbeat, id.String()+".") {
		t.Fatal("redeemed envelope missing node-bound material")
	}
	var total, spent int
	if err = db.QueryRow(ctx, `SELECT count(*),count(consumed_at) FROM node_bootstrap_tokens WHERE node_id=$1`, id).Scan(&total, &spent); err != nil || total != 1 || spent != 1 {
		t.Fatal("unexpected ticket count after redeem")
	}
}
