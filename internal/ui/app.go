// Package ui is the terminal interface, modelled on k9s.
package ui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/TWolfis/t9s/internal/model"
	"github.com/TWolfis/t9s/internal/talos"
)

// Config holds the UI settings.
type Config struct {
	ReadOnly bool
	Refresh  time.Duration
	Command  string
	Version  string
}

// page is one entry of the navigation stack.
//
// All methods run on the UI goroutine. After stop, a page must not touch the screen.
type page interface {
	tview.Primitive
	title() string
	hints() []hint
	start()
	stop()
	key(*tcell.EventKey) *tcell.EventKey
	filter() string
	setFilter(string)
}

type hint struct{ key, text string }

// App is the user interface.
type App struct {
	*tview.Application

	ctx    context.Context
	cfg    Config
	sess   *talos.Session
	node   string // the selected node, or "" for all nodes
	views  []model.View
	talosV string

	layout  *tview.Flex
	info    *tview.TextView
	menu    *tview.TextView
	prompt  *tview.InputField
	body    *tview.Pages
	overlay *tview.Pages
	crumbs  *tview.TextView
	status  *tview.TextView

	stack     []page
	promptFor rune // ':' or '/' while the prompt is open
	types     []string
	proxies   []*talos.Proxy
	flashSeq  int
}

const (
	headerHeight = 7
	bodyPage     = "body"
	modalPage    = "modal"
)

// New builds the UI around a connected session. The App owns the session and closes it.
func New(ctx context.Context, sess *talos.Session, cfg Config) *App {
	tview.Styles.PrimitiveBackgroundColor = tcell.ColorDefault
	tview.Styles.ContrastBackgroundColor = tcell.ColorDefault
	tview.Styles.BorderColor = tcell.ColorDodgerBlue
	tview.Styles.TitleColor = tcell.ColorAqua

	a := &App{Application: tview.NewApplication(), ctx: ctx, cfg: cfg, sess: sess, views: model.Views()}
	a.views = append(a.views, a.vncView())

	a.info = tview.NewTextView().SetDynamicColors(true).SetWrap(false)
	a.menu = tview.NewTextView().SetDynamicColors(true).SetWrap(false)
	a.crumbs = tview.NewTextView().SetDynamicColors(true).SetWrap(false)
	a.status = tview.NewTextView().SetDynamicColors(true).SetWrap(false)
	a.body = tview.NewPages()

	a.prompt = tview.NewInputField().SetFieldBackgroundColor(tcell.ColorDefault).SetLabelColor(tcell.ColorOrange)
	a.prompt.SetBorder(true).SetBorderColor(tcell.ColorOrange)
	a.prompt.SetInputCapture(a.promptKey)
	a.prompt.SetChangedFunc(a.promptChanged)

	header := tview.NewFlex().AddItem(a.info, 0, 2, false).AddItem(a.menu, 0, 3, false)

	a.layout = tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(header, headerHeight, 0, false).
		AddItem(a.prompt, 0, 0, false).
		AddItem(a.body, 0, 1, true).
		AddItem(a.crumbs, 1, 0, false).
		AddItem(a.status, 1, 0, false)

	a.overlay = tview.NewPages().AddPage(bodyPage, a.layout, true, true)

	a.SetRoot(a.overlay, true)
	a.SetInputCapture(a.globalKey)
	a.connected()
	a.push(newTablePage(a, a.views[0]))

	if cfg.Command != "" {
		a.run(cfg.Command)
	}

	return a
}

// Close stops background work. Call it after Run has returned.
func (a *App) Close() {
	if p := a.top(); p != nil {
		p.stop()
	}

	for _, p := range a.proxies {
		p.Close()
	}

	a.sess.Close() //nolint:errcheck
}

// update runs f on the UI goroutine, unless ctx was cancelled by then.
func (a *App) update(ctx context.Context, f func()) {
	a.QueueUpdateDraw(func() {
		if ctx.Err() == nil {
			f()
		}
	})
}

// --- navigation

func (a *App) top() page {
	if len(a.stack) == 0 {
		return nil
	}

	return a.stack[len(a.stack)-1]
}

func (a *App) push(p page) {
	if t := a.top(); t != nil {
		t.stop()
	}

	a.stack = append(a.stack, p)
	a.show()
}

func (a *App) pop() {
	if len(a.stack) < 2 {
		return
	}

	a.top().stop()
	a.stack = a.stack[:len(a.stack)-1]
	a.show()
}

// open replaces the whole stack, as switching to another view with : does.
func (a *App) open(v model.View) {
	if t := a.top(); t != nil {
		t.stop()
	}

	a.stack = []page{newTablePage(a, v)}
	a.show()
}

