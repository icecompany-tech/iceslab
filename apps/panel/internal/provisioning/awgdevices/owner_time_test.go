package awgdevices

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type unusedOwnerIssueAgent struct{}

func (unusedOwnerIssueAgent) ReconcileAWGDevices(context.Context, uuid.UUID, wire.AWGDeviceSnapshot) error {
	panic("negative revision reached the agent")
}

func TestAWGOwnerAssertionWindow(t *testing.T) {
	t.Run("negative issue revision", func(t *testing.T) {
		issue := OwnerIssue{
			Identity:    Identity{DeviceID: uuid.UUID{1}, OwnerID: uuid.UUID{2}, ProfileID: uuid.UUID{3}},
			OperationID: uuid.UUID{4}, IssuedAt: time.Now().Unix(), TelegramID: 1, OwnerVersion: 1,
			PublicKey: "AQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", ExpectedRevision: -1,
		}
		target := Target{NodeID: uuid.UUID{5}, BindingID: uuid.UUID{6}}
		if _, err := new(Store).IssueForOwner(t.Context(), unusedOwnerIssueAgent{}, target, issue); !errors.Is(err, ErrInvalid) {
			t.Fatalf("negative issue revision must fail before accessing the store: %v", err)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		assertion := OwnerIssue{IssuedAt: time.Now().Unix() + 1}
		if assertion.fresh() {
			t.Fatal("accepted an assertion one second in the future")
		}
		time.Sleep(time.Second)
		if !assertion.fresh() {
			t.Fatal("refused an assertion at its issue second")
		}
		time.Sleep(59 * time.Second)
		if !assertion.fresh() {
			t.Fatal("refused an assertion at 59 seconds")
		}
		time.Sleep(time.Second)
		if assertion.fresh() {
			t.Fatal("accepted an assertion at the 60 second cutoff")
		}
	})
}
