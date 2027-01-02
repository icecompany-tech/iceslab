package app

import (
	"strings"
	"testing"
)

func TestSharedRecoveryRequiresExactPreview(t *testing.T) {
	id := "b57fd7b0-977f-4a75-ad7d-c54f8c820b1f"
	fields := `"expectedRevision":4,"failedAddressId":"` + id + `"`
	preview := `{"action":"preview",` + fields + `}`
	commit := `{"action":"commit",` + fields + `,"digest":"` + strings.Repeat("a", 64) + `","batchSize":25}`
	for _, valid := range []string{preview, commit} {
		if _, ok := parseRecoveryChange([]byte(valid)); !ok {
			t.Fatal("valid recovery request rejected")
		}
	}
	for _, invalid := range []string{
		strings.Replace(preview, "preview", "commit", 1), strings.Replace(commit, "commit", "preview", 1),
		strings.Replace(preview, ":4", ":0", 1), strings.Replace(preview, id, "", 1),
		strings.Replace(commit, ":25", ":26", 1), strings.Replace(commit, ":25", ":0", 1),
		strings.Replace(commit, strings.Repeat("a", 64), strings.Repeat("g", 64), 1),
		strings.Replace(commit, "{", `{"action":"commit",`, 1),
		strings.Replace(preview, "{", `{"ip":"192.0.2.1",`, 1), preview + commit,
	} {
		if _, ok := parseRecoveryChange([]byte(invalid)); ok {
			t.Fatal("invalid recovery request accepted")
		}
	}
}
