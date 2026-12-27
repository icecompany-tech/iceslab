package app

import (
	"errors"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/ipchecks"
)

func TestIPCheckStrictInput(t *testing.T) {
	const raw = `{"generation":"123","revision":"2","expectationVersion":"0","expectedVersion":0,"timeoutMs":1000,"ttlSeconds":60}`
	country := strings.TrimSuffix(raw, "}") + `,"country":"CH"}`
	for _, check := range []string{"e4.nat_ip.v1", "e4.gemini.v1"} {
		if _, ok := parseIPCheck(check, []byte(raw)); !ok {
			t.Fatal("rejected template")
		}
		if _, ok := parseIPCheck(check, []byte(country)); ok {
			t.Fatal("accepted irrelevant country")
		}
	}
	for _, bad := range []string{
		raw, country + country, strings.Replace(country, "CH", "Ch", 1), strings.Replace(country, "CH", "ABC", 1),
		strings.Replace(country, "1000", "999", 1), strings.Replace(country, "1000", "30001", 1),
		strings.Replace(country, "60", "86401", 1), strings.Replace(country, "60", "59", 1),
		strings.Replace(country, "Version\":0", "Version\":null", 1), strings.Replace(country, "Version\":0", "Version\":9007199254740991", 1),
		strings.Replace(country, `"country"`, `"Country"`, 1),
		strings.Replace(country, "{", `{"generation":"123",`, 1),
		strings.Replace(country, "{", `{"sourceIp":"10.0.0.1",`, 1),
		strings.Replace(country, "{", `{"script":"x",`, 1),
	} {
		if _, ok := parseIPCheck("e4.country.v1", []byte(bad)); ok {
			t.Fatalf("accepted invalid synthetic body %s", bad)
		}
	}
	c, ok := parseIPCheck("e4.country.v1", []byte(country))
	if !ok {
		t.Fatal("rejected country")
	}
	target := IPCheckTarget{Node: "node-a", Address: "slot-a", Check: "e4.country.v1"}
	inv := addressinventory.Inventory{NodeID: target.Node, Status: "ready", Generation: "123", Revision: "2", ExpectationVersion: "0", Addresses: []addressinventory.Address{
		{ID: target.Address, Up: true, State: "confirmed", LocalIP: "10.0.0.3", PublicIP: "1.1.1.1"},
	}}
	def, err := target.definition(inv, c)
	if err != nil || def.Version != 1 || def.ExpectedPublicIP != "1.1.1.1" || def.SourceIP != "10.0.0.3" || len(def.Params) != 1 || def.Params[0].String != "CH" {
		t.Fatal("incorrect inventory projection")
	}
	for _, edit := range []func(*addressinventory.Inventory){
		func(i *addressinventory.Inventory) { i.Status = "stale" },
		func(i *addressinventory.Inventory) { i.Generation = "124" },
		func(i *addressinventory.Inventory) { i.Revision = "3" },
		func(i *addressinventory.Inventory) { i.ExpectationVersion = "1" },
		func(i *addressinventory.Inventory) { i.NodeID = "node-b" },
		func(i *addressinventory.Inventory) { i.Addresses[0].State = "unverified" },
		func(i *addressinventory.Inventory) { i.Addresses[0].Up = false },
	} {
		copyInv := inv
		copyInv.Addresses = []addressinventory.Address{inv.Addresses[0]}
		edit(&copyInv)
		if _, err := target.definition(copyInv, c); !errors.Is(err, ipchecks.ErrVersionConflict) {
			t.Fatal("unconfirmed snapshot accepted")
		}
	}
}
