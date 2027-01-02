package app

import (
	"github.com/google/uuid"
	"strings"
	"testing"
)

func TestAWGPortInput(t *testing.T) {
	device, id := uuid.NewString(), uuid.NewString()
	const valid = `{"action":"reserve","expectedVersion":0,"grantVersion":1,"deviceRevision":1,"deliveryRevision":2,"routeAttemptId":"195e80a5-9c9a-4613-96ca-9537f7f62c78","routeRevision":1,"transport":"tcp","firstPort":1,"lastPort":65535,"peerFirst":1}`
	const revoke = `{"action":"revoke","expectedVersion":1}`
	parse := func(body string) bool {
		_, _, ok := parseAWGPort(&awgPortInput{ID: device, ReservationID: id, RawBody: []byte(body)})
		return ok
	}
	if !parse(valid) || !parse(revoke) {
		t.Fatal("valid request refused")
	}
	for _, v := range []string{
		valid + "{}", revoke + "null", strings.Replace(revoke, "1", "0", 1), strings.Replace(valid, "65535", "65536", 1), strings.Replace(valid, "tcp", "TCP", 1),
		strings.Replace(valid, "195e", "195E", 1), strings.Replace(valid, `"peerFirst":1`, `"peerFirst":2`, 1),
		strings.Replace(valid, `"grantVersion":1`, `"grantVersion":9007199254740992`, 1),
		strings.Replace(valid, `"expectedVersion":0`, `"expectedVersion":null`, 1),
		strings.Replace(valid, `"transport"`, `"Transport"`, 1),
		strings.Replace(revoke, "{", `{"action":"revoke",`, 1),
		strings.Replace(revoke, "{", `{"peerIp":"10.0.0.1",`, 1),
	} {
		if parse(v) {
			t.Fatal("invalid request accepted")
		}
	}
}
