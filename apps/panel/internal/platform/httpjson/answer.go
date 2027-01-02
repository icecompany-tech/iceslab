package httpjson

import (
	"fmt"
	"maps"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

// isoLayout is Date.prototype.toISOString: always UTC, always three digits. The
// columns hold microseconds and the old backend sees milliseconds, so this cuts and
// does not round, which is also what Format does.
const isoLayout = "2006-01-02T15:04:05.000Z"

// ISO writes an instant as the old backend writes it.
func ISO(t time.Time) string {
	return t.UTC().Format(isoLayout)
}

// Answer is a refusal on its way out: a status and the old backend's body for it,
// {error, message} and whatever the refusal names. A route's http.go picks the status
// (codex, rule 19); the API layer reads it through GetStatus.
type Answer struct {
	Status int
	Body   map[string]any
}

// Refused turns a refusal into an answer with this status.
func Refused(status int, r *kernel.Refusal) *Answer {
	body := map[string]any{"error": r.Code, "message": r.Message}
	maps.Copy(body, r.Fields)
	return &Answer{Status: status, Body: body}
}

func (a *Answer) Error() string { return fmt.Sprintf("answered %d", a.Status) }

// GetStatus is the status code the API layer answers with.
func (a *Answer) GetStatus() int { return a.Status }

// ContentType keeps the answer plain JSON.
func (a *Answer) ContentType(string) string { return "application/json" }

// MarshalJSON writes the body and nothing around it.
func (a *Answer) MarshalJSON() ([]byte, error) {
	return Marshal(a.Body)
}
