package engine

import "strings"

// Protocol names, as a person reads them in a client: the core's type for a
// node, and its short form where a line has little room.
var protocols = map[string][2]string{
	"trojan":      {"Trojan", "Trojan"},
	"hysteria2":   {"Hysteria2", "Hy2"},
	"hysteria":    {"Hysteria", "Hy"},
	"vless":       {"VLESS", "VLESS"},
	"vmess":       {"VMess", "VMess"},
	"shadowsocks": {"Shadowsocks", "SS"},
	"shadowtls":   {"ShadowTLS", "STLS"},
	"tuic":        {"TUIC", "TUIC"},
	"wireguard":   {"WireGuard", "WG"},
	"anytls":      {"AnyTLS", "AnyTLS"},
	"naive":       {"Naive", "Naive"},
	"ssh":         {"SSH", "SSH"},
	"socks":       {"SOCKS5", "SOCKS"},
	"http":        {"HTTP", "HTTP"},
	"tor":         {"Tor", "Tor"},
}

var transports = map[string]string{"ws": "WS", "grpc": "gRPC", "http": "H2", "httpupgrade": "HTTPUpgrade", "quic": "QUIC"}

// Protocol says what a node speaks: the protocol, then what it rides on when
// that is worth knowing (Reality, WebSocket, gRPC), as "VLESS · Reality". short
// is the protocol alone, short, for a chip. Both are "" for what is not a node.
func Protocol(out map[string]any) (full, short string) {
	kind, _ := out["type"].(string)
	names, ok := protocols[kind]
	if !ok {
		if kind == "" {
			return "", ""
		}
		return strings.ToUpper(kind), strings.ToUpper(kind)
	}
	parts := []string{names[0]}
	if tls, ok := out["tls"].(map[string]any); ok {
		if r, ok := tls["reality"].(map[string]any); ok && r["enabled"] == true {
			parts = append(parts, "Reality")
		}
	}
	if tr, ok := out["transport"].(map[string]any); ok {
		kind, _ := tr["type"].(string)
		if t, ok := transports[kind]; ok {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, " · "), names[1]
}
