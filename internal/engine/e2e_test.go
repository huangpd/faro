package engine

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"faro/internal/fixtures"
	"faro/internal/rules"
	"faro/internal/ruleset"
	"faro/internal/sitestats"
)

// The node never dials its destination: even health checks and DNS questions
// terminate here. A marker proves the tunnel reached the expected node.
type boundaryNode struct {
	port int
	tag  string
	mu   sync.Mutex
	seen map[string]int
}

func boundaryAddr(r io.Reader) (string, error) {
	var h [1]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return "", err
	}
	atyp := h[0]
	size := 4
	switch h[0] {
	case 3:
		if _, err := io.ReadFull(r, h[:]); err != nil {
			return "", err
		}
		size = int(h[0])
	case 4:
		size = 16
	case 1:
	default:
		return "", errors.New("bad address")
	}
	b := make([]byte, size+2)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", err
	}
	host := string(b[:size])
	if atyp == 4 || atyp == 1 {
		host = net.IP(b[:size]).String()
	}
	return net.JoinHostPort(host, fmt.Sprint(binary.BigEndian.Uint16(b[size:]))), nil
}
func newBoundaryNode(t *testing.T, tag string) *boundaryNode {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	n := &boundaryNode{port: l.Addr().(*net.TCPAddr).Port, tag: tag, seen: map[string]int{}}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				c.SetDeadline(time.Now().Add(2 * time.Second))
				var h [3]byte
				if _, err := io.ReadFull(c, h[:2]); err != nil {
					return
				}
				io.CopyN(io.Discard, c, int64(h[1]))
				c.Write([]byte{5, 0})
				if _, err := io.ReadFull(c, h[:]); err != nil {
					return
				}
				addr, err := boundaryAddr(c)
				if err != nil {
					return
				}
				if h[1] == 3 {
					u, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
					if err != nil {
						return
					}
					defer u.Close()
					port := u.LocalAddr().(*net.UDPAddr).Port
					c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, byte(port >> 8), byte(port)})
					u.SetReadDeadline(time.Now().Add(time.Second))
					b := make([]byte, 2048)
					size, peer, err := u.ReadFromUDP(b)
					if err != nil {
						return
					}
					dest, err := boundaryAddr(strings.NewReader(string(b[3:size])))
					if err != nil {
						return
					}
					n.mu.Lock()
					n.seen["udp/"+dest]++
					n.mu.Unlock()
					// Echoing the SOCKS datagram proves UDP works in the control probe.
					u.WriteToUDP(b[:size], peer)
					return
				}
				if h[1] != 1 {
					return
				}
				n.mu.Lock()
				n.seen[addr]++
				n.mu.Unlock()
				c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 1})
				fmt.Fprintln(c, tag)
				io.Copy(io.Discard, c)
			}()
		}
	}()
	return n
}

const boundaryRules = "route claude region UK gate noudp noipv6\nroute google region DE\nroute empty region FR\nclaude domain:claude.test\nclaude ipv6 cidr:2001:db8::1/128\nempty domain:empty.test\n"

type boundaryRig struct {
	t      *testing.T
	e      *Engine
	nodes  map[string]*boundaryNode
	path   string
	claude string
}

