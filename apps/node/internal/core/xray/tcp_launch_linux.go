//go:build linux

package xray

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core/subprocess"
)

var errXrayTCPGeometry = errors.New("cannot verify Xray TCP listener geometry")

type xrayLaunchInbound struct {
	Tag      string
	Listen   string
	Port     json.RawMessage
	Protocol string
	Settings struct {
		Network json.RawMessage
	}
	StreamSettings struct {
		Network     string
		Security    string
		TLSSettings struct {
			ALPN []string
		}
	}
}

func (in xrayLaunchInbound) tcpSocket() (bool, error) {
	if strings.HasPrefix(in.Listen, "@") || strings.HasPrefix(in.Listen, "/") {
		return false, nil // The private VLESS hops use abstract Unix sockets.
	}
	switch strings.ToLower(in.StreamSettings.Network) {
	case "kcp", "mkcp", "quic", "hysteria", "hysteria2":
		return false, nil
	case "xhttp", "splithttp":
		alpn := in.StreamSettings.TLSSettings.ALPN
		return !strings.EqualFold(in.StreamSettings.Security, "tls") || len(alpn) != 1 || alpn[0] != "h3", nil
	case "", "raw", "tcp", "ws", "websocket", "grpc", "httpupgrade", "http", "h2":
		// These stream transports listen on TCP, except when the inbound
		// protocol explicitly requests UDP only.
	default:
		return false, errXrayTCPGeometry
	}
	switch strings.ToLower(in.Protocol) {
	case "tun", "wireguard":
		return false, nil
	case "shadowsocks", "dokodemo-door", "tunnel":
		networks := in.Settings.Network
		if len(networks) == 0 || string(networks) == "null" {
			return true, nil
		}
		var names []string
		var namesCSV string
		if json.Unmarshal(networks, &namesCSV) == nil {
			names = strings.Split(namesCSV, ",")
		} else if json.Unmarshal(networks, &names) != nil {
			return false, errXrayTCPGeometry
		}
		tcp := false
		for _, name := range names {
			switch strings.ToLower(strings.TrimSpace(name)) {
			case "tcp":
				tcp = true
			case "udp":
			default:
				return false, errXrayTCPGeometry
			}
		}
		return tcp || len(names) == 0, nil
	default:
		return true, nil
	}
}

// xrayTCPLaunchCheck examines the final drawing, including automatic XHTTP
// options. Only the TCP inbounds carrying those options need a socket proof.
func xrayTCPLaunchCheck(blob []byte) (*xrayTCPCheck, error) {
	var doc struct{ Inbounds []json.RawMessage }
	if err := json.Unmarshal(blob, &doc); err != nil {
		return nil, errXrayTCPGeometry
	}

	required := make(map[string][]string)
	ports := make(map[netip.AddrPort]bool)
	for _, raw := range doc.Inbounds {
		var options struct {
			StreamSettings struct {
				Sockopt struct {
					TCPUserTimeout       int
					TCPKeepAliveIdle     int
					TCPKeepAliveInterval int
				}
			}
		}
		if json.Unmarshal(raw, &options) != nil {
			return nil, errXrayTCPGeometry
		}
		opts := options.StreamSettings.Sockopt
		if opts.TCPUserTimeout == 0 && opts.TCPKeepAliveIdle == 0 && opts.TCPKeepAliveInterval == 0 {
			continue
		}
		var in xrayLaunchInbound
		if json.Unmarshal(raw, &in) != nil {
			return nil, errXrayTCPGeometry
		}
		tcp, err := in.tcpSocket()
		if err != nil {
			return nil, err
		}
		if !tcp {
			continue
		}
		endpoint, err := in.tcpEndpoint()
		if err != nil {
			return nil, err
		}
		tag := in.Tag
		if tag == "" {
			tag = endpoint.String()
		}
		if ports[endpoint] || required[tag] != nil {
			return nil, errXrayTCPGeometry
		}
		ports[endpoint] = true
		keys := []string{xrayProcTCPKey(endpoint)}
		if endpoint.Addr() == netip.IPv4Unspecified() {
			// Go may serve an IPv4 wildcard via a dual-stack TCP listener.
			keys = append(keys, xrayProcTCPKey(netip.AddrPortFrom(netip.IPv6Unspecified(), endpoint.Port())))
		} else if endpoint.Addr().Is4() {
			keys = append(keys, xrayProcTCPKey(netip.AddrPortFrom(netip.AddrFrom16(endpoint.Addr().As16()), endpoint.Port())))
		}
		required[tag] = keys
	}
	if len(required) == 0 {
		return nil, nil
	}
	return &xrayTCPCheck{
		requires: func(tag string) bool { return required[tag] != nil },
		observe: func(ctx context.Context, proc *subprocess.Subprocess, wait bool) *xrayTCPWitness {
			return observeXrayTCPListeners(ctx, proc, required, wait)
		},
	}, nil
}

