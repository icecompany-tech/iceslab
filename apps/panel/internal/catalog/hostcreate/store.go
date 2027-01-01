package hostcreate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"sort"
	"strconv"
	"time"

	"github.com/google/uuid"
	bindingsql "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/bindings/sqlcgen"
	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostinput"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Dependencies supplies Fleet and Topology decisions and the transactional queue.
// NodeName locks the live node for update until commit. CheckNewBinding checks
// external port owners, core compatibility and reported engines, in this order.
type Dependencies interface {
	NodeName(context.Context, pgx.Tx, uuid.UUID) (string, bool, error)
	CheckExistingBinding(context.Context, pgx.Tx, uuid.UUID, string, CoreProfile) error
	CheckNewBinding(context.Context, pgx.Tx, uuid.UUID, string, CoreProfile, int32, string) error
	HiddenByNode(context.Context, pgx.Tx, uuid.UUID) (*Hiding, error)
	EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error
}

type previewDependencies interface {
	CheckNewBindingPreview(context.Context, pgx.Tx, uuid.UUID, string, CoreProfile, int32, string) error
}
type Writer struct {
	pool *pgxpool.Pool
	deps Dependencies
}

func NewWriter(pool *pgxpool.Pool, deps Dependencies) *Writer { return &Writer{pool: pool, deps: deps} }

type plan struct {
	id, profile, node uuid.UUID
	port              int32
	public            *int32
	protocol          string
	engine            *string
	cfg               config
}

func parsed(s *string) (uuid.UUID, error) {
	if s != nil {
		if id, err := uuid.Parse(*s); err == nil {
			return id, nil
		}
	}
	return uuid.Nil, errors.New("invalid host reference")
}

// AWGPortListenerRefusal maps the reservation trigger's public error.
// The trigger only identifies a port number, so the response carries no
// listener identity or transport.
func AWGPortListenerRefusal(err error) *Refusal {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr == nil || pgErr.Code != "23505" || pgErr.ConstraintName != "awg_port_listener_conflict" {
		return nil
	}
	message := "A port conflicts with an AWG port reservation. Pick a different port."
	port, parseErr := strconv.ParseUint(pgErr.Detail, 10, 16)
	if parseErr == nil && port != 0 && strconv.FormatUint(port, 10) == pgErr.Detail {
		message = fmt.Sprintf("Port %d conflicts with an AWG port reservation. Pick a different port.", port)
	}
	return &Refusal{Status: 409, Body: map[string]any{"error": "PORT_IN_USE", "message": message}}
}

// DedicatedNodeBindingRefusal maps the guard against ordinary bindings on dedicated nodes.
func DedicatedNodeBindingRefusal(err error) *Refusal {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr == nil || pgErr.Code != "23505" || pgErr.ConstraintName != "dedicated_node_binding_conflict" {
		return nil
	}
	return &Refusal{Status: 409, Body: map[string]any{
		"error": "DEDICATED_NODE_CONFLICT", "message": "A dedicated node cannot have an enabled ordinary binding.",
	}}
}

type bindingResolution uint8

const (
	resolveSingle bindingResolution = iota
	resolvePlan
	resolveNew
)