func newBoundaryRig(t *testing.T) *boundaryRig {
	t.Helper()
	return newBoundaryRigWith(t, nil)
}
func newBoundaryRigWith(t *testing.T, set func(*Options)) *boundaryRig {
	t.Helper()
	// Missing prerequisites are failures here: a green suite must exercise the core.
	for _, p := range []string{"../../bin/sing-box", "../../resources/rulesets/geosite-cn.srs"} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("run fetch-singbox.sh and fetch-rulesets.sh: %v", err)
		}
	}
	r := &boundaryRig{t: t, nodes: map[string]*boundaryNode{}, claude: "UK 01", path: filepath.Join(t.TempDir(), "nodes.json")}
	for _, tag := range []string{"UK 01", "UK 02", "DE 01", "US 01"} {
		r.nodes[tag] = newBoundaryNode(t, tag)
	}
	r.e = newEngineWith(t, (&fakeNetworksetup{}).run, func(o *Options) {
		if set != nil {
			set(o)
		}
		o.RuleSetsFirst = time.Hour
		o.ProbeURL = "http://127.0.0.1:1"
		o.FetchRuleSets = func(context.Context, string, int) (ruleset.Result, error) { return ruleset.Result{}, nil }
		o.FetchSet = func(context.Context, string, string, int) error { return errors.New("offline test") }
	})
	// IPv4-mapped literals still dial 127.0.0.1; the subscription parser
	// otherwise treats a loopback server as a provider notice.
	r.writeNodes("UK 01", "UK 02", "DE 01", "US 01")
	r.e.addAndWait(t, r.path, 4)
	if err := r.e.SetMixedPort(freePort(t)); err != nil {
		t.Fatal(err)
	}
	r.apply(boundaryRules)
	r.e.Start()
	r.assertInvariants()
	return r
}
func (r *boundaryRig) writeNodes(tags ...string) {
	r.t.Helper()
	var b strings.Builder
	b.WriteString(`{"outbounds":[`)
	for i, tag := range tags {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"type":"socks","tag":%q,"server":"::ffff:127.0.0.1","server_port":%d}`, tag, r.nodes[tag].port)
	}
	b.WriteString("]}")
	if err := os.WriteFile(r.path, []byte(b.String()), 0600); err != nil {
		r.t.Fatal(err)
	}
}
func (r *boundaryRig) apply(text string) {
	r.t.Helper()
	if errs := r.e.ApplyRules(text); len(errs) > 0 {
		r.t.Fatal(errs)
	}
}
func (r *boundaryRig) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}
func (r *boundaryRig) ready() {
	r.t.Helper()
	// Choose and SetGate update the controller asynchronously; the state
	// becomes visible before that request settles. Probe only once it has.
	waitFor(r.t, "a running engine with settled selectors", func() bool {
		st := r.e.State()
		if st.Status != Running {
			return false
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		ps, err := r.e.core.API().Proxies(ctx)
		if err != nil {
			return false
		}
		for _, route := range st.Plan.Routes {
			if len(route.Nodes) == 0 || len(route.Exit) > 0 {
				continue
			}
			if ps[route.Group()].Now != nodeOf(route) {
				return false
			}
		}
		if pick := st.Choices["proxy"]; pick != "" && ps["proxy"].Now != pick {
			return false
		}
		return true
	})
}
func (r *boundaryRig) counts(addr string) map[string]int {
	out := map[string]int{}
	for tag, n := range r.nodes {
		n.mu.Lock()
		out[tag] = n.seen[addr]
		n.mu.Unlock()
	}
	return out
}
func (r *boundaryRig) expect(addr, want string) {
	r.t.Helper()
	r.ready()
	before := r.counts(addr)
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", r.e.State().MixedPort), time.Second)
	if err != nil {
		r.t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(time.Second))
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", addr, addr)
	br := bufio.NewReader(c)
	status, _ := br.ReadString('\n')
	for {
		s, err := br.ReadString('\n')
		if err != nil || s == "\r\n" {
			break
		}
	}
	// Complete sniffing immediately instead of waiting for its idle timeout.
	fmt.Fprint(c, "GET / HTTP/1.0\r\n\r\n")
	marker, readErr := br.ReadString('\n')
	marker = strings.TrimSpace(marker)
	if want == "" {
		if readErr == nil || os.IsTimeout(readErr) {
			r.t.Errorf("%s not refused: %q %v", addr, marker, readErr)
		}
	} else if marker != want {
		r.t.Errorf("%s: got %q (%s, %v), want %s", addr, marker, strings.TrimSpace(status), readErr, want)
	}
	after := r.counts(addr)
	for tag, n := range after {
		delta := n - before[tag]
		expected := 0
		if tag == want {
			expected = 1
		}
		if delta != expected {
			r.t.Errorf("%s reached %s %d times, want %d", addr, tag, delta, expected)
		}
	}
}

// Every mutation is followed by these independent sentinels. Warnings are
// justified against current nodes, saved choices and gates, never a snapshot.
func (r *boundaryRig) assertInvariants() {
	r.t.Helper()
	r.ready()
	r.expect("claude.test:443", r.claude)
	r.expect("empty.test:443", "")
	r.expectUDP("claude.test", "")
	r.expect("[2001:db8::1]:443", "")
	st := r.e.State()
	if st.Plan == nil {
		r.t.Fatal(st.PlanErrors)
	}
	// A route's guards extend to every application on it, even when another
	// application's order or matchers change in the same scenario.
	for _, g := range st.Groups {
		for _, route := range st.Plan.Routes {
			if route.ID != g.Target {
				continue
			}
			if route.NoUDP {
				for _, host := range g.Domains {
					r.expectUDP(host, "")
				}
			}
			for _, item := range g.Rules {
				kind, value, ok := strings.Cut(item, ":")
				if !ok {
					continue
				}
				if kind == "full" && route.NoUDP {
					r.expectUDP(value, "")
				}
				if kind == "cidr" && route.NoIPv6 {
					prefix, err := netip.ParsePrefix(value)
					if err == nil && prefix.Addr().Is6() && !prefix.Addr().IsLoopback() && !prefix.Addr().IsPrivate() {
						r.expect(net.JoinHostPort(prefix.Addr().String(), "443"), "")
					}
				}
			}
		}
	}

	for _, w := range st.Plan.Warnings {
		explained := false
		for _, route := range st.Plan.Routes {
			if !strings.HasPrefix(w, "出口 "+route.ID+"：") {
				continue
			}
			switch {
			case strings.Contains(w, "没有节点符合"):
				explained = len(route.Nodes) == 0
			case strings.Contains(w, "熔断门已关闭"):
				explained = route.Closed
			default:
				pick := st.Choices[route.ID]
				explained = pick != ""
				for _, n := range st.Nodes {
					if n.Tag == pick {
						explained = false
					}
				}
			}
		}
		if !explained {
			r.t.Errorf("stale warning: %s", w)
		}
	}
}

func TestADisappearingNodeKeepsItsPickAndUsesItWhenItReturns(t *testing.T) {
	r := newBoundaryRig(t)
	r.e.Choose("claude", "UK 02")
	r.claude = "UK 02"
	r.assertInvariants()
	r.writeNodes("UK 01", "DE 01", "US 01")
	r.e.RefreshSubscription(r.e.State().Subs[0].ID)
	waitFor(t, "refresh", func() bool { return len(r.e.State().Nodes) == 3 && r.e.State().Busy == "" })
	r.claude = "UK 01"
	r.assertInvariants()
	if r.e.State().Choices["claude"] != "UK 02" {
		t.Error("missing pick forgotten")
	}
	r.writeNodes("UK 01", "UK 02", "DE 01", "US 01")
	r.e.RefreshSubscription(r.e.State().Subs[0].ID)
	waitFor(t, "return", func() bool { return len(r.e.State().Nodes) == 4 && r.e.State().Busy == "" })
	r.claude = "UK 02"
	r.assertInvariants()
	r.e.RemoveSubscription(r.e.State().Subs[0].ID)
	waitFor(t, "removal", func() bool { return len(r.e.State().Nodes) == 0 && r.e.State().Busy == "" })
	r.claude = ""
	r.assertInvariants()
}
func TestARenamedExitKeepsItsAppsPicksAndGateUntilTheAppsMove(t *testing.T) {
	r := newBoundaryRig(t)
	r.must(r.e.AddCustomApp("google", "Google", "google.test"))
	r.assertInvariants()
	r.e.Choose("google", "DE 01")
	r.assertInvariants()
	r.apply(strings.ReplaceAll(boundaryRules, "google", "search"))
	r.assertInvariants()
	r.expect("google.test:443", "DE 01")
	if r.e.State().Groups[0].Target != "search" || r.e.State().Choices["search"] != "DE 01" {
		t.Error("rename lost app or pick")
	}
	if errs := r.e.DeleteRoute("search"); len(errs) == 0 {
		t.Error("deleted exit with app")
	}
	r.assertInvariants()
	r.must(r.e.SetGroupTarget("Google", "claude"))
	r.assertInvariants()
	r.expect("google.test:443", "UK 01")
	if errs := r.e.DeleteRoute("search"); len(errs) > 0 {
		t.Fatal(errs)
	}
	r.assertInvariants()
	r.e.SetGate("claude", true)
	r.claude = ""
	r.assertInvariants()
	r.expect("google.test:443", "")
	r.e.SetGate("claude", false)
	r.claude = "UK 01"
	r.assertInvariants()
}
func TestAnOrphanAppIsShownBlockedAndCanBeMoved(t *testing.T) {
	r := newBoundaryRig(t)
	r.must(r.e.AddCustomApp("google", "Google", "google.test"))
	r.assertInvariants()
	r.apply(strings.ReplaceAll(boundaryRules, "route google region DE\n", "route other region US\nroute another region DE\n"))
	r.assertInvariants()
	r.expect("google.test:443", "")
	if r.e.State().GroupErrors["Google"] == "" {
		t.Error("orphan not shown")
	}
	r.must(r.e.SetGroupTarget("Google", "other"))
	r.assertInvariants()
	r.expect("google.test:443", "US 01")
}
func TestAppOrderDeterminesOverlapsAndBeatsOrdinaryText(t *testing.T) {
	r := newBoundaryRig(t)
	// Between two ordinary exits, the list's order decides.
	r.apply(boundaryRules + "route other region US\n")
	r.must(r.e.AddCustomApp("google", "First", "shared.test"))
	r.must(r.e.AddCustomApp("other", "Second", "nested.shared.test"))
	r.assertInvariants()
	r.expect("nested.shared.test:443", "DE 01")
	waitFor(t, "reported overlap", func() bool { return len(r.e.State().Overlaps) > 0 })
	r.must(r.e.MoveGroup("Second", -1))
	r.assertInvariants()
	r.expect("nested.shared.test:443", "US 01")
	r.apply(boundaryRules + "route other region US\ngoogle domain:shared.test\n")
	r.assertInvariants()
	r.expect("nested.shared.test:443", "US 01")
	// An application on a protected (gated) exit wins wherever it is in the list.
	r.must(r.e.AddCustomApp("claude", "Third", "deep.nested.shared.test"))
	r.assertInvariants()
	r.expect("deep.nested.shared.test:443", "UK 01")
	waitFor(t, "the protected app decides", func() bool {
		for _, o := range r.e.State().Overlaps {
			if o.Winner == "Third" {
				return true
			}
		}
		return false
	})
}
func TestAnInvalidChangeKeepsTheLastGoodCoreAndRestartKeepsRouting(t *testing.T) {
	r := newBoundaryRig(t)
	r.must(r.e.NewGroup("Google", "google", "google.test"))
	r.assertInvariants()
	before := r.e.State().RulesText
	if errs := r.e.ApplyRules(boundaryRules + "not-a-target domain:google.test\n"); len(errs) == 0 {
		t.Fatal("invalid change accepted")
	}
	r.assertInvariants()
	r.expect("google.test:443", "DE 01")
	if r.e.State().RulesText != before {
		t.Error("invalid text replaced last good text")
	}
	r.e.Restart()
	r.assertInvariants()
	r.expect("google.test:443", "DE 01")
	// Reopen the on-disk state too: restarting just the core would miss a
	// choice or an application which was changed only in memory.
	opts := r.e.opts
	r.e.Close()
	var err error
	r.e, err = New(opts)
	r.must(err)
	t.Cleanup(r.e.Close)
	r.e.Start()
	r.assertInvariants()
	r.expect("google.test:443", "DE 01")
}
func TestExportAndImportKeepTheSameRoutingOnAFreshEngine(t *testing.T) {
	r := newBoundaryRig(t)
	r.must(r.e.AddCustomApp("google", "Google", "google.test"))
	r.assertInvariants()
	r.e.Choose("proxy", "US 01")
	r.assertInvariants()
	r.e.Choose("claude", "UK 02")
	r.claude = "UK 02"
	r.assertInvariants()
	r.apply(boundaryRules + fmt.Sprintf("google process:%q full:process.test\ngoogle process:not-this-program full:other-process.test\n", filepath.Base(os.Args[0])))
	r.assertInvariants()
	b, err := r.e.ExportConfig("test")
	r.must(err)
	probes := []struct{ addr, network, want string }{{"claude.test:443", "tcp", "UK 02"}, {"google.test:443", "tcp", "DE 01"}, {"process.test:443", "tcp", "DE 01"}, {"other-process.test:443", "tcp", "US 01"}, {"empty.test:443", "tcp", ""}, {"[2001:db8::1]:443", "tcp", ""}, {"claude.test", "udp", ""}, {"google.test", "udp", "DE 01"}}
	probe := func(addr, network, want string) {
		if network == "udp" {
			r.expectUDP(addr, want)
		} else {
			r.expect(addr, want)
		}
	}
	for _, p := range probes {
		probe(p.addr, p.network, p.want)
	}
	choices := r.e.State().Choices
	r.e.Close()
	r.e = newEngineWith(t, (&fakeNetworksetup{}).run, func(o *Options) { o.RuleSetsFirst = time.Hour; o.ProbeURL = "http://127.0.0.1:1" })
	_, err = r.e.ImportConfig(b)
	r.must(err)
	r.e.Start()
	r.assertInvariants()
	for _, p := range probes {
		probe(p.addr, p.network, p.want)
	}
	if !reflect.DeepEqual(choices, r.e.State().Choices) {
		t.Error("import changed picks")
	}
}

func (r *boundaryRig) expectUDP(host, want string) {
	r.t.Helper()
	r.ready()
	addr := host + ":443"
	before := r.counts("udp/" + addr)
	c, err := dial(r.e.State().MixedPort)
	r.must(err)
	defer c.Close()
	c.SetDeadline(time.Now().Add(time.Second))
	c.Write([]byte{5, 1, 0})
	var h [3]byte
	_, err = io.ReadFull(c, h[:2])
	r.must(err)
	c.Write([]byte{5, 3, 0, 1, 127, 0, 0, 1, 0, 0})
	_, err = io.ReadFull(c, h[:])
	r.must(err)
	relay, err := boundaryAddr(c)
	r.must(err)
	peer, err := net.ResolveUDPAddr("udp4", relay)
	r.must(err)
	u, err := net.DialUDP("udp4", nil, peer)
	r.must(err)
	defer u.Close()
	u.SetDeadline(time.Now().Add(100 * time.Millisecond))
	packet := append([]byte{0, 0, 0, 3, byte(len(host))}, []byte(host)...)
	packet = append(packet, 1, 187, 'x')
	_, err = u.Write(packet)
	r.must(err)
	b := make([]byte, 1024)
	_, err = u.Read(b)
	if want != "" && err != nil {
		r.t.Errorf("UDP %s did not reach %s: %v", host, want, err)
	}
	if want == "" && err == nil {
		r.t.Errorf("guarded UDP %s answered", host)
	}
	after := r.counts("udp/" + addr)
	for tag, count := range after {
		expected := 0
		if tag == want {
			expected = 1
		}
		if count-before[tag] != expected {
			r.t.Errorf("UDP %s reached %s %d times, want %d", host, tag, count-before[tag], expected)
		}
	}
}
func TestEveryAppOnAGuardedRouteRejectsUDPDespiteOverlappingApps(t *testing.T) {
	r := newBoundaryRig(t)
	r.must(r.e.AddCustomApp("google", "Control", "udp-control.test"))
	r.assertInvariants()
	r.expectUDP("udp-control.test", "DE 01")
	for _, name := range []string{"one.test", "two.test"} {
		r.must(r.e.AddCustomApp("claude", name, name))
		r.assertInvariants()
		r.expect(name+":443", "UK 01")
		r.expectUDP(name, "")
	}
	r.must(r.e.AddCustomApp("google", "Broad", "full:one.test full:two.test"))
	r.assertInvariants()
	r.must(r.e.MoveGroup("Broad", -2))
	r.assertInvariants()
	r.expectUDP("one.test", "")
	r.expectUDP("two.test", "")
}
func TestExitAddressChecksOpenOnlyForTheAllowedRange(t *testing.T) {
	var mu sync.Mutex
	ip := "203.0.113.1"
	var answerErr error
	// The existing ExitIP seam changes only the observed public address; all
	// routing assertions still traverse the real core and the fake node.
	r := newBoundaryRigWith(t, func(o *Options) {
		o.ExitIP = func(context.Context, string) (string, error) { mu.Lock(); defer mu.Unlock(); return ip, answerErr }
	})

	r.apply(boundaryRules + "route checked region US exit:198.51.100.0/24\nchecked domain:checked.test\n")
	r.assertInvariants()
	check := func(next string, err error, want string) {
		t.Helper()
		mu.Lock()
		ip, answerErr = next, err
		mu.Unlock()
		before := r.e.State().Exits["checked"].At
		r.e.CheckExits()
		waitFor(t, "exit check", func() bool { c := r.e.State().Exits["checked"]; return c.At.After(before) && !c.Checking })
		waitFor(t, "check selector", func() bool {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			ps, e := r.e.core.API().Proxies(ctx)
			if e != nil {
				return false
			}
			chosen := rules.GateTag
			if want != "" {
				chosen = want
			}
			return ps["route-checked"].Now == chosen
		})
		r.assertInvariants()
		r.expect("checked.test:443", want)
	}
	check("203.0.113.1", nil, "")
	check("198.51.100.7", nil, "US 01")
	check("203.0.113.2", nil, "")
	check("", errors.New("offline"), "")
}

func TestAMissingRuleSetSkipsTheWholeRuleWithoutWideningIt(t *testing.T) {
	r := newBoundaryRig(t)
	// If only the missing matcher were dropped, this would catch every name.
	r.apply(boundaryRules + "google domain:missing.test set:geosite-not-installed\n")
	r.assertInvariants()
	r.e.Choose("proxy", "US 01")
	r.assertInvariants()
	r.expect("missing.test:443", "US 01")
	if len(r.e.State().Notes) == 0 {
		t.Error("missing set not explained")
	}
}
func TestIPv6GuardsRejectAnAppAddressBeforeAnotherAppClaimsIt(t *testing.T) {
	r := newBoundaryRig(t)
	r.must(r.e.AddCustomApp("claude", "IPv6", "cidr:2001:db8::2/128"))
	r.assertInvariants()
	r.expect("[2001:db8::2]:443", "")
	r.must(r.e.AddCustomApp("google", "Other IPv6", "cidr:2001:db8::2/128"))
	r.assertInvariants()
	r.must(r.e.MoveGroup("Other IPv6", -1))
	r.assertInvariants()
	r.expect("[2001:db8::2]:443", "")
}
func TestTheProxyPortFindsTheCallingProcessWithoutStealingOtherSites(t *testing.T) {
	r := newBoundaryRig(t)
	r.e.Choose("proxy", "US 01")
	r.assertInvariants()
	r.apply(boundaryRules + fmt.Sprintf("google process:%q full:process.test\n", filepath.Base(os.Args[0])))
	r.assertInvariants()
	r.expect("process.test:443", "DE 01")
}

func boundaryAccountRules() string {
	// The fixture's IPv4 DNS lookup cannot be answered by a fake SOCKS node;
	// core/routing_test.go tests that lookup separately with keepIPv4.
	text := strings.ReplaceAll(fixtures.AIAccounts(), " gate ipv4", " gate")
	return "block udp domain:claude.test\nblock ipv6 cidr:2001:db8::1/128\n" + text + "\nroute empty region FR\nclaude domain:claude.test\nempty domain:empty.test\n"
}

func TestTheAccountFixtureKeepsItsExitAndGateThroughTheEngine(t *testing.T) {
	r := newBoundaryRig(t)
	text := boundaryAccountRules()
	r.apply(text)
	r.assertInvariants()
	for _, host := range []string{"claude.ai", "api.anthropic.com", "claude.com"} {
		r.expect(host+":443", "UK 01")
		r.expectUDP(host, "")
	}
	r.expect("gemini.google.com:443", "DE 01")
	r.e.SetGate("claude", true)
	r.claude = ""
	r.assertInvariants()
	r.expect("api.anthropic.com:443", "")
	r.e.SetGate("claude", false)
	r.claude = "UK 01"
	r.assertInvariants()
	r.expect("api.anthropic.com:443", "UK 01")
}

func TestFirstTextRunsBeforeAppsButAfterUDPAndIPv6Guards(t *testing.T) {
	r := newBoundaryRig(t)
	r.must(r.e.NewGroup("Google", "google", "first.test"))
	r.assertInvariants()
	r.expect("first.test:443", "DE 01")
	r.apply(boundaryRules + "route other region US\nother first domain:first.test\ngoogle first udp domain:claude.test\ngoogle first ipv6 cidr:2001:db8::1/128\n")
	r.assertInvariants()
	r.expect("first.test:443", "US 01")
	// A missing set cannot turn a narrow first line into an unconditional one.
	r.apply(r.e.State().RulesText + "google first domain:claude.test set:geosite-not-installed\n")
	r.assertInvariants()
	r.expect("first.test:443", "US 01")
}

func TestAnExitFilterChangeForgetsItsOldPickAndAnEmptyFilterBlocks(t *testing.T) {
	r := newBoundaryRig(t)
	r.must(r.e.AddCustomApp("google", "Google", "google.test"))
	r.assertInvariants()
	r.e.Choose("google", "DE 01")
	r.assertInvariants()
	r.expect("google.test:443", "DE 01")
	if errs := r.e.EditRoute("google", func(rl *rules.RouteLine) { rl.Arg = "US" }); len(errs) > 0 {
		t.Fatal(errs)
	}
	r.assertInvariants()
	r.expect("google.test:443", "US 01")
	if pick := r.e.State().Choices["google"]; pick != "" {
		t.Errorf("old pick kept: %q", pick)
	}
	if errs := r.e.EditRoute("google", func(rl *rules.RouteLine) { rl.Arg = "FR" }); len(errs) > 0 {
		t.Fatal(errs)
	}
	r.assertInvariants()
	r.expect("google.test:443", "")
}

func TestABlockAppPrecedesEveryOtherAppRegardlessOfItsNumber(t *testing.T) {
	r := newBoundaryRig(t)
	r.must(r.e.AddCustomApp("google", "Allowed", "full:blocked.test"))
	r.assertInvariants()
	// More than ten groups catches both lexical-number sorting and simply
	// keeping a block application at the position where it was added.
	for i := 2; i < 12; i++ {
		r.must(r.e.NewGroup(fmt.Sprintf("App %d", i), "google", ""))
		r.assertInvariants()
	}
	r.must(r.e.AddCustomApp("block", "App 12", "full:blocked.test"))
	r.assertInvariants()
	r.expect("blocked.test:443", "")
	r.must(r.e.MoveGroup("App 12", -10))
	r.assertInvariants()
	r.expect("blocked.test:443", "")
}

var boundaryLogLine = regexp.MustCompile(`\[(\d+) [^\]]*\] (.*)$`)

// A direct destination needs DNS, which this offline rig deliberately cannot
// answer. The outbound log records the routing decision before that lookup;
// correlate the inbound's id so a DNS query or another connection cannot pass.
func (r *boundaryRig) expectDecision(addr, want string) {
	r.t.Helper()
	r.ready()
	before := len(r.e.Logs())
	counts := r.counts(addr)
	c, err := dial(r.e.State().MixedPort)
	r.must(err)
	defer c.Close()
	c.SetDeadline(time.Now().Add(time.Second))
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\nGET / HTTP/1.0\r\n\r\n", addr, addr)
	decision := ""
	waitFor(r.t, "routing decision for "+addr, func() bool {
		logs := r.e.Logs()
		if len(logs) < before {
			return false
		}
		lines := logs[before:]
		id := ""
		for _, line := range lines {
			m := boundaryLogLine.FindStringSubmatch(line)
			if m != nil && strings.HasSuffix(m[2], "inbound connection to "+addr) {
				id = m[1]
				break
			}
		}
		if id == "" {
			return false
		}
		for _, line := range lines {
			m := boundaryLogLine.FindStringSubmatch(line)
			if m == nil || m[1] != id {
				continue
			}
			msg := m[2]
			switch {
			case strings.HasPrefix(msg, "outbound/direct[direct]: outbound connection to "+addr):
				decision = "direct"
			case strings.HasPrefix(msg, "已拒绝连接 "+addr):
				decision = "refused"
			case strings.HasPrefix(msg, "outbound/socks[") && strings.Contains(msg, addr):
				decision = "node"
			}
		}
		return decision != ""
	})
	if decision != want {
		r.t.Errorf("%s decision %s, want %s", addr, decision, want)
	}
	if !reflect.DeepEqual(counts, r.counts(addr)) {
		r.t.Errorf("%s reached a node despite expected %s", addr, want)
	}
}

func TestExceptSitesGoDirectOnlyForTheBlockingAppsOwnPrograms(t *testing.T) {
	r := newBoundaryRig(t)
	r.e.Choose("proxy", "US 01")
	r.assertInvariants()
	self := "process:" + filepath.Base(os.Args[0])
	r.must(r.e.AddCustomApp("block", "Account", self+" full:blocked.invalid"))
	r.claude = ""
	r.assertInvariants()
	r.must(r.e.SetGroupExcept("Account", []string{"full:allowed.invalid"}))
	r.assertInvariants()
	r.expectDecision("allowed.invalid:443", "direct")
	r.expectDecision("blocked.invalid:443", "refused")
	r.expectDecision("other.invalid:443", "refused")
	// Export and import preserve the program-scoped direct exception too.
	b, err := r.e.ExportConfig("test")
	r.must(err)
	r.e.Close()
	r.e = newEngineWith(t, (&fakeNetworksetup{}).run, func(o *Options) { o.RuleSetsFirst = time.Hour; o.ProbeURL = "http://127.0.0.1:1" })
	_, err = r.e.ImportConfig(b)
	r.must(err)
	r.e.Start()
	r.assertInvariants()
	r.expectDecision("allowed.invalid:443", "direct")
	// The same site from this program is no longer excepted when the app names
	// a different program. It must take the proxy, rather than go direct.
	r.must(r.e.SetGroupItems("Account", []string{"process:not-this-test-program", "full:blocked.invalid"}))
	r.claude = "UK 01"
	r.assertInvariants()
	r.expect("allowed.invalid:443", "US 01")
	r.expectDecision("blocked.invalid:443", "refused")
	r.must(r.e.SetGroupItems("Account", []string{self, "full:blocked.invalid"}))
	r.claude = ""
	r.assertInvariants()
	if err := r.e.SetGroupExcept("Account", []string{"cidr:127.0.0.1/32"}); err == nil {
		t.Error("non-domain exception accepted")
	}
	r.assertInvariants()
	r.expectDecision("allowed.invalid:443", "direct")
	r.must(r.e.SetGroupExcept("Account", nil))
	r.assertInvariants()
	r.expectDecision("allowed.invalid:443", "refused")
}

// An empty application sends nothing anywhere, so it does not hold up
// deleting its exit: it goes with it.
func TestAnEmptyAppDoesNotPreventDeletingItsExit(t *testing.T) {
	r := newBoundaryRig(t)
	r.must(r.e.NewGroup("Empty", "google", ""))
	r.assertInvariants()
	if errs := r.e.DeleteRoute("google"); len(errs) > 0 {
		t.Errorf("empty app prevented deleting its exit: %v", errs)
	}
	r.assertInvariants()
}

// An application on a protected (gated) exit is checked before every other
// one but those that block: a broader one cannot take its traffic, whether
// its gate is shut or open.
func TestABroaderAppCannotStealTrafficFromAClosedProtectedRoute(t *testing.T) {
	r := newBoundaryRig(t)
	r.apply(boundaryAccountRules())
	r.assertInvariants()
	r.e.SetGate("claude", true)
	r.claude = ""
	r.assertInvariants()
	// The app appears before the text; a closed account route must not leak
	// through a more general application which happens to claim its domain.
	r.must(r.e.AddCustomApp("google", "Broad", "claude.ai"))
	r.assertInvariants()
	r.expect("claude.ai:443", "")
	r.e.SetGate("claude", false)
	r.claude = "UK 01"
	r.assertInvariants()
	r.expect("claude.ai:443", "UK 01")
}

// What a connection carries is counted under its site and the route that
// carried it, while nobody watches the connections; and kept across a restart.
func TestTrafficIsCountedBySiteAndRouteWithoutAWatcher(t *testing.T) {
	r := newBoundaryRig(t)
	r.ready()
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", r.e.State().MixedPort), time.Second)
	r.must(err)
	defer c.Close()
	fmt.Fprintf(c, "CONNECT www.claude.test:443 HTTP/1.1\r\nHost: www.claude.test:443\r\n\r\n")
	br := bufio.NewReader(c)
	if status, _ := br.ReadString('\n'); !strings.Contains(status, "200") {
		t.Fatalf("CONNECT: %q", status)
	}
	r.must(func() error { _, err := c.Write(make([]byte, 20000)); return err }())
	site := func() sitestats.Entry {
		for _, e := range r.e.SiteTraffic(1).Sites {
			if e.Site == "claude.test" {
				return e
			}
		}
		return sitestats.Entry{}
	}
	waitFor(t, "the bytes counted under the site", func() bool { return site().Up >= 20000 })
	if e := site(); len(e.Routes) == 0 || e.Routes[0].Route != "route-claude" {
		t.Errorf("routes = %+v, want route-claude first", e.Routes)
	}
	if n := len(r.e.State().Conns); n != 0 {
		t.Errorf("%d connections listed while nobody watches", n)
	}
	c.Close()
	// A restart saves what was counted, and starts the new core from nothing.
	r.e.Restart()
	r.ready()
	if e := site(); e.Up < 20000 || e.Up > 30000 {
		t.Errorf("after a restart = %+v", e)
	}
	r.e.ClearSiteTraffic()
	if rep := r.e.SiteTraffic(sitestats.MaxDays); len(rep.Sites) != 0 {
		t.Errorf("kept after clearing: %+v", rep.Sites)
	}
}
