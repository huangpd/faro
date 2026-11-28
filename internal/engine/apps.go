package engine

import (
	"context"
	"strings"
	"time"

	"faro/internal/applib"
	"faro/internal/domains"
	"faro/internal/rules"
	"faro/internal/ruleset"
)

// An application on an exit is a group: a name, the exit, and its sites, rule
// sets and other rules. One comes from the library, or is written by hand.

// AddApp puts the library's application id on the exit target. Its rule sets
// that are not here yet are fetched after; until then its sites stand for it.
func (e *Engine) AddApp(target, id string) error {
	a, ok := applib.Find(id)
	if !ok {
		return ErrGroup("规则库里没有 " + id)
	}
	return e.addApp(target, a.Name, id, a.Domains(), a.Sets(), a.Others())
}

// AddCustomApp puts an application written by hand on the exit target: a
// name, and what it is, as sites (example.com), rule sets (geosite-netflix or
// set:geosite-netflix) or kind:value of the rules language, separated by
// spaces or lines; or nothing yet.
func (e *Engine) AddCustomApp(target, name, text string) error {
	sites, sets, others, err := parseItems(applib.Tokens(strings.NewReplacer("，", " ", ",", " ").Replace(text)))
	if err != nil {
		return err
	}
	// It may be empty: a name now, its sites or rule sets added once it is open.
	return e.addApp(target, name, "", sites, sets, others)
}

// SetGroupItems sets what a group holds besides its rule sets: sites
// (example.com) and the rules language's kind:value, each token whole, so a
// program's name may have spaces.
func (e *Engine) SetGroupItems(name string, tokens []string) error {
	sites, sets, others, err := parseItems(tokens)
	if err != nil {
		return err
	}
	err = e.editGroups(func(gs []domains.Group, _ map[string]bool) ([]domains.Group, error) {
		i := findGroup(gs, name)
		if i < 0 {
			return nil, ErrGroup("没有叫 " + name + " 的应用")
		}
		gs[i].Domains = nil
		gs[i].Rules = others
		place(gs, i, sites)
		return gs, nil
	})
	if err != nil || len(sets) == 0 {
		return err
	}
	// A rule set typed in the field is added as the search adds it, and is then
	// shown with the others below the field.
	return e.addSetsTo(name, sets)
}

// SetGroupExcept sets the sites that a group which blocks lets its programs
// reach, directly: sites (example.com, with what is under it) and full:<name>.
func (e *Engine) SetGroupExcept(name string, tokens []string) error {
	var except []string
	for _, tok := range tokens {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		kind, val, ok := strings.Cut(tok, ":")
		if !ok || strings.Contains(tok, "://") {
			kind, val = "domain", tok
		}
		d, good := domains.One(val)
		switch {
		case !good || (kind != "domain" && kind != "full"):
			return ErrGroup("例外只能是域名，或 full:完整域名：" + tok)
		case kind == "full":
			except = append(except, "full:"+d)
		default:
			except = append(except, d)
		}
	}
	return e.editGroups(func(gs []domains.Group, _ map[string]bool) ([]domains.Group, error) {
		i := findGroup(gs, name)
		if i < 0 {
			return nil, ErrGroup("没有叫 " + name + " 的应用")
		}
		gs[i].Except = except
		return gs, nil
	})
}

// addSetsTo puts rule sets in a group: those here at once, the others once
// fetched, as adding an application does.
func (e *Engine) addSetsTo(group string, sets []string) error {
	e.mu.Lock()
	var have, fetch []string
	for _, s := range sets {
		if ruleset.Size(e.setsDir, s) > 0 {
			have = append(have, s)
		} else {
			fetch = append(fetch, s)
		}
	}
	e.mu.Unlock()
	if err := e.putSets(group, have); err != nil {
		return err
	}
	if len(fetch) > 0 {
		go e.fetchSetsFor(group, fetch)
	}
	return nil
}

// Items is what SetGroupItems takes: the group's sites, then its other rules.
func Items(g domains.Group) []string {
	return append(append([]string(nil), g.Domains...), g.Rules...)
}

