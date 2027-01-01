package awgports

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"syscall"
	"time"

	"github.com/google/uuid"
)

// Built from the locked, controller-pinned journal only. No caller-supplied
// table names, nft text, activations or conntrack deletions are supported.
type dnatChange struct {
	rows          []dnatIntent
	cancelPending bool
	attempt       uuid.UUID // nil closes the gate; a durable ticket retires the hooks
}

type dnatPacket struct {
	data    []byte
	seq     uint32
	pending map[uint32]int
}

func nftAttr(dst []byte, kind uint16, data []byte) []byte {
	dst = binary.NativeEndian.AppendUint16(dst, uint16(len(data)+4))
	dst = binary.NativeEndian.AppendUint16(dst, kind)
	dst = append(dst, data...)
	for len(dst)%4 != 0 {
		dst = append(dst, 0)
	}
	return dst
}

func (p *dnatPacket) message(kind, flags uint16, attrs []byte) {
	start := len(p.data)
	p.seq++
	if flags&syscall.NLM_F_ACK != 0 {
		p.pending[p.seq] = start
	}
	order := binary.NativeEndian
	p.data = order.AppendUint32(p.data, uint32(20+len(attrs)))
	p.data = order.AppendUint16(p.data, kind)
	p.data = order.AppendUint16(p.data, syscall.NLM_F_REQUEST|flags)
	p.data = order.AppendUint32(p.data, p.seq)
	p.data = order.AppendUint32(p.data, 0)
	if kind < 0x100 { // nfgenmsg.res_id = NFNL_SUBSYS_NFTABLES
		p.data = append(p.data, 0, 0, 0, 10)
	} else {
		p.data = append(p.data, syscall.AF_INET, 0, 0, 0)
	}
	p.data = append(p.data, attrs...)
}

func (c dnatChange) packet(gen uint32) (*dnatPacket, error) {
	if gen == 0 || gen == ^uint32(0) || len(c.rows) != 1 || (c.cancelPending && c.attempt != uuid.Nil) {
		return nil, ErrInvalidPortCheck
	}
	row := c.rows[0]
	r := row.Proof.Reservation.Ref
	if r.ID == uuid.Nil || r.Version <= 0 || row.Instance == uuid.Nil || row.Kernel.Table == 0 || row.Kernel.Gate == 0 || row.Kernel.Rules == [32]byte{} || row.Plan == [32]byte{} {
		return nil, ErrInvalidPortCheck
	}
	p := &dnatPacket{pending: make(map[uint32]int)}
	// NFNL_MSG_BATCH_BEGIN + NFNL_BATCH_GENID. Bind the kernel transaction
	// to the generation in which both identity and eligibility were observed.
	p.message(16, 0, nftAttr(nil, 1, binary.BigEndian.AppendUint32(nil, gen)))
	const (
		newChain   = 0xa03
		delChain   = 0xa05
		delRule    = 0xa08
		delSetElem = 0xa0e
	)
	op := func(kind, flags, attr uint16, name string) {
		attrs := nftAttr(nil, 1, []byte(dnatTable(row.Proof)+"\x00"))
		p.message(kind, syscall.NLM_F_ACK|flags, nftAttr(attrs, attr, []byte(name+"\x00")))
	}
	witness := fmt.Sprintf("withdrawn_%x", row.Instance[:])
	if c.attempt == uuid.Nil {
		if c.cancelPending {
			op(delChain, 0, 3, submissionChain(row.Instance))
		}
		op(newChain, syscall.NLM_F_CREATE, 3, "activated")
		op(delSetElem, 0, 2, permitSet(row.Instance))
		op(newChain, syscall.NLM_F_CREATE, 3, witness)
	} else {
		op(newChain, syscall.NLM_F_CREATE|syscall.NLM_F_EXCL, 3, fmt.Sprintf("drained_%x", c.attempt[:]))
		op(delChain, 0, 3, witness)
		for _, chain := range []string{"publish", "local_guard", "forwarded", "translated"} {
			op(delRule, 0, 2, chain)
			op(delChain, 0, 3, chain)
		}
	}
	p.message(17, 0, nil)
	return p, nil
}

var errDNATStale = errors.New("stale DNAT transaction")

// Correlate each ACK with the exact embedded request header. Batch rejection
// is never a receipt, even if earlier individual operations were acknowledged.
func (p *dnatPacket) accept(b []byte) error {
	order := binary.NativeEndian
	if len(b) == 0 {
		return ErrPortCheckUncertain
	}
	for len(b) > 0 {
		if len(b) < 36 || order.Uint16(b[4:]) != syscall.NLMSG_ERROR {
			return ErrPortCheckUncertain
		}
		size := int(order.Uint32(b))
		if size < 36 || size > len(b) || size%4 != 0 {
			return ErrPortCheckUncertain
		}
		seq := order.Uint32(b[8:])
		status := int32(order.Uint32(b[16:]))
		if seq == 1 && status == -int32(syscall.ERESTART) && bytes.Equal(b[20:36], p.data[:16]) {
			return errDNATStale
		}
		off, ok := p.pending[seq]
		if !ok || status != 0 || !bytes.Equal(b[20:36], p.data[off:off+16]) {
			return ErrPortCheckUncertain
		}
		delete(p.pending, seq)
		b = b[size:]
	}
	return nil
}

// Exactly one send. Uncertain outcomes require a new journal and kernel
// inspection, never a blind retry. A successful ACK still needs readback.
func applyDNATChange(ctx context.Context, gen uint32, c dnatChange) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return sendDNATPacket(ctx, func() (*dnatPacket, error) { return c.packet(gen) })
}

func sendDNATPacket(ctx context.Context, build func() (*dnatPacket, error)) error {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, syscall.NETLINK_NETFILTER)
	if err != nil {
		return ErrPortCheckUncertain
	}
	defer syscall.Close(fd)
	deadline := time.Now().Add(2 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	p, err := build()
	if err != nil {
		return err
	}
	if ctx.Err() != nil || !time.Now().Before(deadline) || syscall.Sendto(fd, p.data, syscall.MSG_DONTWAIT, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}) != nil {
		return ErrPortCheckUncertain
	}
	var buf [8192]byte
	for len(p.pending) > 0 {
		left := time.Until(deadline)
		if ctx.Err() != nil || left <= 0 {
			return ErrPortCheckUncertain
		}
		tv := syscall.NsecToTimeval(left.Nanoseconds())
		if syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv) != nil {
			return ErrPortCheckUncertain
		}
		n, _, flags, from, err := syscall.Recvmsg(fd, buf[:], nil, 0)
		peer, ok := from.(*syscall.SockaddrNetlink)
		if err != nil || !ok || peer.Pid != 0 || peer.Groups != 0 || flags&syscall.MSG_TRUNC != 0 {
			return ErrPortCheckUncertain
		}
		if err = p.accept(buf[:n]); err != nil {
			return err
		}
	}
	return ctx.Err()
}
