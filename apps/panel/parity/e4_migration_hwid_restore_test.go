package parity_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestE4MigrationHWIDRestorePostgres(t *testing.T) {
	if os.Getenv("ICESLAB_T27_HWID_RESTORE") != "1" {
		t.Skip("requires ICESLAB_T27_HWID_RESTORE=1")
	}
	withE4SubscriptionRuntime(t, func(f productAccessOperator) {
		t275RunMigrationHWID(t, f, true)
	})
}

type t2712HWIDCopyState struct {
	Accounts   string
	DevicesA   string
	DevicesB   string
	Assignment string
	Rights     string
}

func t2712AssertHWIDCopyPhase(t *testing.T, pool *pgxpool.Pool, userA, userB, productID, assignmentID, bindingID uuid.UUID, wantA, wantB string, expiry time.Time, xrayA, xrayB uuid.UUID) t2712HWIDCopyState {
	t.Helper()
	state := t2712HWIDCopyState{}
	if err := pool.QueryRow(t.Context(), `
		SELECT COALESCE(jsonb_agg(jsonb_build_array(u.id::text,u.status,u.enabled_protocols,u.sub_revoked_at,u.xray_uuid::text,u.expire_at,u.hwid_device_limit,u.traffic_limit_bytes,u.traffic_limit_strategy,u.source_id) ORDER BY u.id)::text,'[]')
		FROM users u WHERE u.id=ANY($1::uuid[])`, []uuid.UUID{userA, userB}).Scan(&state.Accounts); err != nil {
		t.Fatal("read T27.12 restored account state")
	}
	for _, want := range []struct {
		user uuid.UUID
		xray uuid.UUID
		hwid string
	}{
		{user: userA, xray: xrayA, hwid: wantA},
		{user: userB, xray: xrayB, hwid: wantB},
	} {
		var gotStatus string
		var gotXray uuid.UUID
		var gotExpiry time.Time
		var gotLimit int
		var exactXray, notRevoked bool
		if err := pool.QueryRow(t.Context(), `
			SELECT status,xray_uuid,expire_at,hwid_device_limit,
				enabled_protocols='["xray"]'::jsonb, sub_revoked_at IS NULL
			FROM users WHERE id=$1 AND deleted_at IS NULL`, want.user).
			Scan(&gotStatus, &gotXray, &gotExpiry, &gotLimit, &exactXray, &notRevoked); err != nil {
			t.Fatal("read T27.12 restored user")
		}
		if gotStatus != "active" || !exactXray || !notRevoked || gotXray != want.xray || !gotExpiry.Equal(expiry) || gotLimit != 1 {
			t.Fatal("restored HWID account fields changed")
		}
		var deviceID, ownerID uuid.UUID
		var gotHWID string
		if err := pool.QueryRow(t.Context(), `SELECT id,user_id,hwid FROM hwid_user_devices WHERE user_id=$1 ORDER BY id LIMIT 1`, want.user).Scan(&deviceID, &ownerID, &gotHWID); err != nil {
			t.Fatal("read T27.12 restored HWID device")
		}
		if deviceID == uuid.Nil || ownerID != want.user || gotHWID != want.hwid {
			t.Fatal("restored HWID device owner or label changed")
		}
		var count int
		if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM hwid_user_devices WHERE user_id=$1", want.user).Scan(&count); err != nil || count != 1 {
			t.Fatal("restored HWID device count changed")
		}
		var devices string
		if err := pool.QueryRow(t.Context(), `
			SELECT COALESCE(jsonb_agg(jsonb_build_array(d.id::text,d.user_id::text,d.hwid,d.first_seen_at) ORDER BY d.id)::text,'[]')
			FROM hwid_user_devices d WHERE d.user_id=$1`, want.user).Scan(&devices); err != nil {
			t.Fatal("read T27.12 restored HWID device snapshot")
		}
		if want.user == userA {
			state.DevicesA = devices
		} else {
			state.DevicesB = devices
		}
	}
	if err := pool.QueryRow(t.Context(), `
		SELECT COALESCE(jsonb_agg(jsonb_build_array(a.id::text,a.product_id::text,a.user_id::text,a.squad_id::text,a.version,a.denied,a.revoked,a.lease_id::text,a.lease_version,a.expires_at) ORDER BY a.id)::text,'[]')
		FROM panel.product_access_assignments a WHERE a.id=$1 AND a.product_id=$2`, assignmentID, productID).Scan(&state.Assignment); err != nil {
		t.Fatal("read T27.12 restored assignment")
	}
	if state.Assignment == "[]" {
		t.Fatal("restored assignment is missing")
	}
	var gotProduct, gotUser uuid.UUID
	var version, leaseVersion int64
	var denied, revoked bool
	if err := pool.QueryRow(t.Context(), `
		SELECT product_id,user_id,version,denied,revoked,lease_version
		FROM panel.product_access_assignments WHERE id=$1`, assignmentID).Scan(&gotProduct, &gotUser, &version, &denied, &revoked, &leaseVersion); err != nil {
		t.Fatal("read T27.12 assignment rights")
	}
	if gotProduct != productID || gotUser != userA || version != 1 || leaseVersion != 0 || denied || revoked {
		t.Fatal("restored assignment rights changed")
	}
	if err := pool.QueryRow(t.Context(), `
		SELECT COALESCE(jsonb_agg(jsonb_build_array(b.binding_id::text,b.product_id::text,b.node_id::text,b.profile_id::text,b.version,b.active) ORDER BY b.binding_id)::text,'[]')
		FROM panel.product_access_bindings b WHERE b.product_id=$1`, productID).Scan(&state.Rights); err != nil {
		t.Fatal("read T27.12 restored product rights")
	}
	if state.Rights == "[]" {
		t.Fatal("restored product rights are missing")
	}
	var bindingCount int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM panel.product_access_bindings WHERE product_id=$1", productID).Scan(&bindingCount); err != nil || bindingCount != 1 {
		t.Fatal("restored product binding count is not exact")
	}
	var gotBinding, gotBindingProduct, gotNode, gotProfile uuid.UUID
	var bindingVersion int64
	var bindingActive bool
	if err := pool.QueryRow(t.Context(), `
		SELECT binding_id,product_id,node_id,profile_id,version,active
		FROM panel.product_access_bindings WHERE product_id=$1`, productID).Scan(&gotBinding, &gotBindingProduct, &gotNode, &gotProfile, &bindingVersion, &bindingActive); err != nil {
		t.Fatal("read T27.12 restored product binding")
	}
	if gotBinding != bindingID || gotBindingProduct != productID || gotNode == uuid.Nil || gotProfile == uuid.Nil || bindingVersion != 1 || !bindingActive {
		t.Fatal("restored product rights are not exact")
	}
	if strings.TrimSpace(state.Accounts) == "[]" || strings.TrimSpace(state.Assignment) == "[]" {
		t.Fatal("restored HWID account snapshot is empty")
	}
	return state
}