// parseItems reads tokens as sites, rule sets and other rules, refusing what
// the rules language would not take.
func parseItems(tokens []string) (sites, sets, others []string, err error) {
	for _, tok := range tokens {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		kind, val, ok := strings.Cut(tok, ":")
		if !ok || strings.Contains(tok, "://") {
			kind, val = "domain", tok
			switch {
			case ruleset.Valid(tok):
				kind = "set" // a rule set's name, as the list of them shows it: no site has no dot
			case strings.HasPrefix(tok, "geoip-"):
				return nil, nil, nil, ErrGroup("应用里只能加 geosite- 开头的规则集，" + tok + " 按地址匹配，请写进规则文本")
			}
		}
		switch kind {
		case "domain":
			d, ok := domains.One(val)
			if !ok {
				return nil, nil, nil, ErrGroup("不是域名：" + tok)
			}
			sites = append(sites, d)
		case "set":
			if !ruleset.Valid(val) {
				return nil, nil, nil, ErrGroup("不是规则集：" + val)
			}
			sets = append(sets, val)
		default:
			others = append(others, kind+":"+val)
		}
	}
	head, _ := domains.Head([]domains.Group{{Name: "x", Target: rules.TargetProxy, Rules: others}}, nil)
	if _, errs := rules.Compile(head, nil, nil); errs != nil {
		return nil, nil, nil, ErrGroup(errs[0].Msg)
	}
	return sites, sets, others, nil
}

func (e *Engine) addApp(target, name, id string, sites, sets, others []string) error {
	name = strings.TrimSpace(name)
	e.mu.Lock()
	var have, fetch []string
	for _, s := range sets {
		if ruleset.Size(e.setsDir, s) > 0 {
			have = append(have, s)
		} else {
			fetch = append(fetch, s)
		}
	}
	e.mu.Unlock()
	err := e.editGroups(func(gs []domains.Group, ids map[string]bool) ([]domains.Group, error) {
		switch {
		case name == "" || len([]rune(name)) > 30:
			return nil, ErrGroup("请给应用起个名字，不超过 30 个字")
		case findGroup(gs, name) >= 0:
			return nil, ErrGroup("已经有叫 " + name + " 的应用")
		}
		if err := checkTarget(target, ids); err != nil {
			return nil, err
		}
		gs = append(gs, domains.Group{Name: name, Target: target, App: id, Rules: others})
		place(gs, len(gs)-1, sites)
		return gs, nil
	})
	if err != nil {
		return err
	}
	if err := e.putSets(name, have); err != nil {
		return err
	}
	if len(fetch) > 0 {
		go e.fetchSetsFor(name, fetch)
	}
	return nil
}

// fetchSetsFor fetches rule sets and puts those that came in the group, in one
// change (one restart). What did not come is said; the group works by its
// sites meanwhile. One fetch at a time: applications added together wait their
// turn. The busy line is its own only when nothing else had it: another task's
// is neither overwritten nor cleared.
func (e *Engine) fetchSetsFor(group string, names []string) {
	e.setFetch.Lock()
	defer e.setFetch.Unlock()
	var got, failed []string
	mine := ""
	for _, name := range names {
		e.mu.Lock()
		port := e.proxyPortLocked()
		if e.busy == "" || e.busy == mine {
			mine = "正在取规则集 " + strings.TrimPrefix(name, "geosite-") + "…"
			e.busy = mine
		}
		e.mu.Unlock()
		e.changed()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		err := e.opts.FetchSet(ctx, e.setsDir, name, port)
		cancel()
		if err != nil {
			failed = append(failed, strings.TrimPrefix(name, "geosite-"))
		} else {
			got = append(got, name)
		}
	}
	if err := e.putSets(group, got); err != nil {
		for _, name := range got {
			failed = append(failed, strings.TrimPrefix(name, "geosite-"))
		}
	}
	e.mu.Lock()
	if mine != "" && e.busy == mine {
		e.busy = ""
	}
	if len(failed) > 0 {
		e.err = group + "：规则集 " + strings.Join(failed, "、") + " 没取到，先按它的域名走"
	}
	e.mu.Unlock()
	e.changed()
}
