package nodecreate

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodeinput"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Both ports must use the supplied transaction. No network calls or publication before commit.
type MaterialIssuer interface {
	Issue(context.Context, pgx.Tx, MaterialRequest) (Materials, error)
}
type CreatedEffects interface {
	EnqueueNodeCreated(context.Context, pgx.Tx, uuid.UUID, string) error
}
type Writer struct {
	pool      *pgxpool.Pool
	materials MaterialIssuer
	effects   CreatedEffects
}

func NewWriter(pool *pgxpool.Pool, materials MaterialIssuer, effects CreatedEffects) *Writer {
	return &Writer{pool, materials, effects}
}

func engines(in nodeinput.Create) ([]string, error) {
	order := []string{"xray", "hysteria", "singbox", "amneziawg", "naive", "mieru", "mtproto"}
	set := in.IntendedEngines
	if set == nil {
		p := "xray"
		if in.Protocol != nil {
			p = *in.Protocol
		}
		switch p {
		case "shadowsocks":
			p = "xray"
		case "tuic", "anytls", "shadowtls":
			p = "singbox"
		}
		set = []string{p}
		if in.SingboxEngine != nil {
			if *in.SingboxEngine {
				set = append(set, "singbox")
			} else if p == "singbox" {
				set = []string{}
			}
		}
	}
	out := make([]string, 0, len(set))
	for _, k := range order {
		if slices.Contains(set, k) {
			out = append(out, k)
		}
	}
	if in.IntendedEngines != nil && in.SingboxEngine != nil && *in.SingboxEngine != slices.Contains(out, "singbox") {
		return nil, &Refusal{Code: "INVALID_ENGINES", Field: "singboxEngine", Message: fmt.Sprintf("singboxEngine %t contradicts intendedEngines [%s]", *in.SingboxEngine, strings.Join(out, ", "))}
	}
	return out, nil
}

func clash(field, value string) error {
	return &Refusal{Code: "CONFLICT", Field: field, Message: fmt.Sprintf("Node with %s \"%s\" already exists", field, value)}
}
func writeError(err error, in nodeinput.Create) error {
	var e *pgconn.PgError
	if errors.As(err, &e) {
		switch e.Code {
		case "23505":
			switch e.ConstraintName {
			case "nodes_name_active_key":
				return clash("name", in.Name)
			case "nodes_address_active_key":
				return clash("address", in.Address)
			}
		case "23503":
			if e.ConstraintName == "nodes_region_id_fkey" {
				return &Refusal{Code: "REFERENCED", Field: "regionId", Message: "This record is still used by another one, remove that use first"}
			}
		}
	}
	return errors.New("node write failed")
}

func loadCatalog(ctx context.Context, q *sqlcgen.Queries, pins map[string]string, selected []string) (catalog, error) {
	args := sqlcgen.CreateCatalogParams{CustomIds: []uuid.UUID{}, Ids: []string{}}
	for _, a := range adapters() {
		if _, explicit := pins[component(a)]; !explicit && !slices.Contains(selected, a) {
			continue
		}
		id, _, _ := strings.Cut(pins[component(a)], "@")
		if !strings.Contains(pins[component(a)], "@") {
			id = a
		}
		args.Ids = append(args.Ids, id)
		if u, e := uuid.Parse(id); e == nil {
			args.CustomIds = append(args.CustomIds, u)
		}
	}
	args.UseHy = slices.Contains(selected, "hysteria")
	if hy, ok := pins["hysteria"]; ok {
		args.UseHy = true
		args.HyLabel = &hy
	}
	data, e := q.CreateCatalog(ctx, args)
	if e != nil {
		return catalog{}, errors.New("read node catalogue failed")
	}
	var c catalog
	if e = json.Unmarshal(data, &c); e != nil {
		return c, errors.New("invalid node catalogue")
	}
	return c, nil
}
func hardeningJSON(h *nodeinput.Hardening) ([]byte, error) {
	// An explicitly empty allowlist is distinct from an absent setting.
	if h == nil || h.SSHAllowlist == nil {
		b, e := json.Marshal(h)
		if e != nil {
			return nil, errors.New("encode hardening failed")
		}
		return b, nil
	}
	b, e := json.Marshal(struct {
		*nodeinput.Hardening
		Allow []string `json:"sshAllowlist"`
	}{h, h.SSHAllowlist})
	if e != nil {
		return nil, errors.New("encode hardening failed")
	}
	return b, nil
}

