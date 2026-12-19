package render

import (
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// BuildMihomo fills the selected YAML frame for clash and mihomo. Callers
// supply endpoints in subscription order, after the format and host filters.
func BuildMihomo(endpoints []ConfigEndpoint, opts ConfigOptions) (string, error) {
	return buildClashYAML("mihomo", endpoints, opts)
}

// BuildStash emits the Stash core's dialect of the Clash-family frame.
func BuildStash(endpoints []ConfigEndpoint, opts ConfigOptions) (string, error) {
	return buildClashYAML("stash", endpoints, opts)
}

// BuildClashLegacy emits the legacy Clash core's YAML. As with all full
// configurations, the caller has filtered endpoints through the format door table.
func BuildClashLegacy(endpoints []ConfigEndpoint, opts ConfigOptions) (string, error) {
	return buildClashYAML("clash-legacy", endpoints, opts)
}

func buildClashYAML(dialect string, endpoints []ConfigEndpoint, opts ConfigOptions) (string, error) {
	if f := opts.Frame; f != nil && (f.mihomo == nil || f.format != dialect) {
		return "", errors.New("clash: incompatible template type")
	}
	var proxies, names []string
	remaining := mihomoOutputLimit
	tag := newConfigTagger()
	for _, e := range endpoints {
		suffix := e.Protocol
		if e.Protocol == "xray" && (e.Subprotocol == "socks" || e.Subprotocol == "http") {
			suffix = e.Subprotocol
		}
		base := e.Link.Name + "-" + suffix
		if e.RouteLabel != nil {
			base = *e.RouteLabel
		}
		// Fastify allocates the label before checking whether a transport is supported.
		name := tag(e, base)
		proxy, err := mihomoProxy(e, name, dialect)
		if err != nil {
			return "", err
		}
		if len(proxy) == 0 {
			continue
		}
		for _, line := range proxy {
			if len(line) >= remaining {
				return "", errors.New("mihomo: rendered template exceeds size limit")
			}
			remaining -= len(line) + 1
		}
		proxies = append(proxies, proxy...)
		names = append(names, name)
	}
	if opts.Frame != nil {
		return opts.Frame.mihomo.render(opts, proxies, names)
	}
	// All three template types have the same bundled CLASH_FAMILY body.
	return builtinMihomoFrame().render(opts, proxies, names)
}

var mihomoBare = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)

func mihomoJSON(s string) string {
	data, _ := httpjson.Marshal(s)
	if !strings.ContainsAny(s, "\u2028\u2029") {
		return string(data)
	}
	// Protect literal backslashes before unescaping JS line separators.
	return strings.NewReplacer(`\\`, `\\`, `\u2028`, "\u2028", `\u2029`, "\u2029").Replace(string(data))
}

// Matches yamlString in clash.ts: printable identifier characters stay bare;
// everything else is a JSON string (valid as a double-quoted YAML scalar).
func mihomoString(s string) string {
	if mihomoBare.MatchString(s) {
		return s
	}
	return mihomoJSON(s)
}

