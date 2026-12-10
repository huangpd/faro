// Package sitestats counts the bytes each site moved through the core, by day
// and by the route that carried them.
//
// The core only lists the connections open now, each with its bytes so far.
// Sampled once a second, each connection's growth since the last sample goes
// to its site. A connection that opened and closed between two samples is
// never seen: its bytes still show in the core's totals, and what the totals
// grew by beyond what the connections account for is kept as unattributed
// (Unattributed, the site ""), with DNS, which the core does not list either.
//
// A site is the registrable domain (www.example.co.uk is example.co.uk), or
// the address when there was no name. The file is, in effect, a history of
// the sites visited: it stays in the data directory, is kept MaxDays, and
// Clear forgets it.
package sitestats

import (
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"

	"faro/internal/clashapi"
)

const (
	// MaxDays is how many days are kept, today included.
	MaxDays = 30
	// MaxSites is how many sites one day keeps; the bytes of the rest go to Others.
	MaxSites = 3000
	// Unattributed is the site of the bytes no open connection accounts for.
	Unattributed = ""
	// Others holds a day's sites past MaxSites.
	Others    = "*"
	dayLayout = "2006-01-02"
)

// Count is what one site moved on one day.
type Count struct {
	Up     int64            `json:"up"`
	Down   int64            `json:"down"`
	Conns  int              `json:"conns,omitempty"`  // connections first seen that day
	Routes map[string]int64 `json:"routes,omitempty"` // up+down by the route that carried them
}

// Store keeps the counts and follows one core's connections. It is safe for
// use by several goroutines.
type Store struct {
	mu    sync.Mutex
	path  string
	now   func() time.Time
	days  map[string]map[string]*Count // by day, then by site
	dirty bool

	// What the current core has been seen to carry, since Reset.
	seen      map[string][2]int64 // up, down by connection id, as last sampled
	totalUp   int64               // the core's totals at the last sample
	totalDown int64
	countedUp int64 // what has gone to sites or to Unattributed since Reset
	countedDn int64
}

type file struct {
	Days map[string]map[string]*Count `json:"days"`
}

// Open reads the counts kept at path; a missing file is no counts. Even when
// the file cannot be read, the Store returned works, from nothing.
func Open(path string, now func() time.Time) (*Store, error) {
	if now == nil {
		now = time.Now
	}
	s := &Store{path: path, now: now, days: map[string]map[string]*Count{}, seen: map[string][2]int64{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return s, err
	}
	if f.Days != nil {
		s.days = f.Days
	}
	s.pruneLocked()
	return s, nil
}

// Site is the name traffic to host is counted under.
func Site(host string) string {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return Unattributed
	}
	if a, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return a.Unmap().String() // an address is its own site
	}
	if s, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return s
	}
	return host // a single label, or a suffix on its own
}

// Reset starts following a new core: its connections and totals start from 0.
func (s *Store) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = map[string][2]int64{}
	s.totalUp, s.totalDown, s.countedUp, s.countedDn = 0, 0, 0, 0
}

// Observe takes one sample of the core: the connections open now, and the
// totals it has carried since it started.
func (s *Store) Observe(conns []clashapi.Conn, totalUp, totalDown int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if totalUp < s.totalUp || totalDown < s.totalDown {
		// The totals went back: another core, which nobody said. Start over with it.
		s.seen = map[string][2]int64{}
		s.countedUp, s.countedDn = 0, 0
	}
	s.totalUp, s.totalDown = totalUp, totalDown
	day := s.dayLocked()
	next := make(map[string][2]int64, len(conns))
	for _, k := range conns {
		last, old := s.seen[k.ID]
		up, down := max(0, k.Upload-last[0]), max(0, k.Download-last[1])
		next[k.ID] = [2]int64{k.Upload, k.Download}
		if up == 0 && down == 0 && old {
			continue
		}
		c := s.siteLocked(day, Site(k.Host))
		if !old {
			c.Conns++
		}
		c.Up += up
		c.Down += down
		if up+down > 0 {
			if c.Routes == nil {
				c.Routes = map[string]int64{}
			}
			c.Routes[route(k.Chain)] += up + down
		}
		s.countedUp += up
		s.countedDn += down
		s.dirty = true
	}
	s.seen = next
	// What the totals grew by that no connection accounts for. Counted against
	// all that was counted so far, so that a sample where the connections ran
	// ahead of the totals is made up for later, not counted twice.
	up, down := max(0, totalUp-s.countedUp), max(0, totalDown-s.countedDn)
	if up > 0 || down > 0 {
		c := s.siteLocked(day, Unattributed)
		c.Up += up
		c.Down += down
		s.countedUp += up
		s.countedDn += down
		s.dirty = true
	}
}

