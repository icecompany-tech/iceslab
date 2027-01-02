package mirror

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
)

// directNames uses the same three distinguishing facts as Fastify. The
// binding's remark participates only if the user was granted multiple hosts
// on that binding. Do this before applying visibility or link-format filters.
func directNames(hosts []*indexedHost, bindingCounts map[string]int) []string {
	names := make([]string, len(hosts))
	groups := make(map[string][]int)
	for i, h := range hosts {
		names[i] = h.Link.Name
		groups[names[i]] = append(groups[names[i]], i)
	}
	descriptor := func(i, level int) string {
		h := hosts[i]
		switch level {
		case 0:
			if h.Extra != nil && h.Extra.Kind != "vmess" {
				return protocolLabel(h.Extra.Kind)
			}
			if h.Shadowsocks != nil {
				return "Shadowsocks"
			}
			if h.Hysteria != nil {
				return "Hysteria2"
			}
			return transportLabel(h.Link.NetworkName())
		case 1:
			if bindingCounts[h.BindingID] > 1 && h.Remark != "Default" {
				return h.Remark
			}
			return ""
		default:
			return strconv.Itoa(h.Link.Port)
		}
	}
	var refine func([]int, int)
	refine = func(group []int, level int) {
		if len(group) < 2 {
			return
		}
		for ; level < 3; level++ {
			first := descriptor(group[0], level)
			different := false
			for _, i := range group[1:] {
				if descriptor(i, level) != first {
					different = true
					break
				}
			}
			if !different {
				continue
			}
			next := make(map[string][]int)
			for _, i := range group {
				if value := descriptor(i, level); value != "" {
					names[i] += " · " + value
				}
				next[names[i]] = append(next[names[i]], i)
			}
			for _, bucket := range next {
				refine(bucket, level+1)
			}
			return
		}
		for _, i := range group {
			names[i] += " · " + shortHostID(hosts[i].ID)
		}
	}
	for _, group := range groups {
		refine(group, 0)
	}
	// A generated label can collide with a literal remark or a short hash.
	used := make(map[string]bool)
	for i, name := range names {
		if used[name] {
			base := name + " · " + shortHostID(hosts[i].ID)
			name = base
			for n := 2; used[name]; n++ {
				name = base + " " + strconv.Itoa(n)
			}
			names[i] = name
		}
		used[name] = true
	}
	return names
}

func protocolLabel(key string) string {
	switch key {
	case "socks":
		return "SOCKS5"
	case "http":
		return "HTTP"
	case "tuic":
		return "TUIC"
	case "anytls":
		return "AnyTLS"
	case "naive":
		return "NaiveProxy"
	case "mieru":
		return "Mieru"
	case "mtproto":
		return "MTProto"
	case "shadowtls":
		return "ShadowTLS"
	case "amneziawg", "awg-pending":
		return "AmneziaWG"
	default:
		return ""
	}
}

func transportLabel(key string) string {
	switch key {
	case "raw":
		return "TCP"
	case "xhttp":
		return "XHTTP"
	case "ws":
		return "WS"
	case "grpc":
		return "gRPC"
	case "httpupgrade":
		return "HTTPUpgrade"
	case "kcp":
		return "KCP"
	default:
		return ""
	}
}

func shortHostID(key string) string {
	digest := sha256.Sum256([]byte(key))
	return hex.EncodeToString(digest[:2])
}
