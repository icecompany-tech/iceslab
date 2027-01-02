package app

import "testing"

func TestParseWarpRegistration(t *testing.T) {
	got, err := parseWarpRegistration([]byte(`{"id":"device","token":"token","config":{"client_id":"AQIDBA==","interface":{"addresses":{"v4":"172.16.0.2","v6":"2001:db8::2"}},"peers":[{"public_key":"peer","endpoint":{"host":"engage.cloudflareclient.com:2408"}}]},"account":{"license":"free"}}`), "private")
	if err != nil {
		t.Fatal(err)
	}
	if got.SecretKey != "private" || got.DeviceID != "device" || got.PublicKey != "peer" || got.Endpoint != "engage.cloudflareclient.com:2408" {
		t.Fatalf("unexpected credentials: %+v", got)
	}
	if len(got.Address) != 2 || got.Reserved[0] != 1 || got.Reserved[2] != 3 {
		t.Fatalf("unexpected derived fields: %+v", got)
	}
	if _, err := parseWarpRegistration([]byte(`{"config":{}}`), "private"); err == nil {
		t.Fatal("accepted incomplete registration")
	}
}