func (w *Writer) resolve(ctx context.Context, tx pgx.Tx, in hostinput.Create, mode bindingResolution) (plan, error) {
	var b plan
	q := sqlcgen.New(tx)
	if in.BindingID != nil {
		id, err := parsed(in.BindingID)
		if err != nil {
			return b, err
		}
		scope, err := q.BindingEditScope(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return b, missing("Binding", *in.BindingID)
		}
		if err != nil {
			return b, fmt.Errorf("read existing binding scope: %w", err)
		}
		profile, err := q.HostProfile(ctx, scope.ProfileID)
		if err != nil {
			return b, fmt.Errorf("lock existing binding profile: %w", err)
		}
		nodeName, err := q.LockHostScopeNode(ctx, scope.NodeID)
		if err != nil {
			return b, fmt.Errorf("lock existing binding node: %w", err)
		}
		row, err := q.HostBinding(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return b, missing("Binding", *in.BindingID)
		}
		if err != nil {
			return b, errors.New("read host binding failed")
		}
		if err := w.checkBindingReuse(ctx, tx, q, scope.ProfileID, row.NodeID, row.ID, nodeName, profile, mode); err != nil {
			return b, err
		}
		cfg, err := readConfig(row.Config)
		if err != nil {
			return b, err
		}
		return plan{row.ID, scope.ProfileID, row.NodeID, row.Port, row.PublicPort, row.Protocol, row.Engine, cfg}, nil
	}
	pid, err := parsed(in.ProfileID)
	if err != nil {
		return b, err
	}
	p, err := q.HostProfile(ctx, pid)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, missing("Profile", *in.ProfileID)
	}
	if err != nil {
		return b, errors.New("read host profile failed")
	}
	b.node, err = parsed(in.NodeID)
	if err != nil {
		return b, err
	}
	if in.Port == nil || *in.Port < 1 || *in.Port > 65535 {
		return b, errors.New("invalid host listen port")
	}
	node, found, err := w.deps.NodeName(ctx, tx, b.node)
	if err != nil {
		return b, fmt.Errorf("lookup host node: %w", err)
	}
	if !found {
		return b, missing("Node", *in.NodeID)
	}
	b.profile = pid
	b.port = int32(*in.Port)
	b.protocol, b.engine = p.Protocol, p.Engine
	b.cfg, err = readConfig(p.Config)
	if err != nil {
		return b, err
	}
	core := hostCoreProfile(p)
	args := sqlcgen.BindingAtPortParams{ProfileID: pid, NodeID: b.node, Port: b.port}
	if mode == resolveSingle {
		existing, err := q.BindingAtPort(ctx, args)
		if err == nil {
			b.id, b.public = existing.ID, existing.PublicPort
			return b, w.checkBindingReuse(ctx, tx, q, pid, b.node, b.id, node, p, mode)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return b, fmt.Errorf("read profile port: %w", err)
		}
	}
	tr := transport(p.Protocol, b.cfg.Network)
	socket := sqlcgen.BindingSocketOwnerParams{NodeID: b.node, Port: b.port, Transport: tr}
	owner, err := q.BindingSocketOwner(ctx, socket)
	if err == nil {
		return b, socketConflict(b.port, tr, node, owner)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return b, fmt.Errorf("read socket owner: %w", err)
	}
	checkNew := w.deps.CheckNewBinding
	if mode == resolvePlan {
		if preview, ok := w.deps.(previewDependencies); ok {
			checkNew = preview.CheckNewBindingPreview
		} else {
			return b, errors.New("bulk binding preview is not configured")
		}
	}
	if err = checkNew(ctx, tx, b.node, node, core, b.port, tr); err != nil {
		return b, fmt.Errorf("new host binding refused: %w", err)
	}
	held, err := q.OccupiedAdapters(ctx, sqlcgen.OccupiedAdaptersParams{NodeID: b.node, Protocol: p.Protocol})
	if err != nil {
		return b, errors.New("read occupied adapters failed")
	}
	if err = catalogGates(node, pid, p, held); err != nil {
		return b, err
	}
	if err := checkSNI(b.protocol, b.engine, b.cfg, in.SNIOverride, in.SecurityLayer); err != nil {
		return b, err
	}
	if mode == resolvePlan {
		return b, nil
	}
	b.id, err = q.InsertHostBinding(ctx, sqlcgen.InsertHostBindingParams{ProfileID: pid, NodeID: b.node, Port: b.port, Transport: tr})
	if refusal := DedicatedNodeBindingRefusal(err); refusal != nil {
		return b, refusal
	}
	if refusal := AWGPortListenerRefusal(err); refusal != nil {
		return b, refusal
	}
	if mode == resolveNew {
		if errors.Is(err, pgx.ErrNoRows) {
			return b, bulkPlanChanged()
		}
		if err != nil {
			return b, fmt.Errorf("insert planned host binding: %w", err)
		}
		return b, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		// A writer outside this service may have claimed the socket since preflight.
		winner, e := q.BindingAtPort(ctx, args)
		if e == nil {
			b.id, b.public = winner.ID, winner.PublicPort
			return b, w.checkBindingReuse(ctx, tx, q, pid, b.node, b.id, node, p, mode)
		}
		if errors.Is(e, pgx.ErrNoRows) {
			if name, e := q.BindingSocketOwner(ctx, socket); e == nil {
				return b, socketConflict(b.port, tr, node, name)
			}
		}
	}
	if err != nil {
		return b, errors.New("insert host binding failed")
	}
	return b, nil
}

