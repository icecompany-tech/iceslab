package hostcreate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostinput"
)

const (
	DefaultBulkPortStart = 10000
	DefaultBulkPortEnd   = 59999
	MaxBulkItems         = 64
)

type bulkActorKey struct{}

// WithBulkActor scopes durable bulk receipts to the authenticated operator.
func WithBulkActor(ctx context.Context, actor string) context.Context {
	return context.WithValue(ctx, bulkActorKey{}, actor)
}

// BulkInput is the parsed form of one item in a bulk request. A nil Port asks
// the planner to choose the first free port in the requested range.
type BulkInput struct {
	Index int
	Input hostinput.Create
}

type BulkRange struct{ Start, End int }

type BulkPlanItem struct {
	Index             int     `json:"index"`
	ProfileID         string  `json:"profileId"`
	NodeID            string  `json:"nodeId"`
	BindingID         *string `json:"bindingId"`
	Port              int     `json:"port"`
	Transport         string  `json:"transport"`
	WillCreateBinding bool    `json:"willCreateBinding"`
	WillCreateHost    bool    `json:"willCreateHost"`
}

type BulkConflict struct {
	Index   int    `json:"index"`
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

type BulkPlan struct {
	PlanHash  string         `json:"planHash"`
	Items     []BulkPlanItem `json:"items"`
	Conflicts []BulkConflict `json:"conflicts"`
}

type BulkResult struct {
	Index     int       `json:"index"`
	HostID    uuid.UUID `json:"hostId"`
	BindingID uuid.UUID `json:"bindingId"`
	Port      int       `json:"port"`
}

// BulkError is safe to expose to the operator API. It deliberately contains
// only a stable code and optional item index, never database details.
type BulkError struct {
	Status  int
	Code    string
	Index   *int
	Message string
}

func (e *BulkError) Error() string { return e.Code }

type bulkWork struct {
	input hostinput.Create
	item  BulkPlanItem
	plan  plan
}

func normalizeBulkRange(r BulkRange) (BulkRange, error) {
	if r.Start == 0 && r.End == 0 {
		return BulkRange{DefaultBulkPortStart, DefaultBulkPortEnd}, nil
	}
	if r.Start < 1024 || r.End > 65535 || r.Start > r.End {
		return BulkRange{}, &BulkError{Status: 400, Code: "INVALID_PORT_RANGE", Message: "Invalid port range"}
	}
	return r, nil
}

type bulkSocket struct {
	node      uuid.UUID
	port      int32
	transport string
}

func selectBulkPort(item BulkInput, r BulkRange, socket bulkSocket, used, occupied map[bulkSocket]struct{}, inspect func(int) (plan, error)) (bulkSocket, plan, error) {
	fixed := item.Input.Port != nil
	if fixed {
		port := *item.Input.Port
		if port < 1024 || port > 65535 {
			return bulkSocket{}, plan{}, &BulkError{Status: 400, Code: "INVALID_PORT", Index: intPtr(item.Index), Message: "Bulk ports must be between 1024 and 65535"}
		}
		r = BulkRange{port, port}
	}
	for port := r.Start; port <= r.End; port++ {
		socket.port = int32(port)
		if _, exists := used[socket]; exists {
			if fixed {
				return bulkSocket{}, plan{}, bulkDuplicate(item.Index)
			}
			continue
		}
		if _, exists := occupied[socket]; exists {
			continue
		}
		b, err := inspect(port)
		if isPortRefusal(err) {
			continue
		}
		if err != nil {
			return bulkSocket{}, plan{}, bulkIndexError(item.Index, err)
		}
		return socket, b, nil
	}
	return bulkSocket{}, plan{}, &BulkError{Status: 409, Code: "PORT_CONFLICT", Index: intPtr(item.Index), Message: "No free port in requested range"}
}

func bulkDuplicate(index int) error {
	return &BulkError{Status: 409, Code: "BULK_DUPLICATE", Index: intPtr(index), Message: "Duplicate node port in bulk request"}
}

func bulkPlanChanged() error {
	return &BulkError{Status: 409, Code: "BULK_PLAN_CHANGED", Message: "Bulk plan is no longer current"}
}

func bulkSortKey(in BulkInput) string {
	if in.Input.BindingID != nil {
		return "0/" + *in.Input.BindingID
	}
	// Fixed ports must reserve their sockets before automatic allocation. This
	// makes a preview deterministic and prevents an auto item from consuming a
	// port explicitly requested by a later item.
	if in.Input.Port != nil {
		return fmt.Sprintf("0/%s/%s/%08d", stringOrEmpty(in.Input.NodeID), stringOrEmpty(in.Input.ProfileID), in.Index)
	}
	return fmt.Sprintf("1/%s/%s/%08d", stringOrEmpty(in.Input.NodeID), stringOrEmpty(in.Input.ProfileID), in.Index)
}

func stringOrEmpty(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func bulkItem(b plan, index int, tr string, createBinding bool) BulkPlanItem {
	return BulkPlanItem{Index: index, ProfileID: b.profile.String(), NodeID: b.node.String(), Port: int(b.port), Transport: tr, WillCreateBinding: createBinding, WillCreateHost: true}
}

func makeBulkPlan(items []BulkInput, works []bulkWork, r BulkRange) BulkPlan {
	byIndex := make(map[int]BulkPlanItem, len(works))
	for _, w := range works {
		item := w.item
		if itemsByIndex, ok := findBulkInput(items, item.Index); ok {
			if itemsByIndex.Input.ProfileID != nil {
				item.ProfileID = *itemsByIndex.Input.ProfileID
			}
			if itemsByIndex.Input.NodeID != nil {
				item.NodeID = *itemsByIndex.Input.NodeID
			}
		}
		if item.WillCreateBinding {
			item.BindingID = nil
		} else {
			id := w.plan.id.String()
			item.BindingID = &id
		}
		byIndex[item.Index] = item
	}
	ordered := make([]BulkPlanItem, 0, len(works))
	for _, in := range items {
		ordered = append(ordered, byIndex[in.Index])
	}
	canonical, _ := json.Marshal(struct {
		Inputs []BulkInput    `json:"inputs"`
		Items  []BulkPlanItem `json:"items"`
		Start  int            `json:"start"`
		End    int            `json:"end"`
	}{items, ordered, r.Start, r.End})
	sum := sha256.Sum256(canonical)
	return BulkPlan{PlanHash: hex.EncodeToString(sum[:]), Items: ordered, Conflicts: []BulkConflict{}}
}

func findBulkInput(items []BulkInput, index int) (BulkInput, bool) {
	for _, item := range items {
		if item.Index == index {
			return item, true
		}
	}
	return BulkInput{}, false
}

func isPortRefusal(err error) bool {
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		return false
	}
	code, _ := refusal.Body["error"].(string)
	return code == "PORT_IN_USE" || code == "PORT_TAKEN_PROFILE" || code == "PORT_TAKEN_CORE_SERVICE" || code == "PORT_TAKEN_CASCADE"
}

func bulkIndexError(index int, err error) error {
	var bulk *BulkError
	if errors.As(err, &bulk) || retryableBulkTx(err) {
		return err
	}
	if refusal := DedicatedNodeBindingRefusal(err); refusal != nil {
		err = refusal
	}
	var refusal *Refusal
	if errors.As(err, &refusal) {
		code, _ := refusal.Body["error"].(string)
		if isPortRefusal(err) {
			code = "PORT_CONFLICT"
		}
		return &BulkError{Status: refusal.Status, Code: code, Index: intPtr(index), Message: "Bulk item rejected"}
	}
	return &BulkError{Status: 500, Code: "INTERNAL_ERROR", Index: intPtr(index), Message: "Internal server error"}
}

func intPtr(v int) *int { return &v }

func bulkInputDigest(items []BulkInput, r BulkRange) string {
	b, _ := json.Marshal(struct {
		Inputs []BulkInput `json:"inputs"`
		Start  int         `json:"start"`
		End    int         `json:"end"`
	}{items, r.Start, r.End})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
