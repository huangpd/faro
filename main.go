// Faro: a native macOS client for sing-box. This file only wires the
// engine (internal/engine) to a window and a menu-bar item; what Faro does
// is the engine's, what it looks like is in pages.go and tray.go.
package main

import (
	_ "embed"
	"log"
	"os"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"faro/internal/domains"
	"faro/internal/engine"
	"faro/internal/geo"
	"faro/internal/rules"
	"faro/internal/sitestats"
	"sync/atomic"
)

// trayIcon is Faro's lighthouse as a template image: black on transparent,
// which macOS tints for a light or a dark menu bar (go run ./cmd/genicon).
//
//go:embed resources/tray.png
var trayIcon []byte

// app is the interface's state. What Faro knows is in the engine, read as a
// snapshot (eng.State()) once per frame; here is only what a person is in the
// middle of: which page, what is typed, where a list is scrolled.
type app struct {
	eng  *engine.Engine
	win  *mygo.Window
	tray *mygo.Tray

	menuSig string // what the tray's menu was last built from
	title   string // the menu-bar title last set
	titleAt time.Time

	here    *geo.Point         // where this Mac is taken to be, for the maps
	mapLand *mapLayer          // the land, drawn once
	mapRuns map[string]*mapRun // each lane's arc

	k    tokens // the design tokens of this frame
	page page

	subURL    string
	expanded  map[string]bool // lanes with their nodes shown
	rulesEdit string
	rulesErrs []rules.Error
	rulesTab  int // tabExits, tabOrder or tabText

	exitOpen               map[string]bool       // exit cards unfolded
	exitEdit               map[string]*exitDraft // exit cards with their settings open
	groups                 []domains.Group       // the groups, as last drawn
	groupErrs              map[string]string     // why a group is not in force, by name, as last drawn
	exceptTokens           map[string]*[]string  // the field of each blocking application's exceptions
	addingTo               string                // the exit whose「添加应用」is open
	appQuery               string
	appErr                 string
	customName, customText string
	removeApp              string // the application asked about removing
	removeAsk              bool
	newExit                newExitForm
	delExit                string // the exit asked about deleting
	delExitAsk             bool
	exitErr                string // why an exit was not deleted

	orderFor  string          // what the order was worked out for
	order     []engine.Step   // the rules in force, as the core checks them
	orderOpen map[string]bool // the blocks of the order opened to their steps
	appOpen   map[string]bool // the applications opened to be edited, by name

	rulesOpen       bool // the text is open to editing
	showConfig      bool
	unlockAsk       bool
	rulesCode       *editor.State // the rules text in a code editor
	rulesSeen       string        // the text the editor was last made the same as
	rulesVer        uint64        // the buffer's version then
	rulesMarked     uint64        // the version the mistakes were last marked at
	rulesMarkedErrs int

	domTokens map[string]*[]string // each group's sites, as the field holds them
	setQuery  map[string]*string   // each group's rule-set search

	previewFor   string // what the preview was made from
	previewText  string
	previewLines []string
	previewList  ui.ListState

	dnsSel      map[string]*string // the DNS drop-downs, by side
	portText    string             // the port field, while it is being edited
	portEditing bool
	portErr     string
	dnsErr      string

	connQuery string
	connSel   string // the connection whose "why" is shown
	connList  ui.ListState
	connTab   int // connTabOpen or connTabSites

	siteSpan     int // which of siteSpans
	siteQuery    string
	siteList     ui.ListState
	siteClearAsk bool
	siteRep      sitestats.Report // the last one made, and when, for which span
	siteRepAt    time.Time
	siteRepDays  int

	cfg   configState // the configuration's export and import
	cfgIO configIO

	login    loginItem // nil where there is none to set: in tests, unless given one
	loginErr string

	logLevel int // 0 all, 1 info and up, 2 warnings and up, 3 errors
	logQuery string
	logList  ui.ListState
}

func newApp(eng *engine.Engine) *app {
	return &app{eng: eng, expanded: map[string]bool{}, exitOpen: map[string]bool{}, exitEdit: map[string]*exitDraft{}, dnsSel: map[string]*string{}, domTokens: map[string]*[]string{}, exceptTokens: map[string]*[]string{}, setQuery: map[string]*string{}, mapRuns: map[string]*mapRun{}, orderOpen: map[string]bool{}, appOpen: map[string]bool{}, rulesEdit: eng.State().RulesText, cfgIO: nativeConfigIO()}
}

// coalesce makes a notifier that asks post to run fn later, once for any
// number of calls before it runs, and returns at once.
func coalesce(post func(func()), fn func()) func() {
	var pending atomic.Bool
	return func() {
		if pending.CompareAndSwap(false, true) {
			post(func() {
				pending.Store(false)
				fn()
			})
		}
	}
}

