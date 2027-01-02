package app

import (
	"errors"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/certrotation"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func TestRotateCertificateRefusalMapping(t *testing.T) {
	checks := []struct {
		name string
		err  error
		want int
	}{
		{"missing", certrotation.ErrNotFound, 404},
		{"old agent", fleet.ErrAgentUnsupported, 409},
		{"unconfirmed", fleet.ErrAgentUnconfirmed, 502},
		{"unreachable", errors.New("connection refused"), 502},
	}
	for _, tc := range checks {
		t.Run(tc.name, func(t *testing.T) {
			answer, ok := rotateCertificateRefusal(tc.err).(*httpjson.Answer)
			if !ok || answer.Status != tc.want {
				t.Fatalf("got %#v, want status %d", answer, tc.want)
			}
		})
	}
}
