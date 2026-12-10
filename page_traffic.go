package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"faro/internal/engine"
	"faro/internal/rules"
	"faro/internal/sitestats"
)

// The connections page has two views: what is open now, and what each site
// has carried over the last days.
const (
	connTabOpen = iota
	connTabSites
)

// siteSpans are the spans the traffic by site is added up over, in days.
var siteSpans = []struct {
	name string
	days int
}{{"今天", 1}, {"7 天", 7}, {"30 天", sitestats.MaxDays}}

// siteReport is the traffic by site for the span chosen, made again at most
// once a second: the page is drawn each time the connections are sampled.
func (a *app) siteReport() sitestats.Report {
	days := siteSpans[min(max(a.siteSpan, 0), len(siteSpans)-1)].days
	if a.siteRepDays != days || time.Since(a.siteRepAt) >= time.Second {
		a.siteRep = a.eng.SiteTraffic(days)
		a.siteRepDays, a.siteRepAt = days, time.Now()
	}
	return a.siteRep
}

// sitesView is the traffic by site: each site's bytes over the span, the
// routes that carried them, and what no connection accounts for.
func (a *app) sitesView(c *ui.Context, st engine.State) {
	rep := a.siteReport()
	var sites []sitestats.Entry
	for _, e := range rep.Sites {
		if contains(e.Site, a.siteQuery) {
			sites = append(sites, e)
		}
	}

	ui.Row(c).AlignItems(ui.Center).Gap(12).Children(func() {
		names := make([]string, len(siteSpans))
		for i, s := range siteSpans {
			names[i] = s.name
		}
		ui.Segmented(c, &a.siteSpan, names...).Label("统计范围")
		ui.Text(c, fmt.Sprintf("↓ %s   ↑ %s", bytesText(rep.Down), bytesText(rep.Up))).Font(monoFont).FontSize(fsMeta).TextColor(a.k.text2).Grow(1).SingleLine()
		if a.button(c, btnGhost, "trash-2", "清空统计").Clicked() {
			a.siteClearAsk = true
		}
	})
	if a.siteClearAsk && ui.AlertDialog(c, &a.siteClearAsk, "清空站点流量统计？", "这 30 天里每个站点的流量记录都会删掉。", "取消", "清空") == 1 {
		a.eng.ClearSiteTraffic()
		a.siteRepAt = time.Time{}
	}

	if len(rep.Sites) == 0 && rep.Unattributed.Total() == 0 {
		hint := "核心运行时，每个站点的流量会按天记在这里，保留 30 天，只存在本机。"
		if st.Status != engine.Running {
			hint = "核心未运行。" + hint
		}
		a.empty(c, "activity", "还没有流量记录", hint, nil)
		return
	}

	// The rows: the sites, then the bytes of sites past a day's limit, then
	// what no connection accounts for. Neither of the last two is looked for.
	rows := sites
	if a.siteQuery == "" {
		for _, e := range []sitestats.Entry{rep.Others, rep.Unattributed} {
			if e.Total() > 0 {
				rows = append(rows, e)
			}
		}
	}
	var top int64
	for _, e := range rows {
		top = max(top, e.Total())
	}

	a.card(c).Grow(1).Padding(0).Children(func() {
		ui.Row(c).Padding(8, 16).Gap(12).Border(1, ui.Transparent).Children(func() {
			a.col(c, "站点", 0, true, false)
			a.col(c, "出口", 170, false, false)
			a.col(c, "连接", 48, false, true)
			a.col(c, "下载", 78, false, true)
			a.col(c, "上传", 78, false, true)
			a.col(c, "合计", 78, false, true)
		})
		ui.Divider(c)
		if len(rows) == 0 {
			ui.Text(c, "没有符合的站点").FontSize(fsMeta).TextColor(a.k.text2).Padding(16, 16)
			return
		}
		ui.List(c, &a.siteList, len(rows)).ItemKey(func(i int) any { return rows[i].Site }).Grow(1).Rows(func(lr ui.ListRow) {
			c := lr.Context
			e := rows[lr.Index]
			real := e.Site != sitestats.Unattributed && e.Site != sitestats.Others
			name := e.Site
			switch e.Site {
			case sitestats.Unattributed:
				name = "未归属（短连接、DNS）"
			case sitestats.Others:
				name = "其余站点"
			}
			row := ui.ButtonBase(c).Padding(7, 16).Gap(12).AlignItems(ui.Center).Label(name)
			if real {
				row.Cursor(ui.CursorPointer).Tooltip("看 " + e.Site + " 现在的连接")
				if row.Hovered() {
					row.Background(a.k.surface2.Alpha(0.6))
				}
			}
			row.Children(func() {
				ui.Column(c).Grow(1).Gap(4).Children(func() {
					t := mono(ui.Text(c, name).FontSize(fsMeta)).SingleLine().Ellipsis("…")
					if !real {
						t.TextColor(a.k.text2)
					}
					// Its share of the largest: the sizes at a glance.
					ui.Row(c).Height(3).Radius(2).Background(a.k.surface2).Children(func() {
						if top > 0 {
							ui.Box(c).Height(3).Radius(2).Background(a.k.accent.Alpha(0.7)).WidthPercent(float32(e.Total()) * 100 / float32(top))
						}
					})
				})
				mono(ui.Text(c, routesText(e.Routes)).FontSize(fsMeta).TextColor(a.k.text2)).SingleLine().Width(170).Ellipsis("…").Tooltip(routesDetail(e.Routes))
				conns := ""
				if e.Conns > 0 {
					conns = fmt.Sprint(e.Conns)
				}
				mono(ui.Text(c, conns).FontSize(fsMeta).TextColor(a.k.text2)).SingleLine().Width(48).TextAlign(ui.End)
				mono(ui.Text(c, bytesText(e.Down)).FontSize(fsMeta).TextColor(a.k.text2)).SingleLine().Width(78).TextAlign(ui.End)
				mono(ui.Text(c, bytesText(e.Up)).FontSize(fsMeta).TextColor(a.k.text2)).SingleLine().Width(78).TextAlign(ui.End)
				mono(ui.Text(c, bytesText(e.Total())).FontSize(fsMeta)).SingleLine().Width(78).TextAlign(ui.End)
			})
			if real && row.Clicked() {
				// The site's connections now: the other view, looked for by its name.
				a.connTab, a.connQuery, a.connSel = connTabOpen, e.Site, ""
			}
		})
	})
	ui.Text(c, "流量按站点（主域名）每秒记一次，只存在本机，保留 30 天。在两次记录之间开始又结束的连接和 DNS 算作未归属。").FontSize(fsCaption).TextColor(a.k.text2)
}

// routeName is a route's name as the rules write it: the group's tag without
// its prefix, or the built-in target.
func routeName(tag string) string {
	if tag == "" {
		return "—"
	}
	return strings.TrimPrefix(tag, rules.GroupPrefix)
}

// routesText is the routes that carried a site, most first.
func routesText(rs []sitestats.RouteBytes) string {
	if len(rs) == 0 {
		return "—"
	}
	names := make([]string, len(rs))
	for i, r := range rs {
		names[i] = routeName(r.Route)
	}
	return strings.Join(names, " · ")
}

// routesDetail is each route with its bytes.
func routesDetail(rs []sitestats.RouteBytes) string {
	var out []string
	for _, r := range rs {
		out = append(out, routeName(r.Route)+" "+bytesText(r.Bytes))
	}
	return strings.Join(out, "\n")
}