func mihomoProxy(e ConfigEndpoint, name, dialect string) ([]string, error) {
	link := e.Link
	typ := e.Protocol
	var fields []string
	switch e.Protocol {
	case "hysteria":
		typ = "hysteria2"
		authKey, pinKey := "password", "fingerprint"
		if dialect == "stash" {
			authKey, pinKey = "auth", "server-cert-fingerprint"
		}
		fields = append(fields, "    "+authKey+": "+mihomoString(e.Password))
		obfs, err := mihomoObfs(e)
		if err != nil {
			return nil, err
		}
		if obfs != "" {
			fields = append(fields, "    obfs: salamander", "    obfs-password: "+obfs)
		}
		if e.PortStart != "" && e.PortEnd != "" {
			fields = append(fields, "    ports: "+e.PortStart+"-"+e.PortEnd)
		}
		if e.Hysteria != nil && e.Hysteria.PinSHA256 != "" {
			fields = append(fields, "    "+pinKey+": "+e.Hysteria.PinSHA256)
		}
	case "xray":
		typ = e.Subprotocol
		switch typ {
		case "socks", "http":
			fields = append(fields, "    username: "+mihomoString(e.Username), "    password: "+mihomoString(e.Password))
			if typ == "socks" {
				typ = "socks5"
				fields = append(fields, "    udp: false")
			}
		default:
			transport := dialect
			if dialect == "mihomo" {
				transport = "clash"
			}
			if !e.TransportServed(transport) {
				return nil, nil
			}
			if typ == "" {
				typ = "vless"
			}
			fields = mihomoXray(link, typ, dialect)
		}
	case "shadowsocks":
		typ = "ss"
		fields = append(fields, "    cipher: "+mihomoString(e.Method), "    password: "+mihomoString(e.Password), "    udp: true")
	case "tuic":
		control := e.CongestionControl
		if control == "" {
			control = "bbr"
		}
		if dialect == "stash" {
			fields = append(fields, "    version: 5")
		}
		fields = append(fields, "    uuid: "+mihomoString(link.UUID), "    password: "+mihomoString(e.Password),
			"    congestion-controller: "+mihomoString(control), "    alpn: [h3]", "    sni: "+mihomoString(e.ServerName))
		if dialect != "stash" {
			fields = append(fields, "    udp-relay-mode: native")
		}
		fields = append(fields, "    skip-cert-verify: true")
	case "anytls":
		fields = append(fields, "    password: "+mihomoString(e.Password), "    sni: "+mihomoString(e.ServerName), "    skip-cert-verify: true")
	case "shadowtls":
		typ = "ss"
		fields = append(fields, "    cipher: "+mihomoString(e.SSMethod), "    password: "+mihomoString(e.SSPassword), "    plugin: shadow-tls",
			"    plugin-opts:", "      host: "+mihomoString(e.Handshake), "      password: "+mihomoString(e.Password), "      version: 3", "    udp: true")
	case "mieru":
		transport := "TCP"
		if dialect == "stash" {
			transport = "tcp"
		}
		fields = append(fields, "    transport: "+transport, "    username: "+mihomoString(e.Username), "    password: "+mihomoString(e.Password))
	default:
		return nil, nil
	}
	out := []string{"  - name: " + mihomoString(name), "    type: " + typ, "    server: " + link.Host, "    port: " + strconv.Itoa(link.Port)}
	out = append(out, fields...)
	if e.ServerDescription != "" {
		out = append(out, "    serverDescription: "+mihomoDescription(e.ServerDescription))
	}
	return out, nil
}

func mihomoObfs(e ConfigEndpoint) (string, error) {
	if len(e.ObfsPassword) == 0 {
		if e.Hysteria == nil || e.Hysteria.ObfsPassword == "" {
			return "", nil
		}
		return mihomoString(e.Hysteria.ObfsPassword), nil
	}
	// Legacy scalar values keep their JavaScript type when serialized by yamlString.
	var value any
	if err := json.Unmarshal(e.ObfsPassword, &value); err != nil {
		return "", errors.New("mihomo: invalid Hysteria obfuscation setting")
	}
	switch v := value.(type) {
	case nil:
		// JSON.stringify turns an overflowing number into null, while the YAML
		// template interpolates its JavaScript string representation.
		if h := e.Hysteria; h != nil && (h.ObfsPassword == "Infinity" || h.ObfsPassword == "-Infinity") {
			return h.ObfsPassword, nil
		}
	case string:
		if v != "" {
			return mihomoString(v), nil
		}
	case bool:
		if v {
			return "true", nil
		}
	case float64:
		if v != 0 {
			b, _ := json.Marshal(v)
			return string(b), nil
		}
	default:
		return "", errors.New("mihomo: Hysteria obfuscation setting must be a scalar")
	}
	return "", nil
}