func hostCoreProfile(profile sqlcgen.HostProfileRow) CoreProfile {
	core := CoreProfile{Protocol: profile.Protocol, Engine: profile.Engine}
	if profile.AwgProtocol != nil {
		core.AWGProtocol = new(int(*profile.AwgProtocol))
	}
	return core
}

func (w *Writer) checkBindingReuse(ctx context.Context, tx pgx.Tx, q *sqlcgen.Queries, profileID, nodeID, bindingID uuid.UUID, nodeName string, profile sqlcgen.HostProfileRow, mode bindingResolution) error {
	if err := w.deps.CheckExistingBinding(ctx, tx, nodeID, nodeName, hostCoreProfile(profile)); err != nil {
		return fmt.Errorf("existing host binding refused: %w", err)
	}
	held, err := q.OccupiedAdapters(ctx, sqlcgen.OccupiedAdaptersParams{NodeID: nodeID, Protocol: profile.Protocol})
	if err != nil {
		return fmt.Errorf("read occupied adapters: %w", err)
	}
	// OccupiedAdapters projects MTU only. A reused binding can override
	// the transport or any of the three XHTTP socket settings.
	if profile.Protocol == "xray" {
		row, err := bindingsql.New(tx).BindingByID(ctx, bindingID)
		if err != nil {
			return fmt.Errorf("read Xray binding overrides: %w", err)
		}
		profile.Config, err = mergeBindingConfig(profile.Config, row.Overrides)
		if err != nil {
			return err
		}
	}
	peers := held[:0]
	for _, occupied := range held {
		if occupied.BindingID != bindingID {
			peers = append(peers, occupied)
			continue
		}
		overrides := occupied.Overrides
		if mode == resolveSingle {
			overrides, err = projectedMTUOverride(overrides)
			if err != nil {
				return err
			}
		}
		if len(overrides) != 0 {
			profile.Config, err = mergeBindingConfig(profile.Config, overrides)
			if err != nil {
				return err
			}
		}
	}
	return catalogGates(nodeName, profileID, profile, peers)
}

// OccupiedAdapters always projects "mtu", even when the source key is absent.
// The presence flag distinguishes an inherited MTU from an explicit override.
func projectedMTUOverride(raw []byte) ([]byte, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var projection struct {
		HasMTU bool            `json:"hasMtu"`
		MTU    json.RawMessage `json:"mtu"`
	}
	if err := json.Unmarshal(raw, &projection); err != nil {
		return nil, fmt.Errorf("read binding MTU projection: %w", err)
	}
	if !projection.HasMTU {
		return nil, nil
	}
	override, err := json.Marshal(struct {
		MTU json.RawMessage `json:"mtu"`
	}{MTU: projection.MTU})
	if err != nil {
		return nil, fmt.Errorf("encode binding MTU override: %w", err)
	}
	return override, nil
}

func mergeBindingConfig(base, overrides []byte) ([]byte, error) {
	var cfg, over map[string]any
	if err := json.Unmarshal(base, &cfg); err != nil || cfg == nil {
		return nil, errors.New("invalid stored profile configuration")
	}
	if len(overrides) == 0 || string(overrides) == "null" {
		return base, nil
	}
	if err := json.Unmarshal(overrides, &over); err != nil || over == nil {
		return nil, errors.New("invalid binding overrides")
	}
	maps.Copy(cfg, over)
	merged, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("encode merged binding config: %w", err)
	}
	return merged, nil
}

