package webhooks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/telegram"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/webhook"
)

type Queue struct {
	client            *river.Client[pgx.Tx]
	hooks             []string
	signatureRequired bool
	chatID            string
	telegram          *telegram.Sender
}

func NewQueue(pool *pgxpool.Pool, cfg settings.Notifications, logger *slog.Logger) (*Queue, error) {
	hooks := make([]string, 0, len(cfg.WebhookURLs))
	for _, raw := range cfg.WebhookURLs {
		hooks = append(hooks, webhook.DestinationID(raw))
	}
	q := &Queue{hooks: hooks, chatID: telegramID(cfg), telegram: telegram.New(cfg.TelegramToken, cfg.TelegramChat, logger), signatureRequired: cfg.WebhookSecret != ""}
	if len(hooks) == 0 && q.chatID == "" {
		return q, nil
	}
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Schema: "panel", Logger: logger})
	if err != nil {
		return nil, fmt.Errorf("initialize notification queue: %w", err)
	}
	q.client = client
	return q, nil
}

type UserUpdate struct {
	Lifecycle                 string
	Username                  string
	UserID                    uuid.UUID
	Changes                   []string
	From, To                  string
	TrafficResetPreviousBytes *int64
}

// EnqueueUserUpdate runs in the edit transaction. No receivers or an empty
// edit needs no queue write. Network failures belong entirely to the worker.
func (q *Queue) EnqueueUserUpdate(ctx context.Context, tx pgx.Tx, update UserUpdate) error {
	var jobs []river.InsertManyParams
	opts := river.InsertOpts{Queue: queueName}
	addHooks := func(event userDelivery) {
		event.SignatureRequired = &q.signatureRequired
		for _, id := range q.hooks {
			event.Recipient = id
			jobs = append(jobs, river.InsertManyParams{Args: event, InsertOpts: &opts})
		}
	}
	switch update.Lifecycle {
	case created:
		addHooks(userDelivery{Event: created, UserID: update.UserID, Username: update.Username})
	case deleted:
		addHooks(userDelivery{Event: deleted, UserID: update.UserID})
	case "":
	default:
		return errors.New("unknown subscriber event")
	}
	if update.TrafficResetPreviousBytes != nil {
		addHooks(userDelivery{Event: trafficReset, UserID: update.UserID, PreviousUsedBytes: update.TrafficResetPreviousBytes})
	}
	if len(update.Changes) > 0 {
		addHooks(userDelivery{Event: updated, UserID: update.UserID, Changes: update.Changes})
	}
	if update.From != update.To && update.To != "" {
		e := userDelivery{Event: statusChanged, UserID: update.UserID, From: update.From, To: update.To}
		addHooks(e)
		if q.chatID != "" && (e.To == "limited" || e.To == "expired") {
			e.Recipient = q.chatID
			jobs = append(jobs, river.InsertManyParams{Args: e, InsertOpts: &opts})
		}
	}
	if len(jobs) == 0 {
		return nil
	}
	if _, err := q.client.InsertManyTx(ctx, tx, jobs); err != nil {
		return fmt.Errorf("enqueue user notifications: %w", err)
	}
	return nil
}

func workerClient(pool *pgxpool.Pool, logger *slog.Logger, w *deliveryWorker) (*river.Client[pgx.Tx], error) {
	workers := river.NewWorkers()
	river.AddWorker(workers, w)
	river.AddWorker(workers, &nodeCreatedWorker{hooks: w.hooks})
	river.AddWorker(workers, &nodeDeletedWorker{hooks: w.hooks})
	river.AddWorker(workers, &nodeStatusWorker{hooks: w.hooks, chat: w.chat, chatID: w.chatID})
	river.AddWorker(workers, &nearLimitsWorker{pool: pool, chat: w.chat, chatID: w.chatID})
	river.AddWorker(workers, &profileCreatedWorker{hooks: w.hooks})
	river.AddWorker(workers, &profileUpdatedWorker{hooks: w.hooks})
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Schema: "panel", Logger: logger, Workers: workers, Queues: map[string]river.QueueConfig{queueName: {MaxWorkers: 4}},
	})
	if err != nil {
		return nil, fmt.Errorf("initialize notification worker: %w", err)
	}
	return client, nil
}

func Run(ctx context.Context, pool *pgxpool.Pool, cfg settings.Notifications, logger *slog.Logger) error {
	w := &deliveryWorker{hooks: webhook.New(cfg.WebhookURLs, cfg.WebhookSecret), chatID: telegramID(cfg), chat: telegram.New(cfg.TelegramToken, cfg.TelegramChat, logger)}
	client, err := workerClient(pool, logger, w)
	if err != nil {
		return err
	}
	if err := client.Start(ctx); err != nil {
		return fmt.Errorf("start notification worker: %w", err)
	}
	<-ctx.Done()
	stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.StopAndCancel(stop); err != nil {
		return fmt.Errorf("stop notification worker: %w", err)
	}
	return nil
}

