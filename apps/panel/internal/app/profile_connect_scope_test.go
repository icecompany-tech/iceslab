package app

import (
	"strings"
	"testing"
)

func TestProfileConnectScopeNote(t *testing.T) {
	for _, protocol := range []string{"hysteria", "amneziawg", "mieru", "xray", "naive"} {
		for _, ok := range []bool{true, false} {
			r := ProfileConnectResult{Kind: "endpoint", Protocol: protocol, Probe: "tcp", OK: ok}
			got := profileConnectScopeNote(r)
			if got.OK != ok {
				t.Fatal("note changed the result")
			}
			if protocol == "xray" || protocol == "naive" {
				if got.Notes != nil {
					t.Fatal("unexpected UDP warning")
				}
				continue
			}
			if got.Notes == nil || !strings.Contains(*got.Notes, "UDP connectivity was not tested") {
				t.Fatalf("%s missing warning", protocol)
			}
		}
	}
}
