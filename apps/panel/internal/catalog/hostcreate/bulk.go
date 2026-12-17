package hostcreate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"
	bindingsql "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/bindings/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostinput"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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

func (w *Writer) BulkPreview(ctx context.Context, items []BulkInput, r BulkRange) (BulkPlan, error) {
	if w == nil || w.pool == nil || w.deps == nil {
		return BulkPlan{}, errors.New("bulk host creation is not configured")
	}
	r, err := normalizeBulkRange(r)
	if err != nil {
		return BulkPlan{}, err
	}
	if len(items) == 0 || len(items) > MaxBulkItems {
		return BulkPlan{}, &BulkError{Status: 400, Code: "INVALID_ITEMS", Message: "items must contain 1 to 64 entries"}
	}
	tx, err := w.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return BulkPlan{}, errors.New("begin bulk preview failed")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	works, err := w.planBulkTx(ctx, tx, items, r)
	if err != nil {
		return BulkPlan{}, err
	}
	return makeBulkPlan(items, works, r), nil
}

func (w *Writer) BulkCreate(ctx context.Context, items []BulkInput, r BulkRange, hash string) ([]BulkResult, error) {
	for attempt := 0; attempt < 2; attempt++ {
		results, err := w.bulkCreateOnce(ctx, items, r, hash)
		if err == nil || !retryableBulkTx(err) || attempt == 1 {
			return results, err
		}
	}
	return nil, errors.New("bulk creation retry exhausted")
}

func (w *Writer) bulkCreateOnce(ctx context.Context, items []BulkInput, r BulkRange, hash string) ([]BulkResult, error) {
	if w == nil || w.pool == nil || w.deps == nil {
		return nil, errors.New("bulk host creation is not configured")
	}
	r, err := normalizeBulkRange(r)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 || len(items) > MaxBulkItems {
		return nil, &BulkError{Status: 400, Code: "INVALID_ITEMS", Message: "items must contain 1 to 64 entries"}
	}
	if hash == "" {
		return nil, &BulkError{Status: 400, Code: "BULK_PLAN_REQUIRED", Message: "planHash is required"}
	}
	tx, err := w.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		return nil, errors.New("begin bulk creation failed")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	actor, _ := ctx.Value(bulkActorKey{}).(string)
	if actor == "" {
		actor = "anonymous"
	}
	digest := bulkInputDigest(items, r)
	if receipt, ok, lookupErr := lookupBulkReceipt(ctx, tx, actor, hash); lookupErr != nil {
		return nil, fmt.Errorf("read bulk receipt: %w", lookupErr)
	} else if ok {
		if receipt.Digest != digest {
			return nil, &BulkError{Status: 409, Code: "BULK_PLAN_CHANGED", Message: "Bulk request key was already used with different input"}
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit bulk replay failed: %w", err)
		}
		return receipt.Results, nil
	}
	works, err := w.planBulkTx(ctx, tx, items, r)
	if err != nil {
		return nil, err
	}
	if makeBulkPlan(items, works, r).PlanHash != hash {
		return nil, bulkPlanChanged()
	}
	// Claim the receipt before materializing any host, binding, or job. Any
	// subsequent failure rolls the claim back with the rest of the batch.
	if inserted, err := insertBulkReceipt(ctx, tx, actor, hash, digest, []BulkResult{}); err != nil {
		return nil, fmt.Errorf("reserve bulk receipt: %w", err)
	} else if !inserted {
		return nil, errBulkReceiptContended
	}
	results := make([]BulkResult, 0, len(works))
	for _, work := range works {
		binding, err := w.materializeBulkBinding(ctx, tx, work)
		if err != nil {
			return nil, bulkIndexError(work.item.Index, err)
		}
		host, err := w.insertTx(ctx, tx, work.input, binding)
		if err != nil {
			return nil, bulkIndexError(work.item.Index, err)
		}
		results = append(results, BulkResult{Index: work.item.Index, HostID: host.ID, BindingID: host.BindingID, Port: work.item.Port})
	}
	sort.Slice(results, func(i, j int) bool { return results[i].Index < results[j].Index })
	if err := completeBulkReceipt(ctx, tx, actor, hash, results); err != nil {
		return nil, fmt.Errorf("complete bulk receipt: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit bulk creation failed: %w", err)
	}
	return results, nil
}

