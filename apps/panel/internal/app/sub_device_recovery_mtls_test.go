package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/mtls"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

type recoveringDeviceAuthority struct {
	userID     uuid.UUID
	tokenHash  string
	family     string
	knownHWID  string
	calls      atomic.Int32
	registered atomic.Bool
}

func (a *recoveringDeviceAuthority) Authorize(_ context.Context, id uuid.UUID, hash, device, family string, _ int) (contract.HWIDCheck, error) {
	if id != a.userID || hash != a.tokenHash || family != a.family {
		return contract.HWIDCheck{}, users.ErrHWIDUnauthorized
	}
	if a.calls.Add(1) == 1 {
		return contract.HWIDCheck{}, errors.New("temporary authority outage")
	}
	limit := int32(1)
	if device == a.knownHWID {
		a.registered.Store(true)
		return contract.HWIDCheck{Status: "allowed", Active: 1, Limit: &limit}, nil
	}
	if !a.registered.Load() {
		return contract.HWIDCheck{}, errors.New("device state unavailable")
	}
	return contract.HWIDCheck{Status: "denied", Active: 1, Limit: &limit}, nil
}

func TestDeviceAuthority503RecoveryKeepsKnownDeviceAndDeniesNewHWID(t *testing.T) {
	serverCfg, clientCfg := deviceTestCredentials(t)
	p := devicePayload{UserID: uuid.New(), TokenHash: strings.Repeat("a", 64), HWID: "known-device", Family: "recovery-test"}
	authority := &recoveringDeviceAuthority{userID: p.UserID, tokenHash: p.TokenHash, family: p.Family, knownHWID: p.HWID}
	mux := http.NewServeMux()
	mux.Handle(devicePath, deviceHandler(authority, 5))
	srv := httptest.NewUnstartedServer(mux)
	var err error
	srv.TLS, err = mtls.Server(serverCfg.CertFile, serverCfg.KeyFile, serverCfg.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	client, err := subClient(clientCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	endpoint := srv.URL + devicePath

	if _, err := askDevice(t.Context(), client, endpoint, p); !errors.Is(err, errDeviceOffline) || authority.registered.Load() {
		t.Fatal("temporary 503 was not treated as offline without changing device state")
	}
	for range 2 {
		got, err := askDevice(t.Context(), client, endpoint, p)
		if err != nil || got.Status != "allowed" || got.Active != 1 || got.Limit == nil || *got.Limit != 1 {
			t.Fatalf("known device was not retained after recovery: status=%s active=%d err=%v", got.Status, got.Active, err)
		}
	}
	unknown := p
	unknown.HWID = "new-device"
	got, err := askDevice(t.Context(), client, endpoint, unknown)
	if err != nil || got.Status != "denied" || got.Active != 1 || got.Limit == nil || *got.Limit != 1 {
		t.Fatalf("unknown device was not safely denied at the limit: status=%s active=%d err=%v", got.Status, got.Active, err)
	}
	if got := authority.calls.Load(); got != 4 {
		t.Fatalf("authority calls=%d, want 4", got)
	}
}
