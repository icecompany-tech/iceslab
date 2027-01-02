package hostcreate

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate/sqlcgen"
)

func TestXHTTPHostRefusesInvalidProfile(t *testing.T) {
	cfg := sqlcgen.HostProfileRow{Protocol: "xray", Config: []byte(`{"network":"xhttp","tcpKeepAliveInterval":1}`)}
	var refused *Refusal
	if err := CatalogGates("fixture", uuid.Nil, cfg, nil); !errors.As(err, &refused) || refused.Status != 400 {
		t.Fatal("invalid host configuration accepted")
	}
	cfg.Config = []byte(`{"network":"raw","tcpKeepAliveInterval":1}`)
	if err := CatalogGates("fixture", uuid.Nil, cfg, nil); err != nil {
		t.Fatal(err)
	}
}
