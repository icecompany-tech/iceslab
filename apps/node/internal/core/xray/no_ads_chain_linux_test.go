//go:build linux

package xray

import (
	"encoding/json"
	"strconv"
	"testing"
)

// Check all six panel-rendered accounts including the ungranted p1 in the
// synthetic push. The downstream listeners are Xray SOCKS witnesses,
// not the Chain engine. Source addresses distinguish authenticated users.
func handoverAccounts(t *testing.T, outbounds []json.RawMessage) ([]json.RawMessage, string) {
	t.Helper()
	var socks []json.RawMessage
	seen := map[string]bool{}
	password := ""
	for _, raw := range outbounds {
		var ob struct {
			Tag, Protocol string
			Settings      struct {
				Servers []struct {
					Address string
					Port    int
					Users   []struct{ User, Pass string }
				}
			}
		}
		if json.Unmarshal(raw, &ob) != nil {
			t.Fatal("invalid outbound")
		}
		if ob.Tag == "direct" && ob.Protocol == "freedom" {
			continue
		}
		if ob.Protocol != "socks" || len(ob.Settings.Servers) != 1 {
			t.Fatal("unexpected handover transport")
		}
		server := ob.Settings.Servers[0]
		if server.Address != "127.0.0.1" || (server.Port != 26001 && server.Port != 26002) || len(server.Users) != 1 {
			t.Fatal("unexpected handover endpoint")
		}
		account := server.Users[0]
		if account.Pass == "" || password != "" && account.Pass != password || (account.User != "p0" && account.User != "p1" && account.User != "p23") {
			t.Fatal("unexpected handover account")
		}
		password = account.Pass
		tag := "cascade-link-out-chain-d" + strconv.Itoa(server.Port-26000)
		if account.User != "p0" {
			tag += "-" + account.User
		}
		if ob.Tag != tag || seen[tag] {
			t.Fatal("wrong handover identity")
		}
		seen[tag] = true
		socks = append(socks, raw)
	}
	if len(seen) != 6 {
		t.Fatal("incomplete handover geometry")
	}
	return socks, password
}
