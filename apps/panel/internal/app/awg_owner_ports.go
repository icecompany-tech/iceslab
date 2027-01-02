package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/awgprofile"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	"github.com/jackc/pgx/v5"
)

// Unlike the legacy owner calls, a router export always requires the
// exact binding, generation and both revisions. No target address is input.
func (e AWGOwnerEndpoint) parseRouterRequest(raw []byte) (awgdevices.OwnerIssue, int64, int) {
	fields, ok := strictOperatorFields(raw, 12)
	binding, valid := parseAWGOwnerUUID(fields["bindingId"])
	var generation int
	var delivery, revision int64
	if !ok || !valid || json.Unmarshal(fields["generation"], &generation) != nil || generation != 1 && generation != 3 ||
		json.Unmarshal(fields["deliveryRevision"], &delivery) != nil || delivery <= 0 ||
		json.Unmarshal(fields["expectedRevision"], &revision) != nil || revision <= 0 {
		return awgdevices.OwnerIssue{}, 0, 400
	}
	if binding != e.Target.BindingID || (generation == 3) != e.Generation3 {
		return awgdevices.OwnerIssue{}, 0, 409
	}
	for _, name := range []string{"bindingId", "generation", "deliveryRevision", "expectedRevision"} {
		delete(fields, name)
	}
	issue, ok := parseOwnerIssueFields(fields, e.ProfileID)
	if !ok {
		return awgdevices.OwnerIssue{}, 0, 400
	}
	issue.Generation3 = e.Generation3
	issue.ExpectedRevision = revision
	return issue, delivery, 0
}

// Reject future timestamps before doing arithmetic with untrusted seconds.
func routerApprovalDeadline(issued int64, now time.Time) (time.Time, bool) {
	if issued <= 0 || issued > now.Unix() || issued <= now.Unix()-60 {
		return time.Time{}, false
	}
	return minPortDeadline(now.Add(3*time.Second), time.Unix(issued+60, 0)), true
}

func (e AWGOwnerEndpoint) serveRouterPorts(w http.ResponseWriter, r *http.Request, raw []byte) {
	issue, delivery, status := e.parseRouterRequest(raw)
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	deadline, ok := routerApprovalDeadline(issue.IssuedAt, time.Now())
	if !ok {
		w.WriteHeader(http.StatusConflict)
		return
	}
	ctx, stop := context.WithDeadline(r.Context(), deadline)
	defer stop()
	params, err := e.routerPorts(ctx, issue, delivery)
	if err != nil || ctx.Err() != nil || !params.ValidAt(time.Now()) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	body, err := json.Marshal(params)
	now := time.Now()
	if err != nil || len(body) > 64<<10 || ctx.Err() != nil || !now.Before(deadline) || now.Unix() < issue.IssuedAt || !params.ValidAt(now) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func (e AWGOwnerEndpoint) routerPorts(ctx context.Context, o awgdevices.OwnerIssue, delivery int64) (awgprofile.PortReply, error) {
	var before []awgports.RouterGrant
	var checks []fleet.LeaseTargetCheck
	var reply awgprofile.PortReply
	if e.portPool == nil || o.ProfileID != e.ProfileID || o.Generation3 != e.Generation3 || o.DeviceID == uuid.Nil {
		return reply, awgports.ErrChanged
	}
	snapshot := func(tx pgx.Tx) error {
		locked, err := productaccess.TryLock(ctx, tx)
		if err != nil || !locked {
			return awgports.ErrChanged
		}
		rows, err := awgports.LockRouterGrants(ctx, tx, o.DeviceID)
		if err != nil {
			return fmt.Errorf("lock AWG router grants: %w", err)
		}
		first := rows[0]
		ref, err := lockDevicePortAccess(ctx, tx, first.Request)
		if err != nil || ref.Identity != o.Identity || ref.Target != e.Target || ref.DeviceRevision != o.ExpectedRevision || ref.DeliveryRevision != delivery {
			return awgports.ErrChanged
		}
		link, err := peerLink(ref.Identity)
		if err != nil {
			return err
		}
		if before != nil && (!slices.Equal(before, rows) || len(checks) != len(rows)) {
			return awgports.ErrChanged
		}
		out := awgprofile.PortReply{OperationID: o.OperationID, DeviceID: o.DeviceID, BindingID: ref.BindingID, Generation: 1, Revision: ref.DeviceRevision, DeliveryRevision: delivery, ExternalIP: first.Proof.PublicIP, ValidUntil: first.Proof.RouteDeadline.Unix(), TrustedLANOnly: true}
		if e.Generation3 {
			out.Generation = 3
		}
		for i, row := range rows {
			r := row.Request
			if row.Proof != first.Proof || row.Proof.LinkID != link || r.DeviceRevision != ref.DeviceRevision || r.DeliveryRevision != delivery || row.Generation != first.Generation || row.RouteDigest != first.RouteDigest {
				return awgports.ErrChanged
			}
			if err = row.CheckAuthority(ctx, tx, func(ctx context.Context, tx pgx.Tx, now time.Time) (awgports.Proof, error) {
				return authorizeAWGPorts(ctx, tx, link, ref, r, now)
			}); err != nil {
				return fmt.Errorf("check AWG port authority: %w", err)
			}
			if before != nil {
				if err = checks[i](ctx, fleet.NewNodes(tx)); err != nil {
					return err
				}
			}
			out.Ranges = append(out.Ranges, awgprofile.RouterRange{Transport: r.Transport, First: uint16(r.First), Last: uint16(r.Last), PeerFirst: uint16(r.PeerFirst)})
		}
		if !out.ValidAt(time.Now()) {
			return awgports.ErrChanged
		}
		if err = o.CheckPortOwner(ctx, tx, ref, before == nil); err != nil {
			return fmt.Errorf("check AWG port owner: %w", err)
		}
		if before == nil {
			before = rows
		} else {
			apps := make([]awgports.Application, len(rows))
			for i := range rows {
				apps[i] = rows[i].Application
			}
			if err = recheckAWGPortPermit(ctx, tx, apps...); err != nil {
				return err
			}
			reply = out
		}
		return nil
	}
	opts := pgx.TxOptions{IsoLevel: pgx.ReadCommitted}
	if err := pgx.BeginTxFunc(ctx, e.portPool, opts, snapshot); err != nil {
		return awgprofile.PortReply{}, fmt.Errorf("snapshot AWG router ports: %w", err)
	}
	// Run the first round without holding database locks. A delayed
	// positive response cannot replace the final transaction's check.
	transport := fleet.NewUserTransport(fleet.NewNodes(e.portPool))
	defer transport.CloseIdleConnections()
	for _, row := range before {
		verify, err := transport.CheckPortPermit(ctx, row.Proof.ExitNodeID, row.Generation, row.Installation, row.Request.ID, row.CleanupScope(), row.Intent, row.Leaf)
		if err != nil || verify == nil {
			return awgprofile.PortReply{}, awgports.ErrChanged
		}
		checks = append(checks, verify)
	}
	if err := pgx.BeginTxFunc(ctx, e.portPool, opts, snapshot); err != nil {
		return awgprofile.PortReply{}, fmt.Errorf("recheck AWG router ports: %w", err)
	}
	return reply, nil
}
