package contract

import (
	"github.com/google/uuid"
)

type portPermitQuery struct {
	Installation uuid.UUID `json:"installation"`
	Node         uuid.UUID `json:"node"`
	Generation   uuid.UUID `json:"generation"`
	Reservation  uuid.UUID `json:"reservation"`
	Scope        string    `json:"scope"`
	Intent       string    `json:"intent"`
	Nonce        uuid.UUID `json:"nonce"`
}

type portPermitReply struct {
	Permitted bool   `json:"permitted"`
	Digest    string `json:"digest"`
}

const portPermitPath = "/v1/awg/ports/check-permit"
