package hostcreate

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostinput"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Dependencies supplies Fleet and Topology decisions and the transactional queue.
// NodeName locks the live node for update until commit. CheckNewBinding checks
// external port owners, core compatibility and reported engines, in this order.
type Dependencies interface {
	NodeName(context.Context, pgx.Tx, uuid.UUID) (string, bool, error)
	CheckCore(context.Context, pgx.Tx, uuid.UUID, CoreProfile) error
	CheckNewBinding(context.Context, pgx.Tx, uuid.UUID, string, CoreProfile, int32, string) error
	HiddenByNode(context.Context, pgx.Tx, uuid.UUID) (*Hiding, error)
	EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error
}
type Writer struct {
	pool *pgxpool.Pool
	deps Dependencies
}

func NewWriter(pool *pgxpool.Pool, deps Dependencies) *Writer { return &Writer{pool, deps} }

type plan struct {
	id, node uuid.UUID
	port     int32
	public   *int32
	protocol string
	engine   *string
	cfg      config
}

func parsed(s *string) (uuid.UUID, error) {
	if s != nil {
		if id, err := uuid.Parse(*s); err == nil {
			return id, nil
		}
	}
	return uuid.Nil, errors.New("invalid host reference")
}

func (w *Writer) resolve(ctx context.Context, tx pgx.Tx, in hostinput.Create) (plan, error) {
	var b plan
	q := sqlcgen.New(tx)
	if in.BindingID != nil {
		id, err := parsed(in.BindingID)
		if err != nil {
			return b, err
		}
		row, err := q.HostBinding(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return b, missing("Binding", *in.BindingID)
		}
		if err != nil {
			return b, errors.New("read host binding failed")
		}
		cfg, err := readConfig(row.Config)
		if err != nil {
			return b, err
		}
		return plan{row.ID, row.NodeID, row.Port, row.PublicPort, row.Protocol, row.Engine, cfg}, nil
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
	b.port = int32(*in.Port)
	b.protocol, b.engine = p.Protocol, p.Engine
	b.cfg, err = readConfig(p.Config)
	if err != nil {
		return b, err
	}
	core := CoreProfile{Protocol: p.Protocol, Engine: p.Engine}
	if p.AwgProtocol != nil {
		v := int(*p.AwgProtocol)
		core.AWGProtocol = &v
	}
	args := sqlcgen.BindingAtPortParams{ProfileID: pid, NodeID: b.node, Port: b.port}
	existing, err := q.BindingAtPort(ctx, args)
	if err == nil {
		b.id, b.public = existing.ID, existing.PublicPort
		if err = w.deps.CheckCore(ctx, tx, b.node, core); err != nil {
			return b, fmt.Errorf("host binding core: %w", err)
		}
		return b, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return b, errors.New("read profile port failed")
	}
	tr := transport(p.Protocol, b.cfg.Network)
	socket := sqlcgen.BindingSocketOwnerParams{NodeID: b.node, Port: b.port, Transport: tr}
	owner, err := q.BindingSocketOwner(ctx, socket)
	if err == nil {
		return b, socketConflict(b.port, tr, node, owner)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return b, errors.New("read socket owner failed")
	}
	if err = w.deps.CheckNewBinding(ctx, tx, b.node, node, core, b.port, tr); err != nil {
		return b, fmt.Errorf("new host binding refused: %w", err)
	}
	held, err := q.OccupiedAdapters(ctx, sqlcgen.OccupiedAdaptersParams{NodeID: b.node, Protocol: p.Protocol})
	if err != nil {
		return b, errors.New("read occupied adapters failed")
	}
	if err = catalogGates(node, pid, p, held); err != nil {
		return b, err
	}
	if err = checkSNI(b.protocol, b.engine, b.cfg, in.SNIOverride, in.SecurityLayer); err != nil {
		return b, err
	}
	b.id, err = q.InsertHostBinding(ctx, sqlcgen.InsertHostBindingParams{ProfileID: pid, NodeID: b.node, Port: b.port, Transport: tr})
	if errors.Is(err, pgx.ErrNoRows) {
		// A writer outside this service may have claimed the socket since preflight.
		winner, e := q.BindingAtPort(ctx, args)
		if e == nil {
			b.id, b.public = winner.ID, winner.PublicPort
			return b, nil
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
	b, err := w.resolve(ctx, tx, in)
	if err != nil {
		return zero, err
	}
	if err = checkSNI(b.protocol, b.engine, b.cfg, in.SNIOverride, in.SecurityLayer); err != nil {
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
		return zero, errors.New("insert host failed")
	}
	hidden, err := w.deps.HiddenByNode(ctx, tx, b.node)
	if err != nil {
		return zero, errors.New("read host cascade failed")
	}
	if err = w.deps.EnqueueInboundSync(ctx, tx, b.node); err != nil {
		return zero, errors.New("enqueue host inbound sync failed")
	}
	if err = tx.Commit(ctx); err != nil {
		return zero, errors.New("commit host creation failed")
	}
	return Host{ID: h.ID, BindingID: b.id, Remark: in.Remark, Priority: in.Priority, Enabled: in.Enabled, AddressOverride: in.AddressOverride, PortOverride: po, SNIOverride: in.SNIOverride, HostHeaderOverride: in.HostHeaderOverride, PathOverride: in.PathOverride, FingerprintOverride: in.FingerprintOverride, ALPN: alpn, AllowInsecure: in.AllowInsecure, SecurityLayer: in.SecurityLayer, DisableForFormats: formats, ServerDescription: in.ServerDescription, IsHidden: in.IsHidden, CreatedAt: httpjson.ISO(h.CreatedAt), UpdatedAt: httpjson.ISO(h.UpdatedAt), HiddenByCascade: hidden}, nil
}
