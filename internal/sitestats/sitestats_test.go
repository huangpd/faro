package sitestats

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"faro/internal/clashapi"
)

func conn(id, host string, up, down int64, chain ...string) clashapi.Conn {
	return clashapi.Conn{ID: id, Host: host, Upload: up, Download: down, Chain: chain}
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func open(t *testing.T) (*Store, *clock, string) {
	t.Helper()
	ck := &clock{time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)}
	path := filepath.Join(t.TempDir(), "traffic.json")
	s, err := Open(path, ck.now)
	if err != nil {
		t.Fatal(err)
	}
	return s, ck, path
}

func find(r Report, site string) Entry {
	for _, e := range r.Sites {
		if e.Site == site {
			return e
		}
	}
	return Entry{}
}

func TestSite(t *testing.T) {
	for in, want := range map[string]string{
		"www.example.com":   "example.com",
		"a.b.example.co.uk": "example.co.uk",
		"Example.COM.":      "example.com",
		"192.0.2.10":        "192.0.2.10", // not "2.10"
		"2001:db8::1":       "2001:db8::1",
		"[2001:db8::1]":     "2001:db8::1",
		"::ffff:192.0.2.1":  "192.0.2.1",
		"intranet":          "intranet",
		"":                  Unattributed,
		"user.github.io":    "user.github.io", // a suffix anyone can register under
		"cdn.jsdelivr.net":  "jsdelivr.net",
	} {
		if got := Site(in); got != want {
			t.Errorf("Site(%q) = %q, want %q", in, got, want)
		}
	}
}

// Each connection's growth goes to its site and route, once.
func TestGrowthIsCountedOnce(t *testing.T) {
	s, _, _ := open(t)
	s.Observe([]clashapi.Conn{
		conn("1", "www.example.com", 100, 1000, "node-a", "route-x"),
		conn("2", "img.example.com", 10, 50, "direct"),
	}, 110, 1050)
	s.Observe([]clashapi.Conn{
		conn("1", "www.example.com", 150, 3000, "node-a", "route-x"),
		conn("2", "img.example.com", 10, 50, "direct"),
	}, 160, 3050)
	r := s.Report(1)
	e := find(r, "example.com")
	if e.Up != 160 || e.Down != 3050 || e.Conns != 2 {
		t.Fatalf("example.com = %+v", e)
	}
	if len(e.Routes) != 2 || e.Routes[0] != (RouteBytes{"route-x", 3150}) || e.Routes[1] != (RouteBytes{"direct", 60}) {
		t.Errorf("routes = %+v", e.Routes)
	}
	if r.Unattributed.Total() != 0 {
		t.Errorf("unattributed = %+v, want none", r.Unattributed)
	}
	if r.Up != 160 || r.Down != 3050 {
		t.Errorf("total = %d/%d", r.Up, r.Down)
	}
	// A site whose connections carried nothing is not listed.
	s.Observe([]clashapi.Conn{conn("3", "quiet.example", 0, 0, "proxy")}, 160, 3050)
	if e := find(s.Report(1), "quiet.example"); e.Site != "" {
		t.Errorf("an empty site is listed: %+v", e)
	}
}

// A connection that came and went between samples shows only in the totals.
func TestWhatNoConnectionAccountsForIsUnattributed(t *testing.T) {
	s, _, _ := open(t)
	s.Observe([]clashapi.Conn{conn("1", "a.com", 10, 10, "proxy")}, 10, 10)
	s.Observe([]clashapi.Conn{conn("1", "a.com", 20, 20, "proxy")}, 70, 520)
	r := s.Report(1)
	if r.Unattributed.Up != 50 || r.Unattributed.Down != 500 {
		t.Errorf("unattributed = %+v", r.Unattributed)
	}
	// Connections a little ahead of the totals in one sample: made up for in
	// the next, never counted twice.
	s.Observe([]clashapi.Conn{conn("1", "a.com", 40, 40, "proxy")}, 80, 530)
	s.Observe([]clashapi.Conn{conn("1", "a.com", 40, 40, "proxy")}, 100, 550)
	r = s.Report(1)
	if r.Up != 100 || r.Down != 550 {
		t.Errorf("total = %d/%d, want the core's 100/550", r.Up, r.Down)
	}
}

// A new core starts its connections and totals from nothing.
func TestANewCoreStartsOver(t *testing.T) {
	for _, said := range []bool{true, false} {
		s, _, _ := open(t)
		s.Observe([]clashapi.Conn{conn("1", "a.com", 500, 500, "proxy")}, 500, 500)
		if said {
			s.Reset()
		}
		// The new core's totals are smaller than the old one's.
		s.Observe([]clashapi.Conn{conn("9", "b.com", 30, 40, "proxy")}, 30, 40)
		r := s.Report(1)
		if e := find(r, "b.com"); e.Up != 30 || e.Down != 40 {
			t.Errorf("reset said %v: b.com = %+v", said, e)
		}
		if r.Up != 530 || r.Down != 540 {
			t.Errorf("reset said %v: total = %d/%d", said, r.Up, r.Down)
		}
	}
}

func TestDaysAreKeptAndAddedUp(t *testing.T) {
	s, ck, path := open(t)
	s.Observe([]clashapi.Conn{conn("1", "a.com", 1, 1, "proxy")}, 1, 1)
	ck.t = ck.t.AddDate(0, 0, 1)
	s.Observe([]clashapi.Conn{conn("1", "a.com", 3, 3, "proxy")}, 3, 3)
	if e := find(s.Report(1), "a.com"); e.Total() != 4 {
		t.Errorf("today = %+v", e)
	}
	if e := find(s.Report(7), "a.com"); e.Total() != 6 || e.Conns != 1 {
		t.Errorf("week = %+v", e)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	// Read back.
	s2, err := Open(path, ck.now)
	if err != nil {
		t.Fatal(err)
	}
	if e := find(s2.Report(7), "a.com"); e.Total() != 6 {
		t.Errorf("read back = %+v", e)
	}
	// Past MaxDays, gone.
	ck.t = ck.t.AddDate(0, 0, MaxDays)
	s3, _ := Open(path, ck.now)
	if r := s3.Report(MaxDays); len(r.Sites) != 0 {
		t.Errorf("old days kept: %+v", r.Sites)
	}
}

func TestClearForgetsTheFile(t *testing.T) {
	s, _, path := open(t)
	s.Observe([]clashapi.Conn{conn("1", "a.com", 5, 5, "proxy")}, 10, 10)
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the file is still there: %v", err)
	}
	if r := s.Report(MaxDays); r.Up+r.Down != 0 {
		t.Errorf("counts kept: %+v", r)
	}
	// What was already counted is not counted again.
	s.Observe([]clashapi.Conn{conn("1", "a.com", 7, 7, "proxy")}, 12, 12)
	if r := s.Report(1); r.Up != 2 || r.Down != 2 {
		t.Errorf("after clearing = %d/%d, want 2/2", r.Up, r.Down)
	}
}

func TestADayKeepsMaxSites(t *testing.T) {
	s, _, _ := open(t)
	var conns []clashapi.Conn
	for i := range MaxSites + 5 {
		conns = append(conns, conn(fmt.Sprint(i), fmt.Sprintf("s%d.example", i), 1, 0, "proxy"))
	}
	s.Observe(conns, int64(len(conns)), 0)
	r := s.Report(1)
	if len(r.Sites) > MaxSites || r.Others.Up == 0 {
		t.Errorf("%d sites, others %+v", len(r.Sites), r.Others)
	}
	if r.Up != int64(len(conns)) {
		t.Errorf("total %d", r.Up)
	}
}
