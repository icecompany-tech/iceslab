package awgports

import (
	"encoding/hex"
	"fmt"
	"github.com/google/uuid"
	"net/netip"
	"time"
)

// No caller-controlled interfaces, kernel handles, filesystem paths or nft text.
type InstallCommand struct {
	Node         uuid.UUID  `json:"node"`
	Generation   uuid.UUID  `json:"generation"`
	Installation uuid.UUID  `json:"installation"`
	Reservation  uuid.UUID  `json:"reservation"`
	Version      int64      `json:"version"`
	Device       uuid.UUID  `json:"device"`
	Lease        uuid.UUID  `json:"lease"`
	LeaseVersion int64      `json:"leaseVersion"`
	Local        netip.Addr `json:"local"`
	Peer         netip.Addr `json:"peer"`
	Transport    string     `json:"transport"`
	First        uint16     `json:"first"`
	Last         uint16     `json:"last"`
	PeerFirst    uint16     `json:"peerFirst"`
	Link         uuid.UUID  `json:"link"`
	Attempt      uuid.UUID  `json:"attempt"`
	Revision     uint64     `json:"revision"`
	Plan         string     `json:"plan"`
	Until        int64      `json:"until"`
	Scope        string     `json:"scope"`
	Intent       string     `json:"intent,omitempty"`
	ArmBeforeMS  int64      `json:"armBeforeMs,omitempty"`
	CommitOf     uuid.UUID  `json:"commitOf,omitzero"`
	OpenOf       uuid.UUID  `json:"openOf,omitzero"`
	Nonce        uuid.UUID  `json:"nonce"`
}

func (q InstallCommand) Mapping() [32]byte {
	b, err := hex.DecodeString(q.Plan)
	if err != nil || len(b) != 32 || [32]byte(b) == [32]byte{} || hex.EncodeToString(b) != q.Plan {
		return [32]byte{}
	}
	return MappingDigest(q.Reservation, q.Version, q.Device, q.Lease, q.LeaseVersion, q.Local.String(), q.Peer.String(), q.Transport, q.First, q.Last, q.PeerFirst, q.Link, q.Attempt, q.Revision, [32]byte(b), q.Until)
}
func (q InstallCommand) Valid(arm bool) bool {
	for _, id := range []uuid.UUID{q.Node, q.Generation, q.Installation, q.Reservation, q.Device, q.Lease, q.Link, q.Attempt, q.Nonce} {
		if id == uuid.Nil {
			return false
		}
	}
	hash := q.Mapping()
	validIP := func(a netip.Addr) bool { return a.Is4() && a.IsGlobalUnicast() && a.As4()[0] > 0 && a.As4()[0] < 240 }
	if q.Version != 2 || q.LeaseVersion <= 0 || q.Revision == 0 || q.Revision > 1<<63-1 || hash == [32]byte{} || q.Scope != fmt.Sprintf("%x", hash) ||
		!validIP(q.Local) || !validIP(q.Peer) || q.Local == q.Peer || q.Transport != "tcp" && q.Transport != "udp" ||
		q.First == 0 || q.Last < q.First || q.PeerFirst == 0 || int(q.PeerFirst)+int(q.Last)-int(q.First) > 65535 || q.Until <= time.Now().Add(500*time.Millisecond).Unix() {
		return false
	}
	if !arm {
		return q.Intent == "" && q.ArmBeforeMS == 0 && q.CommitOf == uuid.Nil && q.OpenOf == uuid.Nil
	}
	now := time.Now()
	if q.OpenOf != uuid.Nil && (q.CommitOf == uuid.Nil || q.OpenOf == q.CommitOf || q.OpenOf == q.Nonce) {
		return false
	}
	if q.CommitOf == q.Nonce || q.ArmBeforeMS <= now.UnixMilli() || q.ArmBeforeMS > now.Add(1250*time.Millisecond).UnixMilli() || time.UnixMilli(q.ArmBeforeMS).After(time.Unix(q.Until, 0)) {
		return false
	}
	b, err := hex.DecodeString(q.Intent)
	return err == nil && len(b) == 32 && [32]byte(b) != [32]byte{} && hex.EncodeToString(b) == q.Intent
}
