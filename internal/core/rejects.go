package core

import (
	"path/filepath"
	"regexp"
	"strings"
)

// The core says a connection was rejected only at its debug level, where it
// says much else. It is run at that level, and what it says there is dropped
// but for the rejections, which are put as a warning with the name and the
// program the connection was for: what was refused is seen, and why it
// failed is not to be guessed from a line that is missing.

// connLine is a line about one connection: its time, its id with how long it
// had run, and what is said.
var connLine = regexp.MustCompile(`^(\S+ \S+) (\w+) \[(\d+) ([^\]]*)\] (.*)$`)

// keep is how many connections are remembered, for the name and program of
// one that is then rejected.
const keep = 1024

type conn struct{ to, program string }

type rejects struct {
	conns map[string]conn
	order []string // the ids, oldest first, to forget the oldest
}

// line is what is kept of a line of the core's output: the line itself, a
// rejection said plainly, or nothing (ok false) for the rest of the debug.
func (r *rejects) line(l string) (string, bool) {
	m := connLine.FindStringSubmatch(l)
	if m == nil {
		return l, !strings.Contains(l, " DEBUG ")
	}
	when, level, id, took, msg := m[1], m[2], m[3], m[4], m[5]
	if level == "DEBUG" {
		if msg != "router: connection closed: rejected" {
			return "", false
		}
		c := r.conns[id]
		text := "已拒绝连接"
		if c.to != "" {
			text += " " + c.to
		}
		if c.program != "" {
			text += " · " + c.program
		}
		return when + " WARN [" + id + " " + took + "] " + text, true
	}
	switch {
	case strings.Contains(msg, "inbound connection to "), strings.Contains(msg, "inbound packet connection to "):
		r.note(id, func(c *conn) { c.to = msg[strings.LastIndex(msg, " to ")+4:] })
	case strings.HasPrefix(msg, "router: found process path: "):
		path, _, _ := strings.Cut(strings.TrimPrefix(msg, "router: found process path: "), ", user:")
		r.note(id, func(c *conn) { c.program = filepath.Base(path) })
	}
	return l, true
}

func (r *rejects) note(id string, set func(*conn)) {
	if r.conns == nil {
		r.conns = map[string]conn{}
	}
	c, ok := r.conns[id]
	if !ok {
		r.order = append(r.order, id)
		if len(r.order) > keep {
			delete(r.conns, r.order[0])
			r.order = r.order[1:]
		}
	}
	set(&c)
	r.conns[id] = c
}