func (a *App) show() {
	p := a.top()

	a.body.RemovePage(bodyPage)
	a.body.AddPage(bodyPage, p, true, true)
	a.status.SetText("")
	p.start()
	a.chrome()

	if a.promptFor == 0 && !a.overlay.HasPage(modalPage) {
		a.SetFocus(p)
	}
}

// targets are the nodes to query.
func (a *App) targets() []string {
	if a.node != "" {
		return []string{a.node}
	}

	return slices.Clone(a.sess.Nodes)
}

// chrome redraws everything around the page.
func (a *App) chrome() {
	node := a.node
	if node == "" {
		switch len(a.sess.Nodes) {
		case 0:
			node = "none; pick one with :node <address>"
		case 1:
			node = a.sess.Nodes[0]
		default:
			node = fmt.Sprintf("all (%d)", len(a.sess.Nodes))
		}
	}

	mode := "read-write"
	if a.cfg.ReadOnly {
		mode = "read-only"
	}

	var b strings.Builder

	for _, l := range [][2]string{
		{"Context", a.sess.ContextName},
		{"Endpoint", strings.Join(a.sess.Endpoints, ", ")},
		{"Node", node},
		{"Talos", a.talosV},
		{"Auth", a.sess.Auth() + ", " + mode},
		{"t9s", a.cfg.Version},
	} {
		fmt.Fprintf(&b, "[orange]%-9s[-] %s\n", l[0], esc(l[1]))
	}

	a.info.SetText(b.String())

	hints := append(slices.Clone(a.top().hints()), hint{":", "command"}, hint{"/", "filter"}, hint{"?", "help"}, hint{"esc", "back"}, hint{"^c", "quit"})

	if len(a.sess.Nodes) > 1 {
		hints = append(hints, hint{"0", "all nodes"})

		for i, n := range a.sess.Nodes[:min(9, len(a.sess.Nodes))] {
			hints = append(hints, hint{fmt.Sprint(i + 1), n})
		}
	}

	const width = 22

	rows := make([]string, headerHeight-1)
	for i, h := range hints {
		cell := fmt.Sprintf("<%s> %s", h.key, h.text)
		pad := strings.Repeat(" ", max(1, width-tview.TaggedStringWidth(esc(cell))))
		rows[i%len(rows)] += fmt.Sprintf("[dodgerblue::b]<%s>[-::-] %s%s", esc(h.key), esc(h.text), pad)
	}

	a.menu.SetText(strings.Join(rows, "\n"))

	names := make([]string, len(a.stack))
	for i, p := range a.stack {
		style := "[black:aqua]"
		if i == len(a.stack)-1 {
			style = "[black:orange:b]"
		}

		names[i] = style + " " + esc("<"+p.title()+">") + " [-:-:-]"
	}

	a.crumbs.SetText(strings.Join(names, " "))
}

func esc(s string) string { return tview.Escape(model.Clean(s)) }

// flash shows a short message on the status line.
func (a *App) flash(colour, format string, args ...any) {
	a.flashSeq++
	seq := a.flashSeq
	a.status.SetText("[" + colour + "]" + esc(fmt.Sprintf(format, args...)) + "[-]")

	// Errors stay until something replaces them.
	if colour == "red" {
		return
	}

	time.AfterFunc(8*time.Second, func() {
		a.update(a.ctx, func() {
			if a.flashSeq == seq {
				a.status.SetText("")
			}
		})
	})
}

// --- keys

func (a *App) globalKey(ev *tcell.EventKey) *tcell.EventKey {
	if ev.Key() == tcell.KeyCtrlC {
		a.Stop()

		return nil
	}

	if a.promptFor != 0 || a.overlay.HasPage(modalPage) {
		return ev
	}

	p := a.top()

	switch ev.Key() { //nolint:exhaustive
	case tcell.KeyEsc:
		if p.filter() != "" {
			p.setFilter("")
			a.chrome()
		} else {
			a.pop()
		}

		return nil
	case tcell.KeyCtrlR:
		a.restart()

		return nil
	case tcell.KeyRune:
		switch r := ev.Rune(); {
		case r == ':' || r == '/':
			a.openPrompt(r)

			return nil
		case r == '?':
			a.push(newHelpPage(a, p))

			return nil
		case r == '0' && len(a.sess.Nodes) > 1:
			a.selectNode("")

			return nil
		case r >= '1' && r <= '9' && len(a.sess.Nodes) > 1 && int(r-'1') < len(a.sess.Nodes):
			a.selectNode(a.sess.Nodes[r-'1'])

			return nil
		}
	}

	return p.key(ev)
}