func (w *Writer) Create(ctx context.Context, in hostinput.Create) (Host, error) {
	var zero Host
	if w == nil || w.deps == nil || w.pool == nil {
		return zero, errors.New("host creation is not configured")
	}
	tx, err := w.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return zero, errors.New("begin host creation failed")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	h, err := w.createTx(ctx, tx, in)
	if err != nil {
		return zero, err
	}
	if err = tx.Commit(ctx); err != nil {
		if refusal := AWGPortListenerRefusal(err); refusal != nil {
			return zero, refusal
		}
		return zero, errors.New("commit host creation failed")
	}
	return h, nil
}

// createTx performs one host creation in the caller's transaction. Bulk writes
// use this same path so bindings, hosts, and queue rows commit atomically.
func (w *Writer) createTx(ctx context.Context, tx pgx.Tx, in hostinput.Create) (Host, error) {
	var zero Host
	b, err := w.resolve(ctx, tx, in, resolveSingle)
	if err != nil {
		return zero, err
	}
	return w.insertTx(ctx, tx, in, b)
}

func (w *Writer) insertTx(ctx context.Context, tx pgx.Tx, in hostinput.Create, b plan) (Host, error) {
	var zero Host
	if err := checkSNI(b.protocol, b.engine, b.cfg, in.SNIOverride, in.SecurityLayer); err != nil {
		return zero, err
	}
	port := b.port
	if b.public != nil {
		port = *b.public
	}
	var override *int32
	po := in.PortOverride
	if po != nil {
		if *po == int(port) {
			po = nil
		} else {
			n := int32(*po)
			override = &n
		}
	}
	alpn, formats := in.ALPN, in.DisableForFormats
	if alpn == nil {
		alpn = []string{}
	}
	if formats == nil {
		formats = []string{}
	}
	h, err := sqlcgen.New(tx).InsertHost(ctx, sqlcgen.InsertHostParams{BindingID: b.id, Remark: in.Remark, Priority: int32(in.Priority), Enabled: in.Enabled, AddressOverride: in.AddressOverride, PortOverride: override, SniOverride: in.SNIOverride, HostHeaderOverride: in.HostHeaderOverride, PathOverride: in.PathOverride, FingerprintOverride: in.FingerprintOverride, Alpn: alpn, AllowInsecure: in.AllowInsecure, SecurityLayer: in.SecurityLayer, DisableForFormats: formats, ServerDescription: in.ServerDescription, IsHidden: in.IsHidden})
	if err != nil {
		if refusal := AWGPortListenerRefusal(err); refusal != nil {
			return zero, refusal
		}
		return zero, errors.New("insert host failed")
	}
	hidden, err := w.deps.HiddenByNode(ctx, tx, b.node)
	if err != nil {
		return zero, errors.New("read host cascade failed")
	}
	if err = w.deps.EnqueueInboundSync(ctx, tx, b.node); err != nil {
		return zero, errors.New("enqueue host inbound sync failed")
	}
	return Host{ID: h.ID, BindingID: b.id, Remark: in.Remark, Priority: in.Priority, Enabled: in.Enabled, AddressOverride: in.AddressOverride, PortOverride: po, SNIOverride: in.SNIOverride, HostHeaderOverride: in.HostHeaderOverride, PathOverride: in.PathOverride, FingerprintOverride: in.FingerprintOverride, ALPN: alpn, AllowInsecure: in.AllowInsecure, SecurityLayer: in.SecurityLayer, DisableForFormats: formats, ServerDescription: in.ServerDescription, IsHidden: in.IsHidden, CreatedAt: httpjson.ISO(h.CreatedAt), UpdatedAt: httpjson.ISO(h.UpdatedAt), HiddenByCascade: hidden}, nil
}

type moveGate interface {
	CheckHostMovePort(context.Context, pgx.Tx, uuid.UUID, string, int32, string) error
}