func (w *Writer) materializeBulkBinding(ctx context.Context, tx pgx.Tx, work bulkWork) (plan, error) {
	if !work.item.WillCreateBinding {
		// The planner acquired the binding, profile and node locks, so the
		// validated reuse assignment is held until commit.
		return work.plan, nil
	}
	b, err := w.resolve(ctx, tx, work.input, resolveNew)
	if isPortRefusal(err) {
		return plan{}, bulkPlanChanged()
	}
	if err != nil {
		return plan{}, err
	}
	return b, nil
}

type bulkSocket struct {
	node      uuid.UUID
	port      int32
	transport string
}

func (w *Writer) planBulkTx(ctx context.Context, tx pgx.Tx, items []BulkInput, r BulkRange) ([]bulkWork, error) {
	ordered := append([]BulkInput(nil), items...)
	sort.SliceStable(ordered, func(i, j int) bool { return bulkSortKey(ordered[i]) < bulkSortKey(ordered[j]) })
	used := make(map[bulkSocket]struct{}, len(items))
	occupied := make(map[uuid.UUID]map[bulkSocket]struct{})
	works := make([]bulkWork, 0, len(items))
	for _, item := range ordered {
		in := item.Input
		if in.BindingID != nil {
			b, err := w.resolve(ctx, tx, in, resolvePlan)
			if err != nil {
				return nil, bulkIndexError(item.Index, err)
			}
			row, err := bindingsql.New(tx).BindingByID(ctx, b.id)
			if err != nil {
				return nil, bulkIndexError(item.Index, err)
			}
			key := bulkSocket{b.node, b.port, row.Transport}
			if _, exists := used[key]; exists {
				return nil, bulkDuplicate(item.Index)
			}
			profile, err := sqlcgen.New(tx).HostProfile(ctx, b.profile)
			if err != nil {
				return nil, bulkIndexError(item.Index, err)
			}
			effective, err := mergeBindingConfig(profile.Config, row.Overrides)
			if err != nil {
				return nil, bulkIndexError(item.Index, err)
			}
			b.cfg, err = readConfig(effective)
			if err != nil {
				return nil, bulkIndexError(item.Index, err)
			}
			if err := checkSNI(b.protocol, b.engine, b.cfg, in.SNIOverride, in.SecurityLayer); err != nil {
				return nil, bulkIndexError(item.Index, err)
			}
			used[key] = struct{}{}
			works = append(works, bulkWork{input: in, plan: b, item: bulkItem(b, item.Index, key.transport, false)})
			continue
		}
		if in.ProfileID == nil || in.NodeID == nil {
			return nil, &BulkError{Status: 400, Code: "VALIDATION_ERROR", Index: intPtr(item.Index), Message: "profileId and nodeId are required"}
		}
		profileID, profileErr := uuid.Parse(*in.ProfileID)
		nodeID, nodeErr := uuid.Parse(*in.NodeID)
		if profileErr != nil || nodeErr != nil {
			return nil, &BulkError{Status: 400, Code: "VALIDATION_ERROR", Index: intPtr(item.Index), Message: "Invalid profile or node"}
		}
		p, err := sqlcgen.New(tx).HostProfile(ctx, profileID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, bulkIndexError(item.Index, missing("Profile", *in.ProfileID))
		}
		if err != nil {
			return nil, bulkIndexError(item.Index, err)
		}
		cfg, err := readConfig(p.Config)
		if err != nil {
			return nil, bulkIndexError(item.Index, err)
		}
		tr := transport(p.Protocol, cfg.Network)
		nodeSockets, loaded := occupied[nodeID]
		if !loaded {
			rows, err := bindingsql.New(tx).Bindings(ctx, bindingsql.BindingsParams{NodeID: &nodeID})
			if err != nil {
				return nil, bulkIndexError(item.Index, err)
			}
			nodeSockets = make(map[bulkSocket]struct{}, len(rows))
			for _, row := range rows {
				nodeSockets[bulkSocket{nodeID, row.Port, row.Transport}] = struct{}{}
			}
			occupied[nodeID] = nodeSockets
		}
		socket, b, err := selectBulkPort(item, r, bulkSocket{node: nodeID, transport: tr}, used, nodeSockets, func(port int) (plan, error) {
			trial := in
			trial.Port = &port
			return w.resolve(ctx, tx, trial, resolvePlan)
		})
		if err != nil {
			return nil, err
		}
		used[socket] = struct{}{}
		in.Port = new(int(socket.port))
		works = append(works, bulkWork{input: in, plan: b, item: bulkItem(b, item.Index, tr, true)})
	}
	return works, nil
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
	return code == "PORT_TAKEN_PROFILE" || code == "PORT_TAKEN_CORE_SERVICE" || code == "PORT_TAKEN_CASCADE"
}

