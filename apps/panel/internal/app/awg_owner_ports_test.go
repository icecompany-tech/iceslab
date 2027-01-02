package app

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestAWGOwnerRouterRequest(t *testing.T) {
	now := time.Unix(1000, 500000000)
	for _, issued := range []int64{0, 940, 1001, 1<<63 - 1} {
		if _, ok := routerApprovalDeadline(issued, now); ok {
			t.Fatal("invalid approval time")
		}
	}
	if end, ok := routerApprovalDeadline(941, now); !ok || !end.Equal(time.Unix(1001, 0)) {
		t.Fatal("approval outlives final read")
	}
	if end, ok := routerApprovalDeadline(999, now); !ok || !end.Equal(now.Add(3*time.Second)) {
		t.Fatal("request budget")
	}
	e := AWGOwnerEndpoint{ProfileID: uuid.New()}
	e.Target.BindingID = uuid.New()
	body := map[string]any{"operationId": uuid.New(), "issuedAt": 1, "ownerId": uuid.New(), "telegramId": 1, "ownerVersion": 1, "deviceId": uuid.New(), "publicKey": strings.Repeat("A", 44), "expectedRevision": 2, "deliveryRevision": 3, "generation": 1, "bindingId": e.Target.BindingID}
	raw, _ := json.Marshal(body)
	if issue, delivery, status := e.parseRouterRequest(raw); status != 0 || issue.ExpectedRevision != 2 || delivery != 3 || issue.DeviceID != body["deviceId"] {
		t.Fatal("valid request")
	}
	refuse := func(data []byte, status int) {
		t.Helper()
		if issue, d, got := e.parseRouterRequest(data); got != status || d != 0 || issue.DeviceID != uuid.Nil {
			t.Fatalf("status %d expected %d", got, status)
		}
	}
	for k := range body {
		q := maps.Clone(body)
		delete(q, k)
		data, _ := json.Marshal(q)
		refuse(data, 400)
	}
	for key, bad := range map[string]any{"generation": 3, "bindingId": uuid.New(), "deliveryRevision": nil, "expectedRevision": -1, "target": "127.0.0.1", "pskSha256": "bad"} {
		q := maps.Clone(body)
		q[key] = bad
		data, _ := json.Marshal(q)
		status := 400
		if key == "generation" || key == "bindingId" {
			status = 409
		}
		refuse(data, status)
	}
	refuse([]byte(string(raw[:len(raw)-1])+",\"generation\":1}"), 400)
	refuse(append(raw, '{', '}'), 400)
}