// restart reloads the current page.
func (a *App) restart() {
	a.top().stop()
	a.status.SetText("")
	a.top().start()
	a.chrome()
}

func (a *App) selectNode(node string) {
	a.node = node
	a.talosV = ""
	a.fetchVersion()

	if t, ok := a.top().(*tablePage); ok {
		t.reset()
	}

	a.restart()
}

// --- prompt

func (a *App) openPrompt(kind rune) {
	a.promptFor = kind
	a.prompt.SetLabel(string(kind) + " ")
	a.prompt.SetText("")

	if kind == '/' {
		a.prompt.SetText(a.top().filter())
	}

	a.layout.ResizeItem(a.prompt, 3, 0)
	a.SetFocus(a.prompt)
}

func (a *App) closePrompt() {
	a.promptFor = 0
	a.prompt.SetTitle("")
	a.layout.ResizeItem(a.prompt, 0, 0)
	a.SetFocus(a.top())
	a.chrome()
}

func (a *App) promptChanged(text string) {
	switch a.promptFor {
	case '/':
		a.top().setFilter(text)
	case ':':
		if s := a.complete(text); s != "" && s != text {
			a.prompt.SetTitle(" tab: " + esc(s) + " ")
		} else {
			a.prompt.SetTitle("")
		}
	}
}

func (a *App) promptKey(ev *tcell.EventKey) *tcell.EventKey {
	switch ev.Key() { //nolint:exhaustive
	case tcell.KeyEsc:
		if a.promptFor == '/' {
			a.top().setFilter("")
		}

		a.closePrompt()

		return nil
	case tcell.KeyTab:
		if a.promptFor == ':' {
			if s := a.complete(a.prompt.GetText()); s != "" {
				a.prompt.SetText(s)
			}
		}

		return nil
	case tcell.KeyEnter:
		kind, text := a.promptFor, a.prompt.GetText()
		a.closePrompt()

		if kind == ':' {
			a.run(text)
		}

		return nil
	}

	return ev
}

// complete returns the first command that starts with text.
func (a *App) complete(text string) string {
	if text == "" {
		return ""
	}

	cmd, arg, hasArg := strings.Cut(text, " ")
	if hasArg {
		var options []string

		switch cmd {
		case "ctx", "context", "contexts":
			for _, c := range a.sess.Contexts() {
				options = append(options, c.Name)
			}
		case "node", "nodes":
			options = append(slices.Clone(a.sess.Nodes), "all")
		}

		for _, o := range options {
			if arg != "" && strings.HasPrefix(o, arg) {
				return cmd + " " + o
			}
		}

		return ""
	}

	for _, v := range a.views {
		if strings.HasPrefix(v.Name, text) {
			return v.Name
		}
	}

	for _, t := range a.types {
		if strings.HasPrefix(t, text) {
			return t
		}
	}

	return ""
}

// run executes a : command.
func (a *App) run(line string) {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return
	}

	cmd, arg := strings.ToLower(fields[0]), ""
	if len(fields) > 1 {
		arg = fields[1]
	}

	switch cmd {
	case "q", "q!", "quit", "exit":
		a.Stop()

		return
	case "help", "h":
		a.push(newHelpPage(a, a.top()))

		return
	}

	for _, v := range a.views {
		if v.Name != cmd && !slices.Contains(v.Aliases, cmd) {
			continue
		}

		if arg == "" {
			a.open(v)

			return
		}

		switch v.Name {
		case "contexts":
			a.switchContext(arg)
		case "nodes":
			a.useNode(arg)
		case "disks":
			a.open(model.DiskView(arg))
		case "volumes":
			a.open(model.VolumeView(arg))
		case "images":
			a.open(model.ImageView(arg))
		default:
			a.open(v)
			a.top().setFilter(arg)
			a.chrome()
		}

		return
	}

	a.openType(cmd, arg)
}

// openType opens any other resource type by name, the way "talosctl get" does.
func (a *App) openType(name, filter string) {
	nodes := a.targets()
	if len(nodes) == 0 {
		a.flash("red", "no node selected; use :node <address>")

		return
	}

	a.flash("gray", "looking up %s...", name)

	sess, from := a.sess, a.top()

	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, fetchTimeout)
		defer cancel()

		rd, err := sess.Resolve(ctx, nodes[0], name)

		a.update(a.ctx, func() {
			// The user may have moved on in the meantime.
			if a.sess != sess || a.top() != from {
				return
			}

			if err != nil {
				a.flash("red", "%s", talos.Explain(err))

				return
			}

			a.open(model.GenericView(rd))
			a.top().setFilter(filter)
			a.chrome()
		})
	}()
}

