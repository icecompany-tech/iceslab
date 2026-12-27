package contract

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func validPersonalSourceCommand(now time.Time) PersonalSourceCommand {
	return PersonalSourceCommand{
		UserID: uuid.NewString(), Revision: 7, BindingID: uuid.NewString(), XrayUUID: uuid.NewString(),
		LocalIP: "10.77.0.11", LeaseID: uuid.NewString(), LeaseVersion: 3, ExpiresAt: now.Add(time.Minute).UnixMilli(),
	}
}

func TestPersonalSourceCommandValidation(t *testing.T) {
	now := time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC)
	valid := validPersonalSourceCommand(now)
	if err := valid.Validate(now); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*PersonalSourceCommand){
		"uppercase uuid": func(c *PersonalSourceCommand) { c.UserID = strings.ToUpper(c.UserID) },
		"zero revision":  func(c *PersonalSourceCommand) { c.Revision = 0 },
		"loopback":       func(c *PersonalSourceCommand) { c.LocalIP = "127.0.0.1" },
		"link local":     func(c *PersonalSourceCommand) { c.LocalIP = "169.254.1.1" },
		"multicast":      func(c *PersonalSourceCommand) { c.LocalIP = "224.0.0.1" },
		"zero network":   func(c *PersonalSourceCommand) { c.LocalIP = "0.1.2.3" },
		"reserved high":  func(c *PersonalSourceCommand) { c.LocalIP = "240.1.2.3" },
		"ipv6":           func(c *PersonalSourceCommand) { c.LocalIP = "2001:db8::11" },
		"zero lease":     func(c *PersonalSourceCommand) { c.LeaseID = uuid.Nil.String() },
		"expired":        func(c *PersonalSourceCommand) { c.ExpiresAt = now.Add(-time.Millisecond).UnixMilli() },
		"too far": func(c *PersonalSourceCommand) {
			c.ExpiresAt = now.Add(PersonalSourceMaxRemain + time.Millisecond).UnixMilli()
		},
	} {
		t.Run(name, func(t *testing.T) {
			candidate := valid
			mutate(&candidate)
			if !errors.Is(candidate.Validate(now), ErrInvalidPersonalSourceCommand) {
				t.Fatal("accepted invalid personal source command")
			}
		})
	}
	external := valid
	external.LocalIP = "8.8.8.8"
	if err := external.Validate(now); err != nil {
		t.Fatalf("assigned global IPv4 was rejected: %v", err)
	}
}

func TestPersonalSourceACKMatchesOnlyExactFence(t *testing.T) {
	now := time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC)
	command := validPersonalSourceCommand(now)
	ack := PersonalSourceACK{OK: true, UserID: command.UserID, Revision: command.Revision, BindingID: command.BindingID, LeaseID: command.LeaseID, LeaseVersion: command.LeaseVersion, ExpiresAt: command.ExpiresAt}
	if !ack.Matches(command) {
		t.Fatal("valid ACK did not match")
	}
	ack.Revision++
	if ack.Matches(command) {
		t.Fatal("stale ACK matched")
	}
}