// Host descriptions are single lines. The template's YAML writer can leave spaces
// in plain string values, but quotes a string that would resolve to another type.
var mihomoScalarType = regexp.MustCompile(`^(?:~|null|Null|NULL|true|True|TRUE|false|False|FALSE|0o[0-7]+|0x[0-9a-fA-F]+|[-+]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][-+]?[0-9]+)?|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))$`)
var mihomoDescriptionIndicators = regexp.MustCompile("\\A[\\s,\\[\\]{}#&*!|>'\\\"%@\x60]|\\A[?-](?:\\s|\\z)|:[ \\t]|[ \\t]#|[\\s:]\\z")

func mihomoDescription(s string) string {
	if strings.ContainsAny(s, "\r\n\u2028\u2029") || strings.IndexFunc(s, func(r rune) bool { return r < 32 || r >= 127 && r <= 159 }) >= 0 {
		return mihomoJSON(s)
	}
	if !mihomoDescriptionIndicators.MatchString(s) && !mihomoScalarType.MatchString(s) {
		return s
	}
	if strings.Contains(s, `"`) && !strings.Contains(s, "'") {
		return "'" + s + "'"
	}
	return mihomoJSON(s)
}

func mihomoXray(link RealityLink, sub, dialect string) []string {
	network := link.NetworkName()
	httpUpgrade := network == "httpupgrade"
	switch network {
	case "raw", "":
		network = "tcp"
	case "httpupgrade":
		network = "ws"
	}
	var out []string
	if sub == "trojan" {
		out = append(out, "    password: "+mihomoString(link.UUID))
	} else {
		out = append(out, "    uuid: "+link.UUID)
	}
	if sub == "vmess" {
		out = append(out, "    alterId: 0", "    cipher: auto")
	}
	tls := link.SecurityLayer != "none"
	out = append(out, "    network: "+network, "    tls: "+strconv.FormatBool(tls), "    udp: true")
	if tls && link.SNI != "" {
		key := "servername"
		if (dialect == "stash" && sub != "vmess") || (dialect == "clash-legacy" && sub == "trojan") {
			key = "sni"
		}
		out = append(out, "    "+key+": "+mihomoString(link.SNI))
	}
	if sub == "vless" && tls && link.Flow != nil && *link.Flow != "" {
		out = append(out, "    flow: "+mihomoString(*link.Flow))
	}
	if len(link.ALPN) > 0 {
		protocols := make([]string, 0, len(link.ALPN))
		for _, a := range link.ALPN {
			protocols = append(protocols, mihomoString(a))
		}
		out = append(out, "    alpn: ["+strings.Join(protocols, ", ")+"]")
	}
	if link.AllowInsecure {
		out = append(out, "    skip-cert-verify: true")
	}
	if tls && dialect != "clash-legacy" && link.Fingerprint != nil && *link.Fingerprint != "" {
		out = append(out, "    client-fingerprint: "+mihomoString(*link.Fingerprint))
	}
	if link.SecurityLayer == "" || link.SecurityLayer == "default" {
		out = append(out, "    reality-opts:", "      public-key: "+mihomoString(link.PublicKey), "      short-id: "+mihomoString(link.ShortID))
	}
	switch network {
	case "ws":
		if link.Path != "" || link.HostHeader != "" || httpUpgrade {
			out = append(out, "    ws-opts:")
			if link.Path != "" {
				out = append(out, "      path: "+mihomoString(link.Path))
			}
			if link.HostHeader != "" {
				out = append(out, "      headers:", "        Host: "+mihomoString(link.HostHeader))
			}
			if httpUpgrade {
				out = append(out, "      v2ray-http-upgrade: true")
			}
		}
	case "xhttp":
		mode := link.XHTTPMode
		if link.Path != "" || link.HostHeader != "" || mode != "" && mode != "auto" {
			out = append(out, "    xhttp-opts:")
			if link.Path != "" {
				out = append(out, "      path: "+mihomoString(link.Path))
			}
			if link.HostHeader != "" {
				out = append(out, "      host: "+mihomoString(link.HostHeader))
			}
			if mode != "" && mode != "auto" {
				out = append(out, "      mode: "+mode)
			}
		}
	case "grpc":
		if link.ServiceName != "" {
			out = append(out, "    grpc-opts:", "      grpc-service-name: "+mihomoString(link.ServiceName))
		}
	}
	return out
}