// useNode selects a node, adding it to the list when the talosconfig does not have it.
func (a *App) useNode(node string) {
	if node == "all" {
		node = ""
	} else if !slices.Contains(a.sess.Nodes, node) {
		s := *a.sess
		s.Nodes = append(slices.Clone(s.Nodes), node)
		a.sess = &s
	}

	a.selectNode(node)
	a.loadTypes()
}

// --- session

// connected refreshes what the UI caches about the session.
func (a *App) connected() {
	a.node, a.talosV, a.types = "", "", nil
	a.fetchVersion()
	a.loadTypes()
}

func (a *App) fetchVersion() {
	nodes := a.targets()
	if len(nodes) == 0 {
		return
	}

	sess, selected := a.sess, a.node

	go func() {
		ctx, cancel := context.WithTimeout(talos.OnNode(a.ctx, nodes[0]), fetchTimeout)
		defer cancel()

		v, err := sess.Client.Version(ctx)
		if err != nil || len(v.GetMessages()) == 0 {
			return
		}

		tag := v.GetMessages()[0].GetVersion().GetTag()

		a.update(a.ctx, func() {
			if a.sess == sess && a.node == selected {
				a.talosV = tag
				a.chrome()
			}
		})
	}()
}

// loadTypes loads resource type names for completion.
func (a *App) loadTypes() {
	nodes := a.targets()
	if len(nodes) == 0 {
		return
	}

	sess := a.sess

	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, fetchTimeout)
		defer cancel()

		defs, err := sess.Definitions(ctx, nodes[0])
		if err != nil {
			return
		}

		var names []string

		for _, rd := range defs {
			name, _, _ := strings.Cut(rd.Metadata().ID(), ".")
			names = append(names, name)
		}

		a.update(a.ctx, func() {
			if a.sess == sess {
				a.types = names
			}
		})
	}()
}

func (a *App) switchContext(name string) {
	next, err := a.sess.WithContext(a.ctx, name)
	if err != nil {
		a.flash("red", "%s", err)

		return
	}

	if next.Interactive() {
		// Logging in can print a URL and wait for the browser, so give it the terminal.
		a.Suspend(func() {
			fmt.Printf("Logging in to %s...\n", model.Clean(name))

			err = next.Login(a.ctx)
		})

		if err != nil {
			next.Close() //nolint:errcheck
			a.flash("red", "log in to %s: %s", name, talos.Explain(err))

			return
		}
	}

	if t := a.top(); t != nil {
		t.stop()
	}

	for _, p := range a.proxies {
		p.Close()
	}

	a.proxies = nil

	a.sess.Close() //nolint:errcheck
	a.sess = next
	a.connected()
	a.open(a.views[0])
	a.flash("green", "switched to context %s", name)
}

// --- dialogs

// ask shows a dialog. The first button is focused, so make it the safe one.
func (a *App) ask(text string, buttons []string, done func(label string)) {
	modal := tview.NewModal().SetText(esc(text)).AddButtons(buttons).
		SetButtonStyle(tcell.StyleDefault).
		SetButtonActivatedStyle(tcell.StyleDefault.Reverse(true)).
		SetTextColor(tcell.ColorDefault).
		SetBackgroundColor(tcell.ColorDefault)

	modal.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		// Modal buttons only react to tab.
		switch ev.Key() { //nolint:exhaustive
		case tcell.KeyLeft:
			return tcell.NewEventKey(tcell.KeyBacktab, 0, tcell.ModNone)
		case tcell.KeyRight:
			return tcell.NewEventKey(tcell.KeyTab, 0, tcell.ModNone)
		}

		return ev
	})

	modal.SetDoneFunc(func(_ int, label string) {
		a.overlay.RemovePage(modalPage)
		a.SetFocus(a.top())
		done(label)
	})

	a.overlay.AddPage(modalPage, modal, true, true)
	a.SetFocus(modal)
}

func openViewer(addr string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", "vnc://"+addr).Run()
	}

	return exec.Command("xdg-open", "vnc://"+addr).Run()
}

// attach runs a command that takes over the terminal.
func (a *App) attach(cmd *exec.Cmd, banner string) error {
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr

	var err error

	ok := a.Suspend(func() {
		fmt.Printf("\033[H\033[2J%s\r\n", banner)

		err = cmd.Run()
	})
	if !ok {
		return fmt.Errorf("could not release the terminal")
	}

	return err
}
