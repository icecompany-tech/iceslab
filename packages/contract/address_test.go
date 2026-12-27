package contract

import "testing"

func TestAddressSnapshotJSON(t *testing.T) {
	roundTrip[AddressSnapshot](t, `{
  "schema":1,"nodeId":"93171079-cc3b-40aa-bdde-50b674ba4d3f",
  "generation":"5042c72e-cce1-4ada-97ad-887469dbe0ab","revision":"9007199254740993",
  "observedAt":"2026-12-26T06:45:00Z",
  "addresses":[{"id":"c8b9513d-4201-46ce-97dc-275920d52ad2","interface":"ens3",
   "localIp":"10.1.2.3","prefixLength":24,"kind":"host","up":true,
   "observations":[{"observer":"first","status":"ok","publicIp":"1.1.1.1"},
    {"observer":"second","status":"unavailable","publicIp":""}]}],
  "routes":[{"interface":"ens3","destination":"0.0.0.0/0","gateway":"10.1.2.1","table":"main"}]
 }`)
}

func TestAssessAddressSources(t *testing.T) {
	a := AddressObservation{LocalIP: "10.1.2.3", Up: true, Kind: "host", Observations: []AddressProbe{
		{Observer: "first", Status: "ok", PublicIP: "1.1.1.1"},
		{Observer: "second", Status: "ok", PublicIP: "1.1.1.1"},
	}}
	check := func(state, expected, public string) {
		t.Helper()
		got := AssessAddress(a, expected)
		if got.State != state || got.PublicIP != public || got.Reason == "" {
			t.Fatalf("got %+v, want %s %s", got, state, public)
		}
	}
	check("confirmed", "", "1.1.1.1")
	check("confirmed", "1.1.1.1", "1.1.1.1")
	check("conflict", "8.8.8.8", "1.1.1.1")
	a.Observations[1].PublicIP = "8.8.8.8"
	check("conflict", "", "")
	a.Observations[1].PublicIP = "1.1.1.1"
	for _, id := range []string{"first", "FIRST", "", "https://observer.invalid/"} {
		a.Observations[1].Observer = id
		check("unverified", "", "")
	}
	a.Observations[1].Observer = "second"
	a.Up = false
	check("unverified", "", "")
	a.Up = true
	for _, kind := range []string{"internal", "tunnel", "container", "unknown", ""} {
		a.Kind = kind
		check("excluded", "", "")
	}
	a.Kind = "host"
	for _, local := range []string{"127.0.0.1", "0.0.0.0", "169.254.0.1", "fe80::1", "::1", "ff02::1"} {
		a.LocalIP = local
		check("excluded", "", "")
	}
	a.LocalIP = "fd00::1"
	for i := range a.Observations {
		a.Observations[i].PublicIP = "2606:4700:4700::1111"
	}
	check("confirmed", "", "2606:4700:4700::1111")
	for _, invalid := range []string{"", "bad", "10.0.0.1", "0.1.2.3", "100.65.0.1", "127.0.0.1", "169.254.0.1", "192.0.2.2", "198.51.100.8", "203.0.113.8", "198.19.0.1", "224.0.0.2", "240.0.0.1", "2001:db8::1", "2001:2::1", "3fff:ff::1", "2002::1", "::ffff:1.1.1.1", "fd00::1"} {
		for i := range a.Observations {
			a.Observations[i].PublicIP = invalid
		}
		check("unverified", "", "")
	}
	a.Observations[0].PublicIP = "2606:4700:4700::1111"
	a.Observations[1] = AddressProbe{Observer: "second", Status: "unavailable"}
	check("unverified", "", "")
	a.Observations = a.Observations[:1]
	check("unverified", "", "")
	a.Observations = nil
	check("unverified", "", "")
}