// Create accepts only a parsed input (authorization is the caller's responsibility).
func (w *Writer) Create(ctx context.Context, in nodeinput.Create, panelURL string) (Result, error) {
	var zero Result
	if w == nil || w.pool == nil || w.materials == nil || w.effects == nil {
		return zero, errors.New("node creation is not configured")
	}
	tx, e := w.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if e != nil {
		return zero, errors.New("begin node creation failed")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := sqlcgen.New(tx)
	found, e := q.ActiveClashes(ctx, sqlcgen.ActiveClashesParams{NodeName: in.Name, NodeAddress: in.Address})
	if e != nil {
		return zero, errors.New("check active nodes failed")
	}
	if found.ByName {
		return zero, clash("name", in.Name)
	}
	if found.ByAddress {
		return zero, clash("address", in.Address)
	}
	pins := in.CoreVersions
	if pins == nil {
		pins = map[string]string{}
	}
	m, e := readManifest()
	if e != nil {
		return zero, e
	}
	for k := range pins {
		if _, ok := m[k]; !ok {
			return zero, refused(k + ": not a core component")
		}
	}
	selected, engErr := engines(in)
	c, e := loadCatalog(ctx, q, pins, selected)
	if e != nil {
		return zero, e
	}
	versions, selected, e := c.resolve(m, pins, func() ([]string, error) { return selected, engErr }, true, in.CoreVersionOrder...)
	if e != nil {
		return zero, e
	}
	protocol := "none"
	if len(selected) > 0 {
		protocol = selected[0]
	}
	recipe := in.CoreRecipes
	if recipe == nil {
		recipe = map[string]map[string]string{}
	}
	records := map[string]any{}
	for k, r := range recipe {
		records[k] = map[string]any{"recipe": r, "revision": 1}
	}
	stored, _ := json.Marshal(records)
	chosen, _ := json.Marshal(recipe)
	install, _ := json.Marshal(versions)
	intent, _ := json.Marshal(pins)
	dns, _ := json.Marshal(in.DNS)
	hard, e := hardeningJSON(in.Hardening)
	if e != nil {
		return zero, errors.New("invalid hardening")
	}
	var region *uuid.UUID
	if in.RegionID != nil {
		u, e := uuid.Parse(*in.RegionID)
		if e != nil {
			return zero, errors.New("invalid parsed region")
		}
		region = &u
	}
	var maxUsers *int32
	if in.MaxUsers != nil {
		v := int32(*in.MaxUsers)
		maxUsers = &v
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	id, e := q.AddNode(ctx, sqlcgen.AddNodeParams{Name: in.Name, Address: in.Address, Protocol: protocol, Engines: selected, Singbox: slices.Contains(selected, "singbox"), CountryCode: in.CountryCode, Multiplier: int32(math.Round(in.ConsumptionMultiplier * 10)), RegionID: region, MaxUsers: maxUsers, Domain: in.Domain, Hardening: hard, Dns: dns, Versions: intent, Recipes: stored, HeartbeatSecret: key})
	if e != nil {
		return zero, writeError(e, in)
	}
	row, ok, e := fleet.NewNodes(tx).Live(ctx, id)
	if e != nil || !ok {
		return zero, errors.New("read created node failed")
	}
	materials, e := w.materials.Issue(ctx, tx, MaterialRequest{NodeID: id, Name: in.Name, Address: in.Address, PanelURL: panelURL, HeartbeatSecret: key, IntendedEngines: selected, Hardening: hard, CoreVersions: install, CoreRecipes: chosen})
	if e != nil || materials.Payload == "" || materials.Bootstrap.Token == "" || materials.Bootstrap.Command == "" || materials.Bootstrap.ExpiresAt.IsZero() {
		return zero, errors.New("node materials unavailable")
	}
	if e = w.effects.EnqueueNodeCreated(ctx, tx, id, in.Name); e != nil {
		return zero, errors.New("node effects unavailable")
	}
	if e = tx.Commit(ctx); e != nil {
		return zero, writeError(e, in)
	}
	return Result{Node: row, Materials: materials}, nil
}

// RedeemMaterial reads a live registration under a shared row lock and the
// current catalogue. It does not issue a certificate or change a ticket.
func RedeemMaterial(ctx context.Context, tx pgx.Tx, nodeID uuid.UUID, publicURL string) (MaterialRequest, error) {
	var zero MaterialRequest
	q := sqlcgen.New(tx)
	row, e := q.RedeemNode(ctx, nodeID)
	if errors.Is(e, pgx.ErrNoRows) {
		return zero, &Refusal{Code: "NOT_FOUND", Message: "Bootstrap token not_found"}
	}
	if e != nil {
		return zero, errors.New("read bootstrap node failed")
	}
	m, e := readManifest()
	if e != nil {
		return zero, e
	}
	var data map[string]json.RawMessage
	_ = json.Unmarshal(row.CoreVersions, &data)
	pins := map[string]string{}
	for k, v := range data {
		if _, ok := m[k]; ok {
			var s *string
			if json.Unmarshal(v, &s) == nil && s != nil {
				pins[k] = *s
			}
		}
	}
	legacy := nodeinput.Create{Protocol: &row.Protocol}
	if len(row.IntendedEngines) > 0 {
		legacy.IntendedEngines = row.IntendedEngines
	} else if row.SingboxEngine {
		legacy.SingboxEngine = new(true)
	}
	selected, engErr := engines(legacy)
	c, e := loadCatalog(ctx, q, pins, selected)
	if e != nil {
		return zero, e
	}
	versions, selected, e := c.resolve(m, pins, func() ([]string, error) { return selected, engErr }, false)
	if e != nil {
		var why *Refusal
		if errors.As(e, &why) {
			reason := why.Message
			if len(why.Problems) > 0 {
				reason = "core version intent: " + strings.Join(why.Problems, "; ")
			}
			return zero, &Refusal{Code: "CORE_VERSION_NOT_LISTED", Message: reason + ". Put that core back on the pin on the node's page and run the install again."}
		}
		return zero, e
	}
	recipes, e := readRecipes(row.CoreRecipes)
	if e != nil {
		return zero, e
	}
	install, _ := json.Marshal(versions)
	return MaterialRequest{NodeID: row.ID, Name: row.Name, Address: row.Address, PanelURL: publicURL, HeartbeatSecret: row.HeartbeatSecret, IntendedEngines: selected, Hardening: row.Hardening, CoreVersions: install, CoreRecipes: recipes}, nil
}

// ResolveCoreVersionPatch resolves an operator update against the same catalog
// used by node creation. The result is the install-material document, never the
// user-facing labels. A nil patch value restores that component's catalog pin.
func ResolveCoreVersionPatch(ctx context.Context, tx pgx.Tx, current json.RawMessage, selected []string, patch map[string]*string, reset bool) (json.RawMessage, error) {
	pins := map[string]string{}
	if !reset && len(current) > 0 && string(current) != "null" {
		var rows map[string]json.RawMessage
		if err := json.Unmarshal(current, &rows); err != nil {
			return nil, errors.New("invalid stored core versions")
		}
		for component, raw := range rows {
			if string(raw) == "null" {
				continue
			}
			var legacy string
			if json.Unmarshal(raw, &legacy) == nil {
				pins[component] = legacy
				continue
			}
			var row struct {
				Version   string `json:"version"`
				CatalogID string `json:"catalog_id"`
			}
			if json.Unmarshal(raw, &row) != nil {
				return nil, errors.New("invalid stored core version")
			}
			if row.Version == "" {
				continue
			}
			if row.CatalogID != "" {
				pins[component] = row.CatalogID + "@" + row.Version
			} else {
				pins[component] = row.Version
			}
		}
	}
	for component, value := range patch {
		if value == nil {
			delete(pins, component)
		} else {
			pins[component] = strings.TrimSpace(*value)
		}
	}
	m, err := readManifest()
	if err != nil {
		return nil, err
	}
	for component := range pins {
		if _, ok := m[component]; !ok {
			return nil, fmt.Errorf("%s: not a core component", component)
		}
	}
	q := sqlcgen.New(tx)
	c, err := loadCatalog(ctx, q, pins, selected)
	if err != nil {
		return nil, err
	}
	versions, _, err := c.resolve(m, pins, func() ([]string, error) { return selected, nil }, true)
	if err != nil {
		return nil, err
	}
	out, err := json.Marshal(versions)
	if err != nil {
		return nil, errors.New("encode resolved core versions")
	}
	return out, nil
}
