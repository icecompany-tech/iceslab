package contract

import (
	"errors"
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func TestCoreInstallation404RequiresTypedFailureEnvelope(t *testing.T) {
	p := newTransportTestPKI(t)
	jobID := uuid.New()
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{name: "agent not found", body: `{"error":"INSTALL_NOT_FOUND"}`, want: true},
		{name: "generic not found", body: `{"error":"NOT_FOUND"}`},
		{name: "empty body", body: ``},
		{name: "extra field", body: `{"error":"INSTALL_NOT_FOUND","message":"ignored"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			address := p.serve(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(tc.body))
			})
			tr, db := p.transport(t, address)
			err := func() error {
				_, err := tr.CoreInstallation(t.Context(), db.id, jobID)
				return err
			}()
			if errors.Is(err, ErrCoreInstallationNotFound) != tc.want {
				t.Fatalf("errors.Is(ErrCoreInstallationNotFound)=%v, want %v; err=%v", errors.Is(err, ErrCoreInstallationNotFound), tc.want, err)
			}
		})
	}
}