func (in xrayLaunchInbound) tcpEndpoint() (netip.AddrPort, error) {
	addr := netip.IPv4Unspecified()
	if in.Listen != "" {
		ip, err := netip.ParseAddr(in.Listen)
		if err != nil || ip.Zone() != "" {
			return netip.AddrPort{}, errXrayTCPGeometry
		}
		addr = ip.Unmap()
	}
	port := string(in.Port)
	if len(port) > 0 && port[0] == '"' {
		if err := json.Unmarshal(in.Port, &port); err != nil {
			return netip.AddrPort{}, errXrayTCPGeometry
		}
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return netip.AddrPort{}, errXrayTCPGeometry
	}
	return netip.AddrPortFrom(addr, uint16(n)), nil
}

func xrayProcTCPKey(endpoint netip.AddrPort) string {
	if endpoint.Addr().Is4() {
		b := endpoint.Addr().As4()
		return fmt.Sprintf("%08X:%04X", binary.NativeEndian.Uint32(b[:]), endpoint.Port())
	}
	b := endpoint.Addr().As16()
	return fmt.Sprintf("%08X%08X%08X%08X:%04X",
		binary.NativeEndian.Uint32(b[0:4]), binary.NativeEndian.Uint32(b[4:8]),
		binary.NativeEndian.Uint32(b[8:12]), binary.NativeEndian.Uint32(b[12:16]), endpoint.Port())
}

func observeXrayTCPListeners(ctx context.Context, proc *subprocess.Subprocess, required map[string][]string, wait bool) *xrayTCPWitness {
	ctx, cancel := context.WithTimeout(ctx, apiCallTimeout)
	defer cancel()
	pid := proc.PID()
	if pid <= 0 {
		return nil
	}
	// Keep this proc directory open so a recycled PID cannot redirect
	// subsequent descriptor lookups to a different process.
	path := fmt.Sprintf("/proc/%d", pid)
	child, err := os.OpenRoot(path)
	if err != nil {
		return nil
	}
	defer child.Close()
	info, err := child.Stat(".")
	if err != nil {
		return nil
	}

	recheck := time.NewTicker(25 * time.Millisecond)
	defer recheck.Stop()
	for ctx.Err() == nil && proc.PID() == pid {
		fds := childXrayTCPListeners(ctx, child, required)
		if fds != nil && proc.Running() && proc.PID() == pid && ctx.Err() == nil {
			return &xrayTCPWitness{proc: proc, pid: pid, ownsFD: func(tag string) bool {
				fd, needed := fds[tag]
				if !needed {
					return true
				}
				current, err := os.OpenRoot(path)
				if err != nil {
					return false
				}
				defer current.Close()
				currentInfo, err := current.Stat(".")
				if err != nil || !os.SameFile(info, currentInfo) {
					return false
				}
				link, err := current.Readlink("fd/" + fd.name)
				return err == nil && link == "socket:["+fd.inode+"]"
			}}
		}
		if !wait {
			break
		}
		select {
		case <-ctx.Done():
		case <-recheck.C:
		}
	}
	return nil
}

type xrayTCPFD struct {
	name, inode string
}

func childXrayTCPListeners(ctx context.Context, child *os.Root, required map[string][]string) map[string]xrayTCPFD {
	wanted := make(map[string][]string)
	for _, keys := range required {
		for _, key := range keys {
			wanted[key] = nil
		}
	}
	for _, table := range []string{"net/tcp", "net/tcp6"} {
		f, err := child.Open(table)
		if table == "net/tcp6" && errors.Is(err, os.ErrNotExist) {
			continue // AF_INET6 can be unavailable.
		}
		if err != nil {
			return nil
		}
		scan := bufio.NewScanner(f)
		for ctx.Err() == nil && scan.Scan() {
			fields := strings.Fields(scan.Text())
			if len(fields) < 10 || fields[3] != "0A" || fields[9] == "0" {
				continue
			}
			if inodes, ok := wanted[fields[1]]; ok {
				wanted[fields[1]] = append(inodes, fields[9])
			}
		}
		_ = f.Close()
		if scan.Err() != nil || ctx.Err() != nil {
			return nil
		}
	}
	fds, err := child.Open("fd")
	if err != nil {
		return nil
	}
	defer fds.Close()
	owned := make(map[string]string)
	for ctx.Err() == nil {
		entries, err := fds.ReadDir(128)
		for _, fd := range entries {
			link, err := child.Readlink("fd/" + fd.Name())
			if err == nil {
				inode, ok := strings.CutPrefix(link, "socket:[")
				if ok {
					owned[strings.TrimSuffix(inode, "]")] = fd.Name()
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil
		}
	}

	used := make(map[string]bool, len(required))
	proof := make(map[string]xrayTCPFD, len(required))
	for tag, keys := range required {
		var inode string
		for _, key := range keys {
			inodes := wanted[key]
			if len(inodes) == 0 {
				continue
			}
			for _, candidate := range inodes {
				if owned[candidate] == "" {
					return nil
				}
			}
			// Prefer an exact native-family listener over a mapped address.
			inode = inodes[0]
			break
		}
		if inode == "" || used[inode] {
			return nil
		}
		used[inode] = true
		proof[tag] = xrayTCPFD{name: owned[inode], inode: inode}
	}
	if ctx.Err() != nil {
		return nil
	}
	return proof
}