func bulkIndexError(index int, err error) error {
	var bulk *BulkError
	if errors.As(err, &bulk) || retryableBulkTx(err) {
		return err
	}
	var refusal *Refusal
	if errors.As(err, &refusal) {
		code, _ := refusal.Body["error"].(string)
		if code == "PORT_TAKEN_PROFILE" || code == "PORT_TAKEN_CORE_SERVICE" || code == "PORT_TAKEN_CASCADE" {
			code = "PORT_CONFLICT"
		}
		return &BulkError{Status: refusal.Status, Code: code, Index: intPtr(index), Message: "Bulk item rejected"}
	}
	return &BulkError{Status: 500, Code: "INTERNAL_ERROR", Index: intPtr(index), Message: "Internal server error"}
}

func intPtr(v int) *int { return &v }

var errBulkReceiptContended = errors.New("bulk receipt claimed by another transaction")

func retryableBulkTx(err error) bool {
	var pgErr *pgconn.PgError
	return errors.Is(err, errBulkReceiptContended) || errors.As(err, &pgErr) && (pgErr.Code == "40001" || pgErr.Code == "40P01")
}

func bulkInputDigest(items []BulkInput, r BulkRange) string {
	b, _ := json.Marshal(struct {
		Inputs []BulkInput `json:"inputs"`
		Start  int         `json:"start"`
		End    int         `json:"end"`
	}{items, r.Start, r.End})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type bulkReceipt struct {
	Digest  string
	Results []BulkResult
}

func lookupBulkReceipt(ctx context.Context, tx pgx.Tx, actor, key string) (bulkReceipt, bool, error) {
	var digest string
	var raw []byte
	var created time.Time
	err := tx.QueryRow(ctx, `SELECT digest, result, created_at FROM host_bulk_receipts WHERE actor_key=$1 AND request_key=$2 FOR UPDATE`, actor, key).Scan(&digest, &raw, &created)
	if errors.Is(err, pgx.ErrNoRows) {
		return bulkReceipt{}, false, nil
	}
	if err != nil {
		return bulkReceipt{}, false, err
	}
	if time.Since(created) > 24*time.Hour {
		if _, err := tx.Exec(ctx, `DELETE FROM host_bulk_receipts WHERE actor_key=$1 AND request_key=$2`, actor, key); err != nil {
			return bulkReceipt{}, false, err
		}
		return bulkReceipt{}, false, nil
	}
	var results []BulkResult
	if err := json.Unmarshal(raw, &results); err != nil {
		return bulkReceipt{}, false, err
	}
	return bulkReceipt{Digest: digest, Results: results}, true, nil
}

func insertBulkReceipt(ctx context.Context, tx pgx.Tx, actor, key, digest string, results []BulkResult) (bool, error) {
	raw, err := json.Marshal(results)
	if err != nil {
		return false, err
	}
	var inserted bool
	err = tx.QueryRow(ctx, `INSERT INTO host_bulk_receipts (actor_key,request_key,digest,result) VALUES ($1,$2,$3,$4::jsonb) ON CONFLICT (actor_key,request_key) DO NOTHING RETURNING true`, actor, key, digest, raw).Scan(&inserted)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return inserted, err
}

func completeBulkReceipt(ctx context.Context, tx pgx.Tx, actor, key string, results []BulkResult) error {
	raw, err := json.Marshal(results)
	if err != nil {
		return fmt.Errorf("encode bulk result: %w", err)
	}
	tag, err := tx.Exec(ctx, `UPDATE host_bulk_receipts SET result=$3::jsonb WHERE actor_key=$1 AND request_key=$2`, actor, key, raw)
	if err != nil {
		return fmt.Errorf("save bulk result: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("missing reserved bulk receipt")
	}
	return nil
}
