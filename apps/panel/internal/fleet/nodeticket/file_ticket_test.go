package nodeticket

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

func TestFileTokenSignatureBindsNodeSettings(t *testing.T) {
	s := FileSettings{
		NodeID: uuid.New(), Name: "node-a", Address: "node-a.example",
		IntendedEngines: []string{"xray"},
		Hardening:       json.RawMessage(`{"ufwLockdown":true}`),
		CoreVersions:    json.RawMessage(`{"xray":"xray@1"}`),
		CoreRecipes:     json.RawMessage(`{}`), HeartbeatSecret: []byte("fixture-secret"),
	}
	nonce := "abcdefghijklmnopqrstuvwxyz012345"
	token := "bf_" + nonce + fileSignature(s, nonce)
	if !VerifyFile(s, token) {
		t.Fatal("valid file token was rejected")
	}
	changed := s
	changed.Address = "other.example"
	if VerifyFile(changed, token) {
		t.Fatal("file token survived an installation-setting change")
	}
	if VerifyFile(s, token[:len(token)-1]+"x") {
		t.Fatal("file token accepted a modified signature")
	}
}
