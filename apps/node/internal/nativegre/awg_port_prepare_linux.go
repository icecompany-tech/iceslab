package nativegre

import (
	"context"
	"maps"
	"net/netip"
	"reflect"
	"syscall"

	"github.com/icecompany-tech/iceslab/apps/node/internal/awgports"
)

// AWGPortAuthority resolves one current reservation and its trusted compiled
// drawing. The issuer must verify the device, grant, route and exit lease
// on each call. Neither output may be formed from unchecked request fields.
type AWGPortAuthority func(context.Context, awgports.ReservationRef) (awgports.Reservation, Drawing, error)

// PrepareAWGPort is a read-only check for a publication on this recovered
// exit. A later writer must acquire its own authority and check again.
func (r *RecoveredExecutor) PrepareAWGPort(ctx context.Context, ref awgports.ReservationRef, resolve AWGPortAuthority) error {
	observe, err := r.awgPortObserver(resolve)
	if err != nil {
		return err
	}
	return awgports.PrepareAWGPort(ctx, ref, observe)
}

// ClaimAWGPort holds local sockets for one currently authorized exit. The
// caller must close the claim on withdrawal. No forwarding rules are changed.
func (r *RecoveredExecutor) ClaimAWGPort(ctx context.Context, ref awgports.ReservationRef, resolve AWGPortAuthority) (*awgports.PortClaim, error) {
	observe, err := r.awgPortObserver(resolve)
	if err != nil {
		return nil, err
	}
	return awgports.ClaimAWGPort(ctx, ref, observe)
}

func (r *RecoveredExecutor) awgPortBackend() (*LinuxNetlink, *LinuxNFTFence, error) {
	if r == nil || r.Executor == nil || r.journal == nil ||
		r.Executor.journal != r.journal || r.Executor.now == nil {
		return nil, nil, ErrNativeGREUnready
	}
	b, ok := r.Executor.netlink.(*LinuxNetlink)
	f, hasFence := r.fence.(*LinuxNFTFence)
	if !ok || b == nil || b.routes == nil || b.links == nil ||
		!hasFence || f == nil || f != r.Executor.fence || f.local != b.routes.local ||
		f.id != b.routes.id || f.id != r.journal.id || f.local != r.Executor.local ||
		b.links.local != f.local || b.links.id != f.id {
		return nil, nil, ErrNativeGREUnready
	}
	return b, f, nil
}

func (r *RecoveredExecutor) awgPortObserver(resolve AWGPortAuthority) (awgports.ObserveExit, error) {
	b, f, err := r.awgPortBackend()
	if err != nil || resolve == nil {
		return nil, ErrNativeGREUnready
	}
	return func(ctx context.Context, key awgports.ReservationRef) (awgports.ExitObservation, error) {
		reservation, drawing, err := resolve(ctx, key)
		if err != nil {
			return awgports.ExitObservation{}, err
		}
		return r.observeAWGPortExit(ctx, b.routes, f, key, reservation, copyProbeDrawing(drawing))
	}, nil
}

func (r *RecoveredExecutor) observeAWGPortExit(ctx context.Context, routes *LinuxRPDB, f *LinuxNFTFence,
	ref awgports.ReservationRef, reservation awgports.Reservation, drawing Drawing,
) (awgports.ExitObservation, error) {
	var empty awgports.ExitObservation
	plan := cloneNFTPlan(drawing.Fence)
	owner := plan.Owner
	if reservation.Ref != ref || owner.Side != ExitSide || plan.Side != ExitSide || len(plan.Policies) != 1 ||
		!coherentInventoryDrawing(drawing) || !f.validPlan(plan) || reservation.LocalIP != plan.Policies[0].SNAT ||
		plan.Policies[0].Source != netip.PrefixFrom(reservation.PeerIP, 32) {
		return empty, ErrNativeGREConflict
	}
	record, err := r.inventoryRecord(ctx, plan, Active)
	if err != nil {
		return empty, err
	}
	if record.Projection == "" || record.RouteACK == "" || !record.ProbeFence.valid() {
		return empty, ErrNativeGREUnready
	}
	witness, err := f.awgPortOpenWitness(ctx, plan)
	if err != nil {
		return empty, err
	}
	if record.ProbeFence.InterfaceIndex != witness.index {
		return empty, ErrNativeGREConflict
	}
	raw, err := encodeProjection(drawing.Netlink)
	if err != nil || raw != record.Projection {
		return empty, ErrNativeGREConflict
	}
	if err := routes.runWithReceipt(ctx, drawing.Netlink, witness.index, RPDBCheck, nil, record.RouteACK); err != nil {
		return empty, err
	}
	// The RPDB authority can consult the fence. Never hold the nft mutex
	// across that acquisition, and recheck the exact open table afterwards.
	if err := r.checkAWGPortSnapshot(ctx, f, plan, witness, record); err != nil {
		return empty, err
	}
	name, err := readAWGPortUplink(ctx, owner.Namespace, plan.ExitUplink, reservation.LocalIP)
	if err != nil {
		return empty, err
	}
	if err := r.checkAWGPortSnapshot(ctx, f, plan, witness, record); err != nil {
		return empty, err
	}
	return awgports.ExitObservation{
		Reservation: reservation, Namespace: owner.Namespace, NodeID: owner.NodeID, Generation: owner.Generation,
		LinkID: owner.LinkID, AttemptID: owner.AttemptID, RouteRevision: owner.Revision, PlanDigest: owner.Digest,
		RouteUntil: plan.ValidUntil, TableHandle: witness.handle, TunnelIndex: witness.index, Uplink: plan.ExitUplink,
		UplinkName: name, PeerSelector: plan.Policies[0].Source, SNAT: plan.Policies[0].SNAT,
	}, ctx.Err()
}