func toHost(v sqlcgen.Host) Host {
	out := Host{ID: v.ID, BindingID: v.BindingID, Remark: v.Remark, Priority: int(v.Priority), Enabled: v.Enabled, AddressOverride: v.AddressOverride, SNIOverride: v.SniOverride, HostHeaderOverride: v.HostHeaderOverride, PathOverride: v.PathOverride, FingerprintOverride: v.FingerprintOverride, ALPN: v.Alpn, AllowInsecure: v.AllowInsecure, SecurityLayer: v.SecurityLayer, DisableForFormats: v.DisableForFormats, ServerDescription: v.ServerDescription, IsHidden: v.IsHidden, CreatedAt: httpjson.ISO(v.CreatedAt), UpdatedAt: httpjson.ISO(v.UpdatedAt)}
	if v.PortOverride != nil {
		x := int(*v.PortOverride)
		out.PortOverride = &x
	}
	if out.ALPN == nil {
		out.ALPN = []string{}
	}
	if out.DisableForFormats == nil {
		out.DisableForFormats = []string{}
	}
	return out
}
func applyHostFields(h *Host, v hostinput.Update) bool {
	touched := false
	for key := range v.Present {
		switch key {
		case "remark":
			h.Remark = v.Remark
		case "priority":
			h.Priority = v.Priority
		case "enabled":
			h.Enabled = v.Enabled
		case "addressOverride":
			h.AddressOverride = v.AddressOverride
		case "portOverride":
			h.PortOverride = v.PortOverride
		case "sniOverride":
			h.SNIOverride = v.SNIOverride
		case "hostHeaderOverride":
			h.HostHeaderOverride = v.HostHeaderOverride
		case "pathOverride":
			h.PathOverride = v.PathOverride
		case "fingerprintOverride":
			h.FingerprintOverride = v.FingerprintOverride
		case "alpn":
			h.ALPN = v.ALPN
		case "allowInsecure":
			h.AllowInsecure = v.AllowInsecure
		case "securityLayer":
			h.SecurityLayer = v.SecurityLayer
		case "disableForFormats":
			h.DisableForFormats = v.DisableForFormats
		case "serverDescription":
			h.ServerDescription = v.ServerDescription
		case "isHidden":
			h.IsHidden = v.IsHidden
		default:
			continue
		}
		touched = true
	}
	return touched
}

