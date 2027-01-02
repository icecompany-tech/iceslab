package app

import (
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
)

func TestAWGOwnerRequestScope(t *testing.T) {
	const id = "a92d8fa3-fe4c-4c22-ab31-960d871c4da7"
	const binding = `,"bindingId":"` + id + `"`
	endpoint := AWGOwnerEndpoint{Target: awgdevices.Target{BindingID: uuid.MustParse(id)}}
	for _, tc := range []struct {
		tail   string
		status int
	}{
		{"", 0},
		{binding + `,"generation":1`, 0},
		{binding, 400},
		{`,"generation":1`, 400},
		{binding + `,"generation":null`, 400},
		{binding + `,"generation":"1"`, 400},
		{binding + `,"generation":1,"gener\u0061tion":1`, 400},
		{binding + `,"generation":3`, 409},
		{`,"bindingId":"` + uuid.NewString() + `","generation":1`, 409},
	} {
		scoped, _, status := endpoint.scopeRequest([]byte(`{"key":42`+tc.tail+"}"), false)
		if status != tc.status || (status == 0 && string(scoped) != `{"key":42}`) || (status != 0 && scoped != nil) {
			t.Fatal("unexpected AWG target validation")
		}
	}
	for _, tail := range []string{"", `,"expectedRevision":null`, `,"expectedRevision":0`, `,"expectedRevision":"1"`, `,"expectedRevision":1,"expectedRevision":1`, `,"expectedRevision":2`} {
		raw := []byte(`{"key":42` + binding + `,"generation":1` + tail + "}")
		body, revision, status := endpoint.scopeRequest(raw, true)
		if tail == `,"expectedRevision":2` {
			if status != 0 || revision != 2 || string(body) != `{"key":42}` {
				t.Fatal("lost issue revision")
			}
		} else if status != 400 || revision != 0 || body != nil {
			t.Fatal("accepted invalid issue revision")
		}
	}
}
