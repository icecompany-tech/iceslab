package app

import (
	"github.com/google/uuid"
	"testing"
)

func TestPersonalChangeStrictInput(t *testing.T) {
	id, lease := uuid.NewString(), uuid.NewString()
	attach := `{"expectedVersion":3,"action":"attach","leaseId":"` + lease + `","leaseVersion":7}`
	revoke := `{"action":"revoke","expectedVersion":4}`
	parse := func(body string) (productAccessChange, bool) {
		return parsePersonalChange(&productAccessInput{ID: id, RawBody: []byte(body)})
	}
	if c, ok := parse(attach); !ok || c.personal.revoke || c.id.String() != id || c.expected != 3 || c.personal.leaseID.String() != lease || c.personal.leaseVersion != 7 {
		t.Fatal("invalid attachment decision")
	}
	if c, ok := parse(revoke); !ok || !c.personal.revoke || c.expected != 4 || c.personal.leaseID != uuid.Nil {
		t.Fatal("invalid revocation decision")
	}
	for i, body := range []string{
		`{"expectedVersion":0,"action":"revoke"}`,
		`{"expectedVersion":3,"action":"revoke","action":"revoke"}`,
		`{"expectedVersion":3,"action":"attach","leaseId":"` + lease + `","leaseVersion":0}`,
		`{"expectedVersion":3,"action":"attach","leaseId":"` + uuid.Nil.String() + `","leaseVersion":1}`,
		`{"expectedVersion":3,"action":"revoke","userId":"` + id + `"}`,
		`{"expectedVersion":3,"action":"attach","localIp":"127.0.0.1"}`,
		`{"expectedVersion":3,"action":"revoke","leaseId":"` + lease + `"}`,
		`{"expectedVersion":3,"action":"allow"}`,
		`{"expectedVersion":3,"Action":"revoke"}`,
		`{"expectedVersion":9223372036854775807,"action":"revoke"}`,
		attach + revoke,
	} {
		if _, ok := parse(body); ok {
			t.Errorf("accepted invalid payload %d", i)
		}
	}
}