// lockHostScope orders host edits, removals and creates by profile, then node,
// before taking any binding/host row locks. A fresh statement sees a completed
// move of this host by a concurrent operator.
func lockHostScope(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID, raw string) (sqlcgen.HostProfileRow, string, error) {
	scope, err := q.HostEditScope(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlcgen.HostProfileRow{}, "", missing("Host", raw)
	}
	if err != nil {
		return sqlcgen.HostProfileRow{}, "", fmt.Errorf("read host scope: %w", err)
	}
	p, err := q.HostProfile(ctx, scope.ProfileID)
	if err != nil {
		return p, "", fmt.Errorf("lock host profile: %w", err)
	}
	name, err := q.LockHostScopeNode(ctx, scope.NodeID)
	if err != nil {
		return p, "", fmt.Errorf("lock host node: %w", err)
	}
	return p, name, nil
}
func (w *Writer) Update(ctx context.Context, id uuid.UUID, raw string, in hostinput.Update) (Host, error) {
	var result Host
	err := pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		p, node, err := lockHostScope(ctx, q, id, raw)
		if err != nil {
			return err
		}
		row, err := q.EditableHost(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return missing("Host", raw)
		}
		if err != nil {
			return fmt.Errorf("lock host edit: %w", err)
		}
		before := toHost(row.Host)
		out := before
		touched := applyHostFields(&out, in)
		cfg, err := readConfig(p.Config)
		if err != nil {
			return err
		}
		if err = checkSNI(p.Protocol, p.Engine, cfg, out.SNIOverride, out.SecurityLayer); err != nil {
			return err
		}
		public := row.PublicPort
		listen := row.Port
		moving := in.Port != nil && int(row.Port) != *in.Port
		if moving {
			listen = int32(*in.Port)
			mode := in.PortMove
			if mode == "" && in.ConfirmSharedPort {
				mode = "binding"
			}
			target, port, err := w.move(ctx, tx, p, row, node, listen, mode)
			if err != nil {
				return err
			}
			public = port
			out.BindingID = target
		}
		if public != nil {
			listen = *public
		}
		if (moving || in.Present["portOverride"]) && out.PortOverride != nil && *out.PortOverride == int(listen) {
			out.PortOverride = nil
			touched = true
		}
		// The operator's priority changes ordering only. Every other displayed field
		// is included in HOST_LINK_FIELDS or identifies the binding used by the link.
		before.Priority = out.Priority
		changed := !reflect.DeepEqual(before, out)
		var override *int32
		if out.PortOverride != nil {
			n := int32(*out.PortOverride)
			override = &n
		}
		updated, err := q.EditHost(ctx, sqlcgen.EditHostParams{ID: id, BindingID: out.BindingID, Remark: out.Remark, Priority: int32(out.Priority), Enabled: out.Enabled, AddressOverride: out.AddressOverride, PortOverride: override, SniOverride: out.SNIOverride, HostHeaderOverride: out.HostHeaderOverride, PathOverride: out.PathOverride, FingerprintOverride: out.FingerprintOverride, Alpn: out.ALPN, AllowInsecure: out.AllowInsecure, SecurityLayer: out.SecurityLayer, DisableForFormats: out.DisableForFormats, ServerDescription: out.ServerDescription, IsHidden: out.IsHidden, Touched: touched || changed, Changed: changed})
		if err != nil {
			return fmt.Errorf("store host edit: %w", err)
		}
		if out.BindingID != row.Host.BindingID {
			if err = q.RemoveEmptyHostBinding(ctx, row.Host.BindingID); err != nil {
				return fmt.Errorf("remove old empty binding: %w", err)
			}
		}
		out.UpdatedAt = httpjson.ISO(updated)
		out.HiddenByCascade, err = w.deps.HiddenByNode(ctx, tx, row.NodeID)
		if err != nil {
			return fmt.Errorf("read edited host visibility: %w", err)
		}
		if err = w.deps.EnqueueInboundSync(ctx, tx, row.NodeID); err != nil {
			return fmt.Errorf("schedule edited host: %w", err)
		}
		result = out
		return nil
	})
	if err != nil {
		if refusal := DedicatedNodeBindingRefusal(err); refusal != nil {
			return Host{}, refusal
		}
		if refusal := AWGPortListenerRefusal(err); refusal != nil {
			return Host{}, refusal
		}
		return Host{}, fmt.Errorf("update host: %w", err)
	}
	return result, nil
}
func (w *Writer) move(ctx context.Context, tx pgx.Tx, p sqlcgen.HostProfileRow, row sqlcgen.EditableHostRow, node string, port int32, mode string) (uuid.UUID, *int32, error) {
	q := sqlcgen.New(tx)
	split := false
	if mode != "binding" {
		dest, err := q.BindingAtPort(ctx, sqlcgen.BindingAtPortParams{ProfileID: row.ProfileID, NodeID: row.NodeID, Port: port})
		if err == nil {
			return dest.ID, dest.PublicPort, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, nil, fmt.Errorf("read move target: %w", err)
		}
		n, err := q.CountBindingHosts(ctx, row.Host.BindingID)
		if err != nil {
			return uuid.Nil, nil, fmt.Errorf("count hosts at source: %w", err)
		}
		split = n > 1
	}
	var cfg, over map[string]any
	if err := json.Unmarshal(p.Config, &cfg); err != nil {
		return uuid.Nil, nil, errors.New("invalid stored host profile")
	}
	if len(row.Overrides) > 0 {
		if err := json.Unmarshal(row.Overrides, &over); err != nil {
			return uuid.Nil, nil, errors.New("invalid binding overrides")
		}
	}
	if cfg == nil {
		cfg = map[string]any{}
	}
	merged := maps.Clone(cfg)
	maps.Copy(merged, over)
	singboxGate := func() error {
		if p.Protocol == "xray" && p.Engine != nil && *p.Engine == "singbox" {
			if f := fieldRefused(merged); f != "" {
				source := "config"
				if _, ok := over[f]; ok {
					source = "overrides"
				}
				return &Refusal{400, map[string]any{"error": "SINGBOX_XRAY_FAMILY", "message": "sing-box serves the xray family only as REALITY over raw with one server name; use the xray engine for TLS, none, self-steal, several server names, other transports and socket options", "path": []string{source, f}}}
			}
		}
		return nil
	}
	if err := CheckXHTTP(p.Protocol, cfg, over); err != nil {
		return uuid.Nil, nil, err
	}
	if !split {
		if err := singboxGate(); err != nil {
			return uuid.Nil, nil, err
		}
	}
	network, _ := merged["network"].(string)
	tr := transport(p.Protocol, network)
	socket := sqlcgen.BindingSocketOwnerParams{NodeID: row.NodeID, Port: port, Transport: tr}
	owner, err := q.BindingSocketOwner(ctx, socket)
	if err == nil {
		return uuid.Nil, nil, socketConflict(port, tr, node, owner)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, nil, fmt.Errorf("look up move socket: %w", err)
	}
	conflict := func() error {
		owner, e := q.BindingSocketOwner(ctx, socket)
		if e == nil {
			return socketConflict(port, tr, node, owner)
		}
		return socketConflict(port, tr, node, row.ProfileName)
	}
	if split {
		c := CoreProfile{Protocol: p.Protocol, Engine: p.Engine}
		if p.AwgProtocol != nil {
			v := int(*p.AwgProtocol)
			c.AWGProtocol = &v
		}
		if err := w.deps.CheckNewBinding(ctx, tx, row.NodeID, node, c, port, tr); err != nil {
			return uuid.Nil, nil, fmt.Errorf("check split listener: %w", err)
		}
		if err := singboxGate(); err != nil {
			return uuid.Nil, nil, err
		}
		held, err := q.OccupiedAdapters(ctx, sqlcgen.OccupiedAdaptersParams{NodeID: row.NodeID, Protocol: p.Protocol})
		if err != nil {
			return uuid.Nil, nil, fmt.Errorf("read split adapter slots: %w", err)
		}
		checked := p
		if p.Protocol == "mieru" || p.Protocol == "xray" {
			checked.Config, err = json.Marshal(merged)
			if err != nil {
				return uuid.Nil, nil, errors.New("invalid merged binding config")
			}
		}
		if err := catalogGates(node, row.ProfileID, checked, held); err != nil {
			return uuid.Nil, nil, err
		}
		target, err := q.SplitHostBinding(ctx, sqlcgen.SplitHostBindingParams{Source: row.Host.BindingID, Port: port, Transport: tr})
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, nil, conflict()
		}
		if err != nil {
			return uuid.Nil, nil, fmt.Errorf("split host listener: %w", err)
		}
		return target, nil, nil
	}
	gate, ok := w.deps.(moveGate)
	if !ok {
		return uuid.Nil, nil, errors.New("port ownership check missing")
	}
	if err := gate.CheckHostMovePort(ctx, tx, row.NodeID, node, port, tr); err != nil {
		return uuid.Nil, nil, fmt.Errorf("check destination port: %w", err)
	}
	err = pgx.BeginFunc(ctx, tx, func(sub pgx.Tx) error {
		return sqlcgen.New(sub).MoveHostBinding(ctx, sqlcgen.MoveHostBindingParams{ID: row.Host.BindingID, Port: port, Transport: tr})
	})
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" && pe.ConstraintName == "profile_node_bindings_node_id_port_transport_key" {
			return uuid.Nil, nil, conflict()
		}
		return uuid.Nil, nil, fmt.Errorf("move binding port: %w", err)
	}
	pub := row.PublicPort
	if pub != nil && *pub == row.Port {
		pub = nil
	}
	return row.Host.BindingID, pub, nil
}