func (r *RecoveredExecutor) checkAWGPortSnapshot(ctx context.Context, f *LinuxNFTFence, plan FencePlan, witness inventoryWitness, record Record) error {
	confirmed, err := f.awgPortOpenWitness(ctx, plan)
	if err != nil {
		return err
	}
	after, err := r.inventoryRecord(ctx, plan, Active)
	if err != nil {
		return err
	}
	if confirmed != witness || record != after {
		return ErrNativeGREConflict
	}
	return ctx.Err()
}

func (f *LinuxNFTFence) awgPortOpenWitness(ctx context.Context, plan FencePlan) (inventoryWitness, error) {
	if err := ctx.Err(); err != nil {
		return inventoryWitness{}, err
	}
	if !f.mu.TryLock() {
		return inventoryWitness{}, ErrNativeGREUnready
	}
	defer f.mu.Unlock()
	current, err := f.lookup(ctx, plan.Owner.Slot)
	if err != nil {
		return inventoryWitness{}, err
	}
	if current.handle == 0 || !reflect.DeepEqual(current.capsule.Plan, plan) {
		return inventoryWitness{}, ErrNativeGREConflict
	}
	if err := f.checkOpen(ctx, current); err != nil {
		return inventoryWitness{}, err
	}
	return inventoryWitness{handle: current.handle, index: current.capsule.IfIndex}, ctx.Err()
}

func readAWGPortUplink(ctx context.Context, namespace uint64, index int, ip netip.Addr) (string, error) {
	r, err := openGRENetlink(ctx, namespace)
	if err != nil {
		return "", err
	}
	defer r.close()
	kernel := rpdbKernel{r}
	dump := func(ctx context.Context, request, reply uint16, body []byte) ([][]byte, error) {
		if _, err := kernel.sendRPDB(ctx, request, syscall.NLM_F_DUMP, body); err != nil {
			return nil, greReadError(err)
		}
		return r.receive(ctx, reply, true)
	}
	links, err := dumpInventoryLinks(ctx, dump)
	if err != nil {
		return "", err
	}
	req := make([]byte, syscall.SizeofIfAddrmsg)
	req[0] = syscall.AF_INET
	rows, err := dump(ctx, syscall.RTM_GETADDR, syscall.RTM_NEWADDR, req)
	if err != nil {
		return "", err
	}
	if err := attachInventoryAddresses(rows, links); err != nil {
		return "", err
	}
	confirmed, err := dumpInventoryLinks(ctx, dump)
	if err != nil {
		return "", err
	}
	if !maps.EqualFunc(links, confirmed, sameInventoryLink) {
		return "", ErrNativeGREConflict
	}
	var name string
	for _, link := range links {
		for _, address := range link.addresses {
			if address.local != ip {
				continue
			}
			if name != "" || link.index != index || !inventorySNATCandidate(link, address) {
				return "", ErrNativeGREConflict
			}
			name = link.name
		}
	}
	if name == "" {
		return "", ErrNativeGREUnready
	}
	return name, ctx.Err()
}
