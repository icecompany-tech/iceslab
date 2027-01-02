package mirror_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func TestPublishedJSONFollowsGrantDescriptionAndRevocation(t *testing.T) {
	s := clientFilesFixture()
	s.DirectSettings.Full.JSONCatalog = true
	n := int64(37)
	s.Users[0].TrafficUsedBytes = &n
	h := &s.DirectHosts[0]
	h.Full.PublicJSON = json.RawMessage(`{"alpn":[],"disableForFormats":[],"allowInsecure":false,"securityLayer":"none","engine":"xray"}`)
	h.Full.ServerDescription = "public label"
	m := mirror.New(kernel.FixedClock(at))
	installConfigSnapshot(t, m, s)
	fetch := func(agent string) (string, error) {
		return m.RequestBody(testToken, mirror.ClientRequest{Format: "json", UserAgent: agent})
	}
	plain, err := fetch("")
	if err != nil || strings.Contains(plain, "serverDescription") || !strings.Contains(plain, `"trafficUsedBytes":37`) || !strings.Contains(plain, `"hostId":"h"`) {
		t.Fatal("ordinary JSON missing endpoint or description policy")
	}
	described, err := fetch("Happ/1")
	if err != nil || !strings.Contains(described, `"serverDescription":"public label"`) || strings.Contains(described, "description=") {
		t.Fatal("description changed the share URI")
	}
	blocked := []string{"json"}
	h.Full.ClientFormatBlocks = &blocked
	installConfigSnapshot(t, m, s)
	if body, err := fetch(""); err != nil || !strings.HasSuffix(body, `"endpoints":[]}`) {
		t.Fatal("disabled format leaked a host")
	}
	blocked = []string{}
	s.Users[0].SquadIDs = nil
	installConfigSnapshot(t, m, s)
	if body, err := fetch(""); err != nil || !strings.HasSuffix(body, `"endpoints":[]}`) {
		t.Fatal("revoked squad leaked a host")
	}
	s.Users[0].RevokedAt = &at
	installConfigSnapshot(t, m, s)
	var refusal *kernel.Refusal
	if body, err := fetch(""); body != "" || !errors.As(err, &refusal) || refusal.Fields["reason"] != "REVOKED" {
		t.Fatal("revoked subscription received a document")
	}
}
