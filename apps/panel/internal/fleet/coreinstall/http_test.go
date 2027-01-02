package coreinstall

import (
	"encoding/json"
	"testing"
	"github.com/google/uuid"
)

func TestPublicOperationDoesNotExposeTicket(t *testing.T) {
	r := Record{Operation: Operation{ID: uuid.New().String(), Engine: "xray", Status: Queued}, Intent: json.RawMessage(`{"engine":"xray","release":"1.2.3"}`), Ticket: "secret-ticket"}
	got := publicOperation(r)
	if _, ok := got["ticket"]; ok { t.Fatal("public operation exposed installation ticket") }
	if got["release"] != "1.2.3" { t.Fatalf("intent missing from public operation: %#v", got) }
}
