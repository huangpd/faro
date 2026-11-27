package core

import (
	"fmt"
	"strings"
	"testing"
)

// Of the core's debug, only the rejections are kept, said as a warning with
// the name and the program; what is said at info is kept as it is.
func TestRejectionsAreSaidAndTheRestOfTheDebugDropped(t *testing.T) {
	in := []string{
		"2026-11-27 22:54:50 INFO [4263302573 0ms] inbound/mixed[mixed-in]: inbound connection from 127.0.0.1:55486",
		"2026-11-27 22:54:50 INFO [4263302573 5ms] inbound/mixed[mixed-in]: inbound connection to github.com:443",
		"2026-11-27 22:54:50 INFO [4263302573 6ms] router: found process path: /Applications/Pail.app/Contents/MacOS/pail-desktop, user: hpd",
		"2026-11-27 22:54:50 DEBUG [4263302573 6ms] router: match[31] process_name=[Pail pail pail-desktop] => reject",
		"2026-11-27 22:54:50 DEBUG [4263302573 6ms] router: connection closed: rejected",
		"2026-11-27 22:54:51 DEBUG dns: cached example.com",
		"2026-11-27 22:54:52 INFO [77 0ms] inbound/mixed[mixed-in]: inbound packet connection to 8.8.8.8:443",
		"2026-11-27 22:54:52 DEBUG [77 0ms] router: connection closed: rejected",
		"2026-11-27 22:54:53 DEBUG [99 0ms] router: connection closed: rejected",
		"sing-box started (0.00s)",
	}
	var r rejects
	var out []string
	for _, l := range in {
		if k, ok := r.line(l); ok {
			out = append(out, k)
		}
	}
	want := []string{
		in[0], in[1], in[2],
		"2026-11-27 22:54:50 WARN [4263302573 6ms] 已拒绝连接 github.com:443 · pail-desktop",
		in[6],
		"2026-11-27 22:54:52 WARN [77 0ms] 已拒绝连接 8.8.8.8:443",
		"2026-11-27 22:54:53 WARN [99 0ms] 已拒绝连接",
		in[9],
	}
	if strings.Join(out, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(out, "\n"), strings.Join(want, "\n"))
	}
	// Only so many are remembered.
	for i := 0; i < 3*keep; i++ {
		r.line(fmt.Sprintf("2026-11-27 22:54:50 INFO [%d 0ms] inbound/mixed[m]: inbound connection to x.example:443", 1000+i))
	}
	if len(r.conns) != keep || len(r.order) != keep {
		t.Errorf("remembered %d", len(r.conns))
	}
}
