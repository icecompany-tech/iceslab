package nativegre

import (
	"context"
	"encoding/binary"
	"syscall"
)

type rpdbKernel struct{ *greNetlink }

func (r *rpdbKernel) verifyTunnel(ctx context.Context, plan NetlinkPlan, alias string, index int, live bool) error {
	if live {
		actual, err := verifyGRETunnel(ctx, r.greNetlink, plan.Tunnel, alias)
		if err != nil {
			return err
		}
		if actual != index {
			return greConflict("RPDB GRE ifindex changed")
		}
		return nil
	}
	link, err := r.link(ctx, "", index)
	if err != nil {
		return err
	}
	if link.index != index {
		return greConflict("RPDB cleanup GRE ifindex changed")
	}
	return checkGRELinkMaterial(link, plan.Tunnel, alias)
}

func (r *rpdbKernel) ingress(ctx context.Context, origin SelectorOrigin) (string, error) {
	var link greLinkSnapshot
	var err error
	if origin.Local {
		link, err = r.link(ctx, "lo", 0)
	} else {
		link, err = r.link(ctx, "", origin.Interface)
	}
	if err != nil {
		return "", err
	}
	return rpdbIngressName(link, origin)
}

func rpdbIngressName(link greLinkSnapshot, origin SelectorOrigin) (string, error) {
	// The RTM_GETLINK reply belongs to the pinned socket's namespace.
	// IFLA_LINK_NETNSID describes a link's peer (e.g. a veth peer), not the
	// namespace of the device identified by the reply's ifindex.
	raw := link.attrs[syscall.IFLA_IFNAME]
	if link.index <= 0 || len(raw) < 2 || raw[len(raw)-1] != 0 ||
		!validRPDBIfName(string(raw[:len(raw)-1])) {
		return "", greConflict("RPDB ingress device unavailable")
	}
	name := string(raw[:len(raw)-1])
	loopback := link.flags&syscall.IFF_LOOPBACK != 0
	_, hasPeerNamespace := link.attrs[iflaLinkNetNSID]
	if origin.Local && (!loopback || name != "lo" || hasPeerNamespace) ||
		!origin.Local && (loopback || name == "lo" || link.index != origin.Interface) {
		return "", greConflict("RPDB ingress identity mismatch")
	}
	return name, nil
}

func (r *rpdbKernel) inventory(ctx context.Context, scope rpdbScope) (map[rpdbObject]struct{}, error) {
	seen := make(map[rpdbObject]struct{})
	for _, family := range []byte{syscall.AF_INET, syscall.AF_INET6} {
		for _, query := range []struct {
			request, reply uint16
			rule           bool
		}{
			{syscall.RTM_GETROUTE, syscall.RTM_NEWROUTE, false},
			{syscall.RTM_GETRULE, syscall.RTM_NEWRULE, true},
		} {
			req := make([]byte, rpdbHeaderLen)
			req[0] = family
			if _, err := r.sendRPDB(ctx, query.request, syscall.NLM_F_DUMP, req); err != nil {
				return nil, greReadError(err)
			}
			rows, err := r.receive(ctx, query.reply, true)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				object, relevant, err := decodeRPDBRow(row, family, query.rule, scope)
				if err != nil {
					return nil, err
				}
				if !relevant {
					continue
				}
				if _, duplicate := seen[object]; duplicate {
					return nil, greConflict("duplicate RPDB route or rule")
				}
				seen[object] = struct{}{}
			}
		}
	}
	return seen, nil
}

func (r *rpdbKernel) change(ctx context.Context, object rpdbObject, add bool) error {
	kind, flags := rpdbMutation(object, add)
	header, err := r.sendRPDB(ctx, kind, flags, encodeRPDBObject(object))
	if err != nil {
		return greMutationError(err)
	}
	return r.readGREWriteACK(ctx, header)
}

func rpdbMutation(object rpdbObject, add bool) (kind, flags uint16) {
	flags = syscall.NLM_F_ACK
	switch {
	case add && object.rule:
		return syscall.RTM_NEWRULE, flags | syscall.NLM_F_CREATE | syscall.NLM_F_EXCL
	case add:
		return syscall.RTM_NEWROUTE, flags | syscall.NLM_F_CREATE | syscall.NLM_F_EXCL
	case object.rule:
		return syscall.RTM_DELRULE, flags
	default:
		return syscall.RTM_DELROUTE, flags
	}
}

func (r *rpdbKernel) sendRPDB(ctx context.Context, kind, flags uint16, body []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.sequence++
	buf := make([]byte, syscall.NLMSG_HDRLEN+len(body))
	header := buf[:syscall.NLMSG_HDRLEN]
	binary.NativeEndian.PutUint32(header, uint32(len(buf)))
	binary.NativeEndian.PutUint16(header[4:], kind)
	binary.NativeEndian.PutUint16(header[6:], syscall.NLM_F_REQUEST|flags)
	binary.NativeEndian.PutUint32(header[8:], r.sequence)
	binary.NativeEndian.PutUint32(header[12:], r.port)
	copy(buf[syscall.NLMSG_HDRLEN:], body)
	if err := syscall.Sendto(r.fd, buf, 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return nil, err
	}
	return header, nil
}