// EnqueueNodeCreated writes a separate notification for each configured webhook
// in the node creation transaction. Node creation has no Telegram notification.
func (q *Queue) EnqueueNodeCreated(ctx context.Context, tx pgx.Tx, nodeID uuid.UUID, nodeName string) error {
	return q.enqueueHooks(ctx, tx, func(id string) river.JobArgs {
		return nodeCreatedDelivery{nodeCreatedData: nodeCreatedData{NodeID: nodeID, NodeName: nodeName}, Recipient: id, SignatureRequired: q.signatureRequired}
	})
}

func (q *Queue) EnqueueNodeDeleted(ctx context.Context, tx pgx.Tx, nodeID uuid.UUID) error {
	return q.enqueueHooks(ctx, tx, func(id string) river.JobArgs {
		return nodeDeletedDelivery{nodeDeletedData: nodeDeletedData{NodeID: nodeID}, Recipient: id, SignatureRequired: q.signatureRequired}
	})
}

// EnqueueNodeStatusChanged writes only the transition and no health payload.
func (q *Queue) EnqueueNodeStatusChanged(ctx context.Context, tx pgx.Tx, nodeID uuid.UUID, from, to string) error {
	if from == to || len(q.hooks) == 0 {
		if from == to || q.chatID == "" || from == "unknown" {
			return nil
		}
	}
	if err := q.enqueueHooks(ctx, tx, func(id string) river.JobArgs {
		return nodeStatusDelivery{nodeStatusData: nodeStatusData{NodeID: nodeID, From: from, To: to}, Recipient: id, SignatureRequired: q.signatureRequired}
	}); err != nil {
		return err
	}
	if q.chatID != "" {
		_, err := q.client.InsertTx(ctx, tx, nodeStatusDelivery{nodeStatusData: nodeStatusData{NodeID: nodeID, From: from, To: to}, Recipient: q.chatID, Telegram: true}, &river.InsertOpts{Queue: queueName})
		if err != nil {
			return fmt.Errorf("enqueue node telegram notification: %w", err)
		}
	}
	return nil
}

// EnqueueNodeRestartAlert persists the Telegram recipient with the job.
func (q *Queue) EnqueueNodeRestartAlert(ctx context.Context, tx pgx.Tx, nodeID uuid.UUID, core string, total int64) error {
	if q.chatID == "" {
		return nil
	}
	_, err := q.client.InsertTx(ctx, tx, nodeStatusDelivery{nodeStatusData: nodeStatusData{NodeID: nodeID, From: core, To: fmt.Sprintf("restarts=%d", total)}, Recipient: q.chatID, Telegram: true}, &river.InsertOpts{Queue: queueName})
	if err != nil {
		return fmt.Errorf("enqueue node restart notification: %w", err)
	}
	return nil
}

// EnqueueProfileCreated only accepts the ID that the Fastify event exposes.
func (q *Queue) EnqueueProfileCreated(ctx context.Context, tx pgx.Tx, profileID uuid.UUID) error {
	return q.enqueueHooks(ctx, tx, func(id string) river.JobArgs {
		return profileCreatedDelivery{profileCreatedData: profileCreatedData{ProfileID: profileID}, Recipient: id, SignatureRequired: q.signatureRequired}
	})
}

func (q *Queue) EnqueueProfileUpdated(ctx context.Context, tx pgx.Tx, profileID uuid.UUID) error {
	return q.enqueueHooks(ctx, tx, func(id string) river.JobArgs {
		return profileUpdatedDelivery{profileCreatedData: profileCreatedData{ProfileID: profileID}, Recipient: id, SignatureRequired: q.signatureRequired}
	})
}

func (q *Queue) enqueueHooks(ctx context.Context, tx pgx.Tx, build func(string) river.JobArgs) error {
	if len(q.hooks) == 0 {
		return nil
	}
	opts := river.InsertOpts{Queue: queueName}
	jobs := make([]river.InsertManyParams, 0, len(q.hooks))
	for _, id := range q.hooks {
		jobs = append(jobs, river.InsertManyParams{Args: build(id), InsertOpts: &opts})
	}
	if _, err := q.client.InsertManyTx(ctx, tx, jobs); err != nil {
		return fmt.Errorf("enqueue webhook deliveries: %w", err)
	}
	return nil
}