// refresh redraws the window, when there is one, and the menu-bar item. It
// runs on the main thread.
func (a *app) refresh() {
	if a.win != nil {
		a.win.Invalidate()
	}
	if a.tray != nil {
		st := a.eng.State()
		now := time.Now()
		title := menuTitle(st, a.title, a.titleAt, now) // "" is the icon alone
		if title != a.title {                           // setting it again, unchanged, still costs
			a.title, a.titleAt = title, now
			a.tray.SetTitle(title)
		}
		if sig := menuSignature(st); sig != a.menuSig { // not every second, with the speed
			a.menuSig = sig
			a.tray.SetMenu(mygo.NewMenu(a.trayItems(st)))
		}
	}
}

// setLightMode keeps Faro to the menu bar, or lets the window be as before.
// Turning it on shuts the window that is open, which frees the interface; the
// core goes on, and the menu-bar item can open the window again.
func (a *app) setLightMode(on bool) {
	a.eng.SetLightMode(on)
	if on && a.win != nil { // no window, nothing to shut
		// From a goroutine: the switch that asked is drawn by this window, and a
		// window is not shut in the middle of its own frame.
		go a.win.Close()
	}
}

// opensWindowAtStart is whether Faro shows its window as it starts.
func opensWindowAtStart(st engine.State, background bool) bool { return !background && !st.LightMode }

// openWindow shows the window, or makes a new one: closing it frees the
// interface while the menu-bar item and the core keep running.
//
// Faro is in the Dock only while its window is open: shut it (its button or
// ⌘W) and it goes back to the menu bar alone, the core still running.
func (a *app) openWindow() {
	mygo.App.SetActivationPolicy(mygo.ActivationPolicyRegular) // in the Dock, and in front
	if a.win != nil {
		a.win.Show()
		return
	}
	w := mygo.NewWindow(mygo.WindowOptions{
		Title: "Faro", Width: 1040, Height: 700, MinWidth: 880, MinHeight: 560,
		StateKey:      "main",
		TitleBarStyle: mygo.TitleBarHiddenInset,
		Vibrancy:      mygo.VibrancySidebar,
		Content:       ui.View(a.view),
	})
	w.OnClosed(func() {
		mygo.App.SetActivationPolicy(mygo.ActivationPolicyAccessory) // the menu bar alone
		if a.page == pageConns {
			a.eng.WatchConnections(false) // nobody is looking
		}
		a.win = nil
	})
	if a.page == pageConns {
		a.eng.WatchConnections(true)
	}
	a.win = w
}

func main() {
	var a *app
	// Packaged, the core is in the app's resources; under go run, resources/.
	res, _ := mygo.App.Path(mygo.PathResources)
	eng, err := engine.New(engine.Options{
		ResourcesDir: res,
		// Never waits for the main thread: the core's log reader calls it, and the
		// main thread may itself be waiting for the core to stop (on quit).
		Notify: coalesce(mygo.App.WhenReady, func() { a.refresh() }),
		Alert: func(title, body string) { // must be seen now: a route was cut
			go func() { _ = mygo.NewNotification(mygo.NotificationOptions{Title: title, Body: body}).Show() }()
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	a = newApp(eng)
	a.login = &systemLogin{}

	// Not in the Dock until a window opens: started at login or in light mode,
	// Faro is the menu bar alone.
	mygo.App.SetActivationPolicy(mygo.ActivationPolicyAccessory)
	mygo.App.OnWindowAllClosed(func() {}) // keep running in the menu bar
	mygo.App.OnActivate(func(visible bool) {
		if !visible {
			a.openWindow()
		}
	})
	mygo.App.OnQuit(eng.Close) // the system proxy is put back, then the core stops
	mygo.App.WhenReady(func() {
		// Opened at login, Faro starts in the menu bar: the core and the system
		// proxy come up, and no window is put in front of whatever else opens.
		background := os.Getenv("FARO_BACKGROUND") != "" || mygo.App.WasOpenedAtLogin()
		if opensWindowAtStart(eng.State(), background) { // menu bar only: light mode, or at login
			a.openWindow()
		}
		eng.Start() // the core runs from launch; the switches are for the system proxy and the gates
		st := eng.State()
		a.menuSig = menuSignature(st)
		tray, err := mygo.NewTray(mygo.TrayOptions{
			Icon:            trayIcon,
			IconIsTemplate:  true, // macOS tints it to match the menu bar
			MonospacedTitle: true, // the speed changes unit without moving the menu bar
			ToolTip:         "Faro",
			Menu:            mygo.NewMenu(a.trayItems(st)),
		})
		if err != nil {
			log.Println("tray:", err)
			return
		}
		a.tray = tray
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