// route is the route a connection was sent to: the group at the end of its
// chain (the chain runs from the exit back to it).
func route(chain []string) string {
	if len(chain) == 0 {
		return ""
	}
	return chain[len(chain)-1]
}

func (s *Store) dayLocked() map[string]*Count {
	key := s.now().Format(dayLayout)
	d := s.days[key]
	if d == nil {
		d = map[string]*Count{}
		s.days[key] = d
		s.pruneLocked()
	}
	return d
}

func (s *Store) siteLocked(day map[string]*Count, site string) *Count {
	c := day[site]
	if c == nil {
		if len(day) >= MaxSites && site != Unattributed {
			site = Others
			if c = day[site]; c != nil {
				return c
			}
		}
		c = &Count{}
		day[site] = c
	}
	return c
}

// pruneLocked forgets the days before the last MaxDays.
func (s *Store) pruneLocked() {
	first := s.now().AddDate(0, 0, -(MaxDays - 1)).Format(dayLayout)
	for d := range s.days {
		if d < first {
			delete(s.days, d)
			s.dirty = true
		}
	}
}

// Save writes the counts, if they changed, in place of the file, whole.
func (s *Store) Save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.dirty {
		return nil
	}
	s.pruneLocked()
	b, err := json.Marshal(file{Days: s.days})
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	s.dirty = false
	return nil
}

// Clear forgets every count, and the file.
func (s *Store) Clear() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.days = map[string]map[string]*Count{}
	s.dirty = false
	// The connections open now keep their place: only their growth from here
	// is counted, not what was already forgotten.
	if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Entry is one site over a span of days.
type Entry struct {
	Site   string
	Up     int64
	Down   int64
	Conns  int
	Routes []RouteBytes // most first
}

// Total is up and down.
func (e Entry) Total() int64 { return e.Up + e.Down }

// RouteBytes is what one route carried for a site.
type RouteBytes struct {
	Route string
	Bytes int64
}

// Report is the sites over a span of days.
type Report struct {
	Sites        []Entry // most bytes first, none empty; Unattributed and Others are not among them
	Others       Entry   // the sites past MaxSites on a day
	Unattributed Entry
	Up, Down     int64 // everything, the two above included
	Since        time.Time
}

// Report adds up the last days days, today included (1 is today).
func (s *Store) Report(days int) Report {
	s.mu.Lock()
	defer s.mu.Unlock()
	days = min(max(days, 1), MaxDays)
	now := s.now()
	start := time.Date(now.Year(), now.Month(), now.Day()-(days-1), 0, 0, 0, 0, now.Location())
	first := start.Format(dayLayout)
	sum := map[string]*Entry{}
	routes := map[string]map[string]int64{}
	var r Report
	r.Since = start
	for d, sites := range s.days {
		if d < first {
			continue
		}
		for site, c := range sites {
			e := sum[site]
			if e == nil {
				e = &Entry{Site: site}
				sum[site] = e
				routes[site] = map[string]int64{}
			}
			e.Up += c.Up
			e.Down += c.Down
			e.Conns += c.Conns
			for rt, n := range c.Routes {
				routes[site][rt] += n
			}
			r.Up += c.Up
			r.Down += c.Down
		}
	}
	for site, e := range sum {
		for rt, n := range routes[site] {
			e.Routes = append(e.Routes, RouteBytes{rt, n})
		}
		sort.Slice(e.Routes, func(i, j int) bool {
			if e.Routes[i].Bytes != e.Routes[j].Bytes {
				return e.Routes[i].Bytes > e.Routes[j].Bytes
			}
			return e.Routes[i].Route < e.Routes[j].Route
		})
		switch site {
		case Unattributed:
			r.Unattributed = *e
		case Others:
			r.Others = *e
		default:
			if e.Total() > 0 { // connections that carried nothing are not traffic
				r.Sites = append(r.Sites, *e)
			}
		}
	}
	sort.Slice(r.Sites, func(i, j int) bool {
		if a, b := r.Sites[i].Total(), r.Sites[j].Total(); a != b {
			return a > b
		}
		return r.Sites[i].Site < r.Sites[j].Site
	})
	return r
}
