package awgports

import (
	"fmt"
	"github.com/google/uuid"
	"strings"
	"testing"
	"time"
)

func TestAWGPortPermitReadback(t *testing.T) {
	p := preparePortFixture(1, time.Now())
	id := uuid.New()
	base := fmt.Sprintf(`{"nftables":[{"table":{"family":"ip","name":"%s","handle":12}},{"set":{"table":"%s","handle":14,"name":"%s","type":"iface_index","flags":["timeout"]}},{"rule":{"expr":[{"counter":{"bytes":12,"packets":2}},{"drop":null}]}}]}`, dnatTable(p), dnatTable(p), permitSet(id))
	s, e := parseDNATState([]byte(base), p, id, false)
	if e != nil || s.Permitted || s.Activated || s.Identity.Gate != 14 {
		t.Fatal("prepared identity")
	}
	row := dnatIntent{Proof: p, Instance: id, Kernel: s.Identity}
	chain := fmt.Sprintf(`,{"chain":{"table":"%s","name":"activated"}}`, dnatTable(p))
	elem := `,"elem":[{"elem":{"val":6,"expires":8,"timeout":10}}]`
	live := strings.Replace(strings.TrimSuffix(base, "]}")+chain+"]}", `["timeout"]`, `["timeout"]`+elem, 1)
	pending := fmt.Sprintf(`,{"chain":{"family":"ip","table":"%s","name":"%s","handle":23}}`, dnatTable(p), submissionChain(id))
	closed := strings.TrimSuffix(base, "]}") + pending + "]}"
	exact := dnatState{Identity: s.Identity, Pending: true}
	if got, err := parseDNATState([]byte(closed), p, id, true); err != nil || got != exact || permitMatches([]byte(closed), row) {
		t.Fatal("pending submission must be closed")
	}
	for _, bad := range []string{
		strings.Replace(closed, pending, pending+pending, 1),
		strings.Replace(closed, pending, pending+chain, 1),
		strings.Replace(closed, submissionChain(id), submissionChain(uuid.New()), 1),
		strings.Replace(closed, `"handle":23`, `"handle":23,"hook":"input"`, 1),
		strings.Replace(closed, `["timeout"]`, `["timeout"]`+elem, 1),
		strings.Replace(live, chain, pending+chain, 1),
	} {
		if got, err := parseDNATState([]byte(bad), p, id, true); err == nil && got == exact || permitMatches([]byte(bad), row) {
			t.Fatal("ambiguous submission state")
		}
	}
	if !permitMatches([]byte(strings.Replace(live, `"bytes":12`, `"bytes":100`, 1)), row) {
		t.Fatal("counter drift")
	}
	for _, bad := range []string{base, live + "{}", strings.Replace(live, chain, "", 1), strings.Replace(live, elem, "", 1),
		strings.Replace(live, "activated", fmt.Sprintf("withdrawn_%x", id[:]), 1),
		strings.Replace(live, `"handle":14`, `"handle":11`, 1), strings.Replace(live, `"val":6`, `"val":5`, 1),
		strings.Replace(live, `"expires":8`, `"expires":0`, 1), strings.Replace(live, `"expires":8`, `"expires":11`, 1),
		strings.Replace(live, `"drop"`, `"accept"`, 1), strings.Replace(live, `"expires":8,"timeout":10`, `"expires":60,"timeout":60`, 1)} {
		if bad == live || permitMatches([]byte(bad), row) {
			t.Fatal("unverified permit")
		}
	}
}
