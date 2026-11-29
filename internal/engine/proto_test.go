package engine

import "testing"

func TestProtocolReadsTheTypeAndWhatItRidesOn(t *testing.T) {
	for _, c := range []struct {
		out         map[string]any
		full, short string
	}{
		{map[string]any{"type": "trojan"}, "Trojan", "Trojan"},
		{map[string]any{"type": "hysteria2"}, "Hysteria2", "Hy2"},
		{map[string]any{"type": "vless", "tls": map[string]any{"reality": map[string]any{"enabled": true}}}, "VLESS · Reality", "VLESS"},
		{map[string]any{"type": "vmess", "transport": map[string]any{"type": "ws"}}, "VMess · WS", "VMess"},
		{map[string]any{"type": "vless", "transport": map[string]any{"type": 7}}, "VLESS", "VLESS"}, // a bad value is no transport
		{map[string]any{"type": "brandnew"}, "BRANDNEW", "BRANDNEW"},
		{map[string]any{}, "", ""},
	} {
		if f, s := Protocol(c.out); f != c.full || s != c.short {
			t.Errorf("%v: %q %q, want %q %q", c.out, f, s, c.full, c.short)
		}
	}
}
