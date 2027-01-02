package users

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
)

// Field distinguishes a nullable assignment from a field omitted by the caller.
type Field[T any] struct {
	Set   bool
	Value *T
}

// UpdateUserInput is the validated operator edit. Nil slice pointers omit the
// edit; a pointer to an empty slice explicitly replaces the stored values.
type UpdateUserInput struct {
	Status                *string
	TrafficLimitGb        Field[int64]
	TrafficLimitStrategy  *string
	ExpireAt              Field[time.Time]
	HwidDeviceLimit       Field[int32]
	Description           Field[string]
	Tag                   Field[string]
	Email                 Field[string]
	TelegramID            Field[int64]
	RoutingPreset         Field[string]
	CustomRoutingPresetID Field[uuid.UUID]
	GroupIDs              *[]uuid.UUID
	EnabledProtocols      *[]string

	// OutOfRangeField carries a transport-valid value too wide to represent
	// here. A missing user or preset still takes precedence over write failure.
	OutOfRangeField string
}

type UserStatusChange struct {
	From string
	To   string
}

// UserUpdateEvent lists the events to enqueue for one committed operator edit.
type UserUpdateEvent struct {
	Lifecycle           string
	Username            string
	UserID              uuid.UUID
	Changes             []string
	StatusChange        *UserStatusChange
	ReconcileMembership bool

	// TrafficResetPreviousBytes is present for every reset, including zero usage.
	TrafficResetPreviousBytes *int64
}

var (
	ErrUserRoutingPresetNotFound = errors.New("routing preset not found")
	ErrUserUpdatePresetConflict  = errors.New("only one routing preset can be selected")
	ErrUserUpdateOutOfRange      = errors.New("user update value is out of range")
	ErrUserUpdateEffectsMissing  = errors.New("user update effects unavailable")
)

const bytesPerGiB = 1 << 30

func (in UpdateUserInput) apply(row Row, used int64, now time.Time) (Row, UserUpdateEvent, error) {
	event := UserUpdateEvent{UserID: row.ID}
	if in.OutOfRangeField != "" {
		return Row{}, event, ErrUserUpdateOutOfRange
	}

	// Status is resolved against the requested limit and expiry, including clears.
	expiry, limit := row.ExpireAt, row.TrafficLimitBytes
	if in.ExpireAt.Set {
		expiry = in.ExpireAt.Value
		if expiry != nil {
			expiry = new(expiry.UTC().Truncate(time.Millisecond))
		}
	}
	if in.TrafficLimitGb.Set {
		limit = nil
		if gb := in.TrafficLimitGb.Value; gb != nil {
			if *gb <= 0 || *gb > math.MaxInt64/bytesPerGiB {
				return Row{}, event, ErrUserUpdateOutOfRange
			}
			limit = new(*gb * bytesPerGiB)
		}
	}
	if next := in.nextStatus(row.Status, expiry, limit, used, now); next != nil {
		event.Changes = append(event.Changes, "status")
		if *next != row.Status {
			event.StatusChange = &UserStatusChange{From: row.Status, To: *next}
		}
		row.Status = *next
	}
	assignUserField(&event, "trafficLimitBytes", &row.TrafficLimitBytes, in.TrafficLimitGb.Set, limit)
	if in.TrafficLimitStrategy != nil {
		row.TrafficLimitStrategy = *in.TrafficLimitStrategy
		event.Changes = append(event.Changes, "trafficLimitStrategy")
	}
	assignUserField(&event, "expireAt", &row.ExpireAt, in.ExpireAt.Set, expiry)
	assignUserField(&event, "hwidDeviceLimit", &row.HwidDeviceLimit, in.HwidDeviceLimit.Set, in.HwidDeviceLimit.Value)
	in.applyPresets(&row, &event)
	assignUserField(&event, "description", &row.Description, in.Description.Set, in.Description.Value)
	assignUserField(&event, "tag", &row.Tag, in.Tag.Set, in.Tag.Value)
	assignUserField(&event, "telegramId", &row.TelegramID, in.TelegramID.Set, in.TelegramID.Value)
	assignUserField(&event, "email", &row.Email, in.Email.Set, in.Email.Value)
	if in.GroupIDs != nil {
		event.Changes = append(event.Changes, "groupIds")
	}
	if in.EnabledProtocols != nil {
		protocols := *in.EnabledProtocols
		if protocols == nil {
			protocols = []string{}
		}
		encoded, err := json.Marshal(protocols)
		if err != nil {
			return Row{}, event, fmt.Errorf("encode enabled protocols: %w", err)
		}
		row.EnabledProtocols = encoded
		event.Changes = append(event.Changes, "enabledProtocols")
	}
	event.ReconcileMembership = in.GroupIDs != nil || event.StatusChange != nil
	return row, event, nil
}

func assignUserField[T any](event *UserUpdateEvent, name string, dst **T, set bool, value *T) {
	if set {
		*dst = value
		event.Changes = append(event.Changes, name)
	}
}

func (in UpdateUserInput) applyPresets(row *Row, event *UserUpdateEvent) {
	builtIn, custom := in.RoutingPreset, in.CustomRoutingPresetID
	if custom.Set && custom.Value != nil {
		builtIn = Field[string]{Set: builtIn.Set || row.RoutingPreset != nil}
	}
	if builtIn.Set && builtIn.Value != nil {
		custom = Field[uuid.UUID]{Set: custom.Set || row.CustomRoutingPresetID != nil}
	}
	assignUserField(event, "routingPreset", &row.RoutingPreset, builtIn.Set, builtIn.Value)
	assignUserField(event, "customRoutingPresetId", &row.CustomRoutingPresetID, custom.Set, custom.Value)
}

func (in UpdateUserInput) nextStatus(current string, expiry *time.Time, limit *int64, used int64, now time.Time) *string {
	if in.Status != nil && *in.Status == "disabled" {
		return in.Status
	}
	touched := (current == "expired" && in.ExpireAt.Set) || (current == "limited" && in.TrafficLimitGb.Set)
	if in.Status == nil && !touched {
		return nil
	}
	next := "active"
	switch {
	case expiry != nil && expiry.Before(now):
		next = "expired"
	case limit != nil && used >= *limit:
		next = "limited"
	}
	if in.Status == nil && next == current {
		return nil
	}
	return &next
}

// userUpdateError gives operators a safe message while retaining the cause
// for trusted callers to inspect.
type userUpdateError struct{ cause error }

func (e userUpdateError) Error() string { return "update user failed" }
func (e userUpdateError) Unwrap() error { return e.cause }
