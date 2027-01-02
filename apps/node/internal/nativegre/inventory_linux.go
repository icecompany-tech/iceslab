package nativegre

import (
	"context"
	"encoding/json"
	"math"
	"net/netip"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/google/uuid"
)

const InventoryNFTBinary = "/usr/sbin/nft"

// LinuxInventory never authorizes traffic. Without a recovered runtime,
// every object is occupied, including objects with an IceSLab marker.
type LinuxInventory struct {
	verifier  *inventoryVerifier
	partition func(context.Context, []inventoryOwner, *LinuxNFTFence) ([]NativeGRELocalResources, []nftSnapshot, error)
	local     Endpoint
	gate      chan struct{}
	revision  uint64
	read      func(context.Context) (NativeGRELocalResources, error)
	now       func() time.Time
}

func TrustedInventoryBinary() bool {
	info, err := os.Lstat(InventoryNFTBinary)
	return err == nil && trustedNFTExecutable(info)
}

func NewLinuxInventory(nodeID uuid.UUID) (*LinuxInventory, error) {
	if nodeID == uuid.Nil {
		return nil, ErrNativeGREInvalid
	}
	var stat syscall.Stat_t
	if syscall.Stat("/proc/self/ns/net", &stat) != nil || stat.Ino == 0 {
		return nil, ErrNativeGREUnready
	}
	unlock, err := lockLinuxNetworkNamespace(stat.Ino)
	if err != nil {
		return nil, err
	}
	defer unlock()
	// This privileged command is not selected by a request, PATH or an
	// executable name supplied in an installation payload.
	// The startup gate verifies the fixed binary before entering this
	// read-only path. No command driver escapes to the recovery backend.
	nft := &LinuxNFTCommand{binary: InventoryNFTBinary, namespace: stat.Ino}
	generation, err := uuid.NewRandom()
	if err != nil {
		return nil, ErrNativeGREUnready
	}
	return &LinuxInventory{
		local: Endpoint{Namespace: stat.Ino, NodeID: nodeID, Generation: generation},
		gate:  make(chan struct{}, 1), now: time.Now, read: nft.inventoryResources,
	}, nil
}

func (n *LinuxNFTCommand) inventoryResources(ctx context.Context) (NativeGRELocalResources, error) {
	var empty NativeGRELocalResources
	r, err := openGRENetlink(ctx, n.namespace)
	if err != nil {
		return empty, err
	}
	defer r.close()
	links, err := readInventoryLinks(ctx, r)
	if err != nil {
		return empty, err
	}
	routing, err := readInventoryRoutes(ctx, r)
	if err != nil {
		return empty, err
	}
	nat, verified, err := n.inventoryNAT(ctx)
	if err != nil {
		return empty, err
	}
	links.Tables, links.Priorities, links.Routes = routing.Tables, routing.Priorities, routing.Routes
	links.SNAT = append([]netip.Addr{}, nat...)
	// A foreign NAT rule may also select traffic intended for a different
	// IP. A read-only dump does not establish disjoint packet selectors.
	if !verified || len(nat) != 0 {
		links.AssignedSNAT = []netip.Addr{}
	}
	return links, nil
}

func (s *LinuxInventory) Snapshot(ctx context.Context) (NativeGREInventory, error) {
	var empty NativeGREInventory
	if s == nil || s.read == nil || s.gate == nil {
		return empty, ErrNativeGREUnready
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	case <-ctx.Done():
		return empty, ctx.Err()
	}
	if s.revision >= math.MaxInt64 || ctx.Err() != nil {
		return empty, ErrNativeGREUnready
	}
	unlock, err := lockLinuxNetworkNamespace(s.local.Namespace)
	if err != nil {
		return empty, err
	}
	defer unlock()
	at := s.now().UTC()
	first, claims, retained, err := s.observe(ctx)
	if err != nil {
		return empty, err
	}
	first.NodeID = s.local.NodeID
	snap := NativeGREInventory{Schema: NativeGREInventorySchema, NodeID: s.local.NodeID, Generation: s.local.Generation,
		ObservedAt: at, Revision: strconv.FormatUint(s.revision+1, 10), Resources: first, Managed: claims, Retained: retained}
	if err := snap.Validate(s.local.NodeID, s.now().UTC()); err != nil {
		return empty, err
	}
	body, err := json.Marshal(snap)
	if err != nil || len(body) > NativeGREInventoryMaxBytes || ctx.Err() != nil {
		return empty, ErrNativeGREUnready
	}
	s.revision++
	return snap, nil
}
