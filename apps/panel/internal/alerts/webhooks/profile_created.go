package webhooks

import (
	"context"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/webhook"
	"github.com/riverqueue/river"
)

const profileCreatedEvent = "profile.created"

type profileCreatedData struct {
	ProfileID uuid.UUID `json:"profileId"`
}
type profileCreatedDelivery struct {
	profileCreatedData
	Recipient         string `json:"recipient"`
	SignatureRequired bool   `json:"signatureRequired"`
}

func (profileCreatedDelivery) Kind() string { return "profile_created_notification" }

type profileCreatedWorker struct {
	river.WorkerDefaults[profileCreatedDelivery]
	hooks *webhook.Sender
}

func (w *profileCreatedWorker) Work(ctx context.Context, j *river.Job[profileCreatedDelivery]) error {
	a := j.Args
	return sendCreated(ctx, w.hooks, a.Recipient, a.SignatureRequired, profileCreatedEvent, a.profileCreatedData)
}

type profileUpdatedDelivery profileCreatedDelivery

func (profileUpdatedDelivery) Kind() string { return "profile_updated_notification" }

type profileUpdatedWorker struct {
	river.WorkerDefaults[profileUpdatedDelivery]
	hooks *webhook.Sender
}

func (w *profileUpdatedWorker) Work(ctx context.Context, j *river.Job[profileUpdatedDelivery]) error {
	a := j.Args
	return sendCreated(ctx, w.hooks, a.Recipient, a.SignatureRequired, "profile.updated", a.profileCreatedData)
}