// Delete removes the listener binding only when no other host uses it.
func (w *Writer) Delete(ctx context.Context, id uuid.UUID, raw string) error {
	err := pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		if _, _, scopeErr := lockHostScope(ctx, q, id, raw); scopeErr != nil {
			return scopeErr
		}
		row, err := q.LockHostForRemoval(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return missing("Host", raw)
		}
		if err != nil {
			return fmt.Errorf("lock host for removal: %w", err)
		}
		if err = catalog.CheckHostRemoval(ctx, tx, id); err != nil {
			var refusal *kernel.Refusal
			if errors.As(err, &refusal) {
				answer := httpjson.Refused(409, refusal)
				return &Refusal{Status: answer.Status, Body: answer.Body}
			}
			return fmt.Errorf("check host selections: %w", err)
		}
		if err = q.RemoveHost(ctx, id); err != nil {
			return fmt.Errorf("remove host: %w", err)
		}
		if err = q.RemoveEmptyHostBinding(ctx, row.BindingID); err != nil {
			return fmt.Errorf("remove unused binding: %w", err)
		}
		if err = w.deps.EnqueueInboundSync(ctx, tx, row.NodeID); err != nil {
			return fmt.Errorf("schedule host removal: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("delete host: %w", err)
	}
	return nil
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
	q := sqlcgen.New(tx)
	if receipt, ok, lookupErr := lookupBulkReceipt(ctx, q, actor, hash); lookupErr != nil {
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
	if inserted, err := insertBulkReceipt(ctx, q, actor, hash, digest, []BulkResult{}); err != nil {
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
	if err := completeBulkReceipt(ctx, q, actor, hash, results); err != nil {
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

var errBulkReceiptContended = errors.New("bulk receipt claimed by another transaction")

func retryableBulkTx(err error) bool {
	var pgErr *pgconn.PgError
	return errors.Is(err, errBulkReceiptContended) || errors.As(err, &pgErr) && (pgErr.Code == "40001" || pgErr.Code == "40P01")
}

type bulkReceipt struct {
	Digest  string
	Results []BulkResult
}

func lookupBulkReceipt(ctx context.Context, q *sqlcgen.Queries, actor, key string) (bulkReceipt, bool, error) {
	row, err := q.LockBulkReceipt(ctx, sqlcgen.LockBulkReceiptParams{ActorKey: actor, RequestKey: key})
	if errors.Is(err, pgx.ErrNoRows) {
		return bulkReceipt{}, false, nil
	}
	if err != nil {
		return bulkReceipt{}, false, fmt.Errorf("lock stored bulk receipt: %w", err)
	}
	if time.Since(row.CreatedAt) > 24*time.Hour {
		err := q.DeleteBulkReceipt(ctx, sqlcgen.DeleteBulkReceiptParams{ActorKey: actor, RequestKey: key})
		if err != nil {
			return bulkReceipt{}, false, fmt.Errorf("delete expired bulk receipt: %w", err)
		}
		return bulkReceipt{}, false, nil
	}
	var results []BulkResult
	if err := json.Unmarshal(row.Result, &results); err != nil {
		return bulkReceipt{}, false, fmt.Errorf("decode bulk receipt result: %w", err)
	}
	return bulkReceipt{Digest: row.Digest, Results: results}, true, nil
}

func insertBulkReceipt(ctx context.Context, q *sqlcgen.Queries, actor, key, digest string, results []BulkResult) (bool, error) {
	raw, err := json.Marshal(results)
	if err != nil {
		return false, fmt.Errorf("encode reserved bulk results: %w", err)
	}
	inserted, err := q.InsertBulkReceipt(ctx, sqlcgen.InsertBulkReceiptParams{
		ActorKey: actor, RequestKey: key, Digest: digest, Result: raw,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("insert bulk receipt: %w", err)
	}
	return inserted, nil
}

func completeBulkReceipt(ctx context.Context, q *sqlcgen.Queries, actor, key string, results []BulkResult) error {
	raw, err := json.Marshal(results)
	if err != nil {
		return fmt.Errorf("encode bulk result: %w", err)
	}
	count, err := q.CompleteBulkReceipt(ctx, sqlcgen.CompleteBulkReceiptParams{
		ActorKey: actor, RequestKey: key, Result: raw,
	})
	if err != nil {
		return fmt.Errorf("save bulk result: %w", err)
	}
	if count != 1 {
		return errors.New("missing reserved bulk receipt")
	}
	return nil
}
