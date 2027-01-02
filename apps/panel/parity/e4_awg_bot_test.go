package parity_test

import (
	"bytes"
	"crypto/ecdh"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/awgowner"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
)

func (s ownerSimulator) approve(t *testing.T, p ownerProcess, v awgdevices.Device, action awgowner.Action) (awgowner.Result, map[string]any, time.Time) {
	t.Helper()
	account := awgowner.Account{OwnerID: v.OwnerID, TelegramID: s.telegram}
	d := awgowner.Device{ID: v.DeviceID, PublicKey: v.PublicKey, PSKSHA256: v.PSKSHA256, Revision: v.Revision}
	if action == awgowner.Reserve {
		d.Revision = 0
		cancelled, err := p.bot.Prepare(s.f.ctx, account, action, d)
		if err != nil || p.bot.Cancel(account, cancelled.CallbackData()) != nil {
			t.Fatal("cancel bot reservation")
		}
		if _, err = p.bot.Confirm(s.f.ctx, account, cancelled.CallbackData()); !errors.Is(err, awgowner.ErrApproval) {
			t.Fatal("accepted a cancelled button")
		}
		var wrote bool
		err = s.f.pool.QueryRow(s.f.ctx, `SELECT EXISTS(SELECT FROM panel.awg_devices WHERE device_id=$1)
    OR EXISTS(SELECT FROM panel.awg_owner_issues WHERE operation_id=$2)`, d.ID, cancelled.OperationID).Scan(&wrote)
		if err != nil || wrote {
			t.Fatal("cancelled device reached the store")
		}
	}
	prompt, err := p.bot.Prepare(s.f.ctx, account, action, d)
	if err != nil || prompt.Action != action || prompt.DeviceID != v.DeviceID || prompt.BindingID != s.endpoint.Target.BindingID ||
		(prompt.Generation == 3) != s.endpoint.Generation3 || prompt.OperationID == uuid.Nil {
		t.Fatal("invalid bot confirmation")
	}
	wrong := account
	wrong.TelegramID++
	if _, err := p.bot.Confirm(s.f.ctx, wrong, prompt.CallbackData()); !errors.Is(err, awgowner.ErrApproval) {
		t.Fatal("foreign Telegram click accepted")
	}
	start := time.Now()
	result, err := p.bot.Confirm(s.f.ctx, account, prompt.CallbackData())
	if err != nil || result.Action != action || result.OperationID != prompt.OperationID || result.DeviceID != v.DeviceID {
		now := time.Now()
		t.Fatalf("owner adapter action %s failed conflict=%t unavailable=%t response=%t unknown=%t approval=%t age_s=%d wall_ms=%d elapsed_ms=%d", action, errors.Is(err, awgowner.ErrConflict), errors.Is(err, awgowner.ErrUnavailable), errors.Is(err, awgowner.ErrResponse), errors.Is(err, awgowner.ErrOutcomeUnknown), errors.Is(err, awgowner.ErrApproval), now.Unix()-(prompt.ExpiresAt.Unix()-60), now.UnixMilli()-start.UnixMilli(), now.Sub(start).Milliseconds())
	}
	if _, err := p.bot.Confirm(s.f.ctx, account, prompt.CallbackData()); !errors.Is(err, awgowner.ErrApproval) {
		t.Fatal("repeated bot confirmation accepted")
	}
	// Reconstruct the request independently for the existing wire replay tests.
	body := s.request(v)
	body["operationId"] = prompt.OperationID.String()
	body["issuedAt"] = prompt.ExpiresAt.Unix() - 60
	body["bindingId"] = prompt.BindingID
	body["generation"] = prompt.Generation
	if action != awgowner.Reserve {
		body["expectedRevision"] = v.Revision
	}
	return result, body, start
}

func (s ownerSimulator) issueThroughProcess(t *testing.T, p ownerProcess, v awgdevices.Device, key *ecdh.PrivateKey, serverKey, protection string) (map[string]any, int64) {
	t.Helper()
	reserved, _, _ := s.approve(t, p, v, awgowner.Reserve)
	if reserved.Revision != v.Revision || reserved.DeliveryRevision != 0 {
		t.Fatal("reservation is not an agent receipt")
	}
	// An obsolete button must not publish a peer, even transiently.
	account := awgowner.Account{OwnerID: v.OwnerID, TelegramID: s.telegram}
	stale, err := p.bot.Prepare(s.f.ctx, account, awgowner.Issue, awgowner.Device{
		ID: v.DeviceID, PublicKey: v.PublicKey, Revision: v.Revision + 1,
	})
	if err != nil {
		t.Fatal("prepare stale issue")
	}
	before := s.receipt(t)
	_, err = p.bot.Confirm(s.f.ctx, account, stale.CallbackData())
	if !errors.Is(err, awgowner.ErrConflict) || !errors.Is(err, awgowner.ErrOutcomeUnknown) {
		t.Fatal("missing issue revision fence")
	}
	after := s.receipt(t)
	if before.revision != after.revision || before.phase != after.phase || before.digest != after.digest || !after.idle {
		t.Fatal("stale issue changed delivery")
	}
	issued, body, _ := s.approve(t, p, v, awgowner.Issue)
	if issued.Revision != v.Revision || issued.DeliveryRevision <= 0 {
		t.Fatal("missing issue receipt")
	}
	secret := base64.StdEncoding.EncodeToString(key.Bytes())
	profile, err := issued.Export(secret, "", nil)
	if err != nil || profile.Action != "import" || !bytes.HasPrefix(profile.QR, []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatal("bot local export")
	}
	for _, line := range []string{"Address = " + v.PeerIP.String() + "/32", "PrivateKey = " + secret, "PublicKey = " + serverKey, fmt.Sprintf("Endpoint = %s:51820", s.endpoint.Host), "PersistentKeepalive = 25"} {
		if !strings.Contains(profile.Config, line+"\n") {
			t.Fatal("issued config not for confirmed peer")
		}
	}
	if s.endpoint.Generation3 {
		for _, line := range []string{"MTU = 1376", "H1 = 111-121", "HeaderProtectionKey = " + protection, "RandomTrailers = on", "RekeyAfterTime = 100-140"} {
			if !strings.Contains(profile.Config, line+"\n") {
				t.Fatal("generation 3 export incomplete")
			}
		}
	} else if strings.Contains(profile.Config, "HeaderProtectionKey") {
		t.Fatal("wrong generation export")
	}
	if _, err = issued.Export(secret, "", &profile); err == nil {
		t.Fatal("repeated delivery revision exported")
	}
	return body, issued.DeliveryRevision
}
