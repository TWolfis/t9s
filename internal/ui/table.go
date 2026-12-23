package ui

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/TWolfis/t9s/internal/model"
	"github.com/TWolfis/t9s/internal/talos"
)

const fetchTimeout = 10 * time.Second

// tablePage shows a view and keeps it up to date.
type tablePage struct {
	*tview.Table

	app    *App
	view   model.View
	cancel context.CancelFunc

	results  map[string]*result // by node
	rows     []model.Row        // as displayed
	columns  []model.Column
	query    string
	sortCol  int
	sortDesc bool
	multi    bool   // whether the NODE column is shown
	problem  string // the error on the status line, if any
}

// result is the last answer of a node. A failed refresh keeps the older table.
type result struct {
	table model.Table
	err   error
}

func newTablePage(a *App, v model.View) *tablePage {
	p := &tablePage{Table: tview.NewTable(), app: a, view: v, results: map[string]*result{}}

	p.SetFixed(1, 0).SetSelectable(true, false).SetBorder(true)
	p.SetSelectedStyle(tcell.StyleDefault.Foreground(tcell.ColorBlack).Background(tcell.ColorAqua))
	p.SetSelectedFunc(func(int, int) { p.enter() })

	return p
}

func (p *tablePage) title() string  { return p.view.Title() }
func (p *tablePage) filter() string { return p.query }

func (p *tablePage) setFilter(q string) {
	p.query = q
	p.render()
}

// reset forgets loaded data.
func (p *tablePage) reset() {
	clear(p.results)
	p.Clear()
}

func (p *tablePage) start() {
	ctx, cancel := context.WithCancel(p.app.ctx)
	p.cancel = cancel
	p.problem = ""

	nodes := p.app.targets()
	if p.view.Local {
		nodes = []string{""}
	}

	p.multi = !p.view.Local && p.view.Kind != model.KindNode && len(nodes) > 1
	sess := p.app.sess

	for _, node := range nodes {
		go p.poll(ctx, sess, node)
	}

	p.render()
}

func (p *tablePage) stop() {
	if p.cancel != nil {
		p.cancel()
	}
}

// poll refreshes the rows of one node, so that a slow node does not hold up the others.
func (p *tablePage) poll(ctx context.Context, sess *talos.Session, node string) {
	for {
		fetchCtx, cancel := context.WithTimeout(ctx, fetchTimeout)
		table, err := p.view.Fetch(fetchCtx, sess, node)

		cancel()

		if ctx.Err() != nil {
			return
		}

		p.app.update(ctx, func() { p.receive(node, table, err) })

		select {
		case <-ctx.Done():
			return
		case <-time.After(p.app.cfg.Refresh):
		}
	}
}

func (p *tablePage) receive(node string, table model.Table, err error) {
	if old := p.results[node]; old != nil && err != nil && table.Columns == nil {
		table = old.table
	}

	p.results[node] = &result{table: table, err: err}
	p.render()
}

func (p *tablePage) render() {
	key := ""
	if r := p.selected(); r != nil {
		key = r.Key()
	}

	var (
		rows  []model.Row
		cols  []model.Column
		nodes []string
		errs  []string
	)

	for n := range p.results {
		nodes = append(nodes, n)
	}

	slices.Sort(nodes)

	for _, n := range nodes {
		r := p.results[n]
		rows = append(rows, r.table.Rows...)

		if len(r.table.Columns) > len(cols) {
			cols = r.table.Columns
		}

		if r.err != nil {
			msg := talos.Explain(r.err)
			if n != "" {
				msg = n + ": " + msg
			}

			errs = append(errs, msg)
		}
	}

	total := len(rows)
	rows = model.Filter(rows, p.query)
	model.Sort(rows, p.sortCol, p.sortDesc)
	p.rows, p.columns = rows, cols

	p.Clear()
	p.header()

	for i, r := range rows {
		p.row(i+1, r)
	}

	p.selectKey(key)

	count := fmt.Sprint(total)
	if p.query != "" {
		count = fmt.Sprintf("%d/%d", len(rows), total)
	}

	title := fmt.Sprintf(" [aqua::b]%s[-:-:-][[orange]%s[-]] ", esc(p.view.Title()), count)
	if p.query != "" {
		title += "[gray]</" + esc(p.query) + ">[-] "
	}

	p.SetTitle(title)

	p.SetBorderColor(tcell.ColorDodgerBlue)

	if len(errs) > 0 {
		p.SetBorderColor(tcell.ColorRed)
	}

	// Only report changes, so that a node that stays down does not hide other messages.
	if problem := strings.Join(errs, " | "); problem != p.problem {
		p.problem = problem

		if problem != "" {
			p.app.flash("red", "%s", problem)
		} else {
			p.app.status.SetText("")
		}
	}
}

func (p *tablePage) header() {
	col := 0
	add := func(name string, right, sorted bool) {
		if sorted {
			name += map[bool]string{false: "↑", true: "↓"}[p.sortDesc]
		}

		c := tview.NewTableCell(esc(name)).SetSelectable(false).SetTextColor(tcell.ColorWhite).SetAttributes(tcell.AttrBold)
		if right {
			c.SetAlign(tview.AlignRight)
		}

		p.SetCell(0, col, c)
		col++
	}

	if p.multi {
		add("NODE", false, p.sortCol < 0)
	}

	for i, c := range p.columns {
		add(c.Name, c.Right, i == p.sortCol)
	}
}

func (p *tablePage) row(n int, r model.Row) {
	colour := map[model.Health]tcell.Color{
		model.OK: tcell.ColorLightSkyBlue, model.Off: tcell.ColorGray,
		model.Pending: tcell.ColorOrange, model.Bad: tcell.ColorOrangeRed,
	}[r.Health]

	col := 0
	add := func(text string, right bool) {
		c := tview.NewTableCell(tview.Escape(text)).SetTextColor(colour).SetMaxWidth(75)
		if right {
			c.SetAlign(tview.AlignRight)
		}

		p.SetCell(n, col, c)
		col++
	}

	if p.multi {
		add(r.Node, false)
	}

	for i, c := range r.Cells {
		add(c.Text, i < len(p.columns) && p.columns[i].Right)
	}
}

// selected is the row under the cursor, or nil.
func (p *tablePage) selected() *model.Row {
	n, _ := p.GetSelection()
	if n < 1 || n > len(p.rows) {
		return nil
	}

	return &p.rows[n-1]
}

// selectKey keeps the cursor on the same resource after a refresh.
func (p *tablePage) selectKey(key string) {
	if len(p.rows) == 0 {
		return
	}

	n, _ := p.GetSelection()

	if i := slices.IndexFunc(p.rows, func(r model.Row) bool { return r.Key() == key }); key != "" && i >= 0 {
		n = i + 1
	}

	n = min(max(n, 1), len(p.rows))

	if cur, _ := p.GetSelection(); cur != n {
		p.Select(n, 0)
	}
}

func (p *tablePage) hints() []hint {
	var h []hint

	switch p.view.Kind {
	case model.KindVM:
		h = []hint{{"enter", "describe"}, {"y", "yaml"}, {"l", "serial log"}, {"d", "disks"}, {"c", "console"}, {"v", "vnc"}, {"p", "screenshot"}, {"^s", "save config"}}
		if !p.app.cfg.ReadOnly {
			h = append(h, hint{"S", "start"}, hint{"T", "stop"}, hint{"K", "force stop"}, hint{"R", "reboot"}, hint{"^d", "delete"})
		}

		return h
	case model.KindLibrary:
		h = []hint{{"enter", "images"}, {"y", "yaml"}}
	case model.KindPool:
		h = []hint{{"enter", "volumes"}, {"y", "yaml"}}
	case model.KindNode:
		h = []hint{{"enter", "use node"}}
	case model.KindContext:
		h = []hint{{"enter", "switch"}}
	case model.KindDefinition:
		h = []hint{{"enter", "open"}, {"y", "yaml"}}
	case model.KindVNC:
		h = []hint{{"enter", "open viewer"}, {"x", "stop"}}
	default:
		h = []hint{{"y", "yaml"}}
	}

	return h
}

func (p *tablePage) key(ev *tcell.EventKey) *tcell.EventKey {
	if p.view.Kind == model.KindVM {
		if r := p.selected(); r != nil {
			switch ev.Key() { //nolint:exhaustive
			case tcell.KeyCtrlS:
				p.app.saveConfig(r.Node, r.ID)

				return nil
			case tcell.KeyCtrlD:
				p.app.deleteVM(r.Node, r.ID)

				return nil
			}
		}
	}

	if ev.Key() != tcell.KeyRune {
		return ev
	}

	switch ev.Rune() {
	case '<', '>':
		p.moveSort(map[rune]int{'<': -1, '>': 1}[ev.Rune()])

		return nil
	case 'I':
		p.sortDesc = !p.sortDesc
		p.render()

		return nil
	}

	r := p.selected()
	if r == nil {
		return ev
	}

	if ev.Rune() == 'y' && len(r.Refs) > 0 {
		p.app.push(newYAMLPage(p.app, *r))

		return nil
	}

	switch p.view.Kind { //nolint:exhaustive
	case model.KindVM:
		return p.vmKey(ev, *r)
	case model.KindVNC:
		if ev.Rune() == 'x' {
			p.app.stopVNC(r.ID)

			return nil
		}
	}

	return ev
}

func (p *tablePage) moveSort(step int) {
	first := 0
	if p.multi {
		first = -1
	}

	if len(p.columns) == 0 {
		return
	}

	p.sortCol += step
	if p.sortCol < first {
		p.sortCol = len(p.columns) - 1
	} else if p.sortCol >= len(p.columns) {
		p.sortCol = first
	}

	p.render()
}

func (p *tablePage) enter() {
	r := p.selected()
	if r == nil {
		return
	}

	a := p.app

	switch p.view.Kind {
	case model.KindVM:
		a.push(newDescribePage(a, r.Node, r.ID))
	case model.KindLibrary:
		a.pushOn(r.Node, model.ImageView(r.Parent))
	case model.KindPool:
		a.pushOn(r.Node, model.VolumeView(r.Parent))
	case model.KindNode:
		a.useNode(r.Node)
		a.open(a.views[0])
	case model.KindContext:
		a.switchContext(r.ID)
	case model.KindDefinition:
		a.openType(r.ID, "")
	case model.KindVNC:
		a.launchViewer(r.ID)
	default:
		if len(r.Refs) > 0 {
			a.push(newYAMLPage(a, *r))
		}
	}
}

// pushOn drills down into something that lives on one node.
func (a *App) pushOn(node string, v model.View) {
	fetch := v.Fetch
	v.Fetch = func(ctx context.Context, s *talos.Session, n string) (model.Table, error) {
		// Other selected nodes can have a VM, pool or library with the same name.
		if n != node {
			return model.Table{}, nil
		}

		return fetch(ctx, s, n)
	}

	a.push(newTablePage(a, v))
}

func (p *tablePage) vmKey(ev *tcell.EventKey, r model.Row) *tcell.EventKey {
	a := p.app

	switch ev.Rune() {
	case 'd':
		a.pushOn(r.Node, model.DiskView(r.ID))
	case 'l':
		a.push(newLogPage(a, r.Node, r.ID))
	case 'c':
		a.console(r.Node, r.ID)
	case 'v':
		a.vnc(r.Node, r.ID)
	case 'p':
		a.screenshot(r.Node, r.ID)
	case 'S':
		a.power(r, talos.Start)
	case 'T':
		a.power(r, talos.Stop)
	case 'K':
		a.power(r, talos.ForceStop)
	case 'R':
		a.power(r, talos.Reboot)
	default:
		return ev
	}

	return nil
}

// --- VM actions

// power asks for confirmation, then sends the request.
func (a *App) power(r model.Row, action talos.PowerAction) {
	if a.cfg.ReadOnly {
		a.flash("orange", "t9s runs read-only")

		return
	}

	target := fmt.Sprintf("%s on node %s", r.ID, r.Node)

	question := map[talos.PowerAction]string{
		talos.Start:     "Start " + target + "?",
		talos.Stop:      "Ask the guest of " + target + " to shut down?",
		talos.ForceStop: "Force " + target + " off? The guest gets no chance to shut down and can lose data.",
		talos.Reboot:    "Reboot " + target + "?",
	}[action]

	if action != talos.Reboot {
		question += "\n\nThis overrides the machine config until the host reboots."
	}

	label := strings.ToUpper(action.String()[:1]) + action.String()[1:]
	sess := a.sess

	a.ask(question, []string{"Cancel", label}, func(choice string) {
		if choice != label {
			return
		}

		a.flash("gray", "%s %s...", action, r.ID)

		go func() {
			err := sess.Power(a.ctx, r.Node, r.ID, action)

			a.update(a.ctx, func() {
				if err != nil {
					a.flash("red", "%s %s: %s", action, r.ID, talos.Explain(err))
				} else {
					a.flash("green", "%s requested for %s", action, r.ID)
				}
			})
		}()
	})
}

// saveConfig writes the config of a VM to the current directory.
func (a *App) saveConfig(node, vm string) {
	a.flash("gray", "saving the config of %s...", vm)

	sess := a.sess

	go func() {
		path, err := saveConfig(a.ctx, sess, node, vm)

		a.update(a.ctx, func() {
			if err != nil {
				a.flash("red", "save %s: %s", vm, talos.Explain(err))
			} else {
				a.flash("green", "saved %s (it includes any cloud-init secrets)", path)
			}
		})
	}()
}

func saveConfig(ctx context.Context, sess *talos.Session, node, vm string) (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}

	return sess.SaveVMConfig(ctx, node, vm, dir)
}

// deleteVM asks for confirmation, then removes a VM from the machine config.
func (a *App) deleteVM(node, vm string) {
	if a.cfg.ReadOnly {
		a.flash("orange", "t9s runs read-only")

		return
	}

	const save, remove = "Save config and delete", "Delete"

	question := fmt.Sprintf("Delete %s from node %s?\n\nThis turns it off at once and removes it from the machine config. "+
		"Its disk files stay in the storage pool.", vm, node)
	sess := a.sess

	a.ask(question, []string{"Cancel", save, remove}, func(choice string) {
		if choice != save && choice != remove {
			return
		}

		a.flash("gray", "deleting %s...", vm)

		go func() {
			var (
				path string
				err  error
			)

			// Without a saved config there is no way back, so a failed save stops here.
			if choice == save {
				path, err = saveConfig(a.ctx, sess, node, vm)
			}

			if err == nil {
				err = sess.DeleteVM(a.ctx, node, vm)
			}

			a.update(a.ctx, func() {
				switch {
				case err != nil && path != "":
					a.flash("red", "delete %s: %s (config saved to %s)", vm, talos.Explain(err), path)
				case err != nil:
					a.flash("red", "delete %s: %s", vm, talos.Explain(err))
				case path != "":
					a.flash("green", "deleted %s, config saved to %s", vm, path)
				default:
					a.flash("green", "deleted %s", vm)
				}
			})
		}()
	})
}

func (a *App) console(node, vm string) {
	cmd, err := a.sess.ConsoleCommand(node, vm)
	if err != nil {
		a.flash("red", "%s", err)

		return
	}

	err = a.attach(cmd, "Serial console of "+model.Clean(vm)+". Press enter for a prompt, Ctrl-] to return to t9s.")
	if err != nil {
		a.flash("red", "the console of %s closed: %s; does the VM run with console.serial enabled?", vm, err)
	}
}

func (a *App) screenshot(node, vm string) {
	a.flash("gray", "capturing %s...", vm)

	sess := a.sess

	go func() {
		dir, err := os.Getwd()

		var path string
		if err == nil {
			path, err = sess.Screenshot(a.ctx, node, vm, dir)
		}

		a.update(a.ctx, func() {
			if err != nil {
				a.flash("red", "screenshot of %s: %s", vm, talos.Explain(err))
			} else {
				a.flash("green", "saved %s", path)
			}
		})
	}()
}

// --- VNC

func (a *App) vncView() model.View {
	return model.View{
		Name: "vnc", Help: "open VNC proxies", Kind: model.KindVNC, Local: true,
		Fetch: func(ctx context.Context, _ *talos.Session, _ string) (model.Table, error) {
			t := model.Table{Columns: []model.Column{{Name: "VM"}, {Name: "NODE"}, {Name: "ADDRESS"}, {Name: "VIEWER"}, {Name: "LAST ERROR"}}}

			// The list belongs to the UI goroutine.
			var proxies []*talos.Proxy

			got := make(chan struct{})

			go a.QueueUpdate(func() {
				proxies = slices.Clone(a.proxies)

				close(got)
			})

			select {
			case <-got:
			case <-ctx.Done():
				return t, ctx.Err()
			}

			for _, p := range proxies {
				viewer, health := "waiting", model.Pending

				connected, err := p.Status()
				if connected {
					viewer, health = "connected", model.OK
				}

				msg := ""
				if err != nil {
					msg, health = talos.Explain(err), model.Bad
				}

				t.Rows = append(t.Rows, model.Row{ID: p.Addr, Health: health, Cells: []model.Cell{
					model.Text(p.VM), model.Text(p.Node), model.Text(p.Addr), model.Text(viewer), model.Text(msg),
				}})
			}

			return t, nil
		},
	}
}

func (a *App) vnc(node, vm string) {
	var proxy *talos.Proxy

	if i := slices.IndexFunc(a.proxies, func(p *talos.Proxy) bool { return p.Node == node && p.VM == vm }); i >= 0 {
		proxy = a.proxies[i]
	} else {
		var err error

		if proxy, err = a.sess.VNC(a.ctx, node, vm); err != nil {
			a.flash("red", "VNC: %s", err)

			return
		}

		a.proxies = append(a.proxies, proxy)
	}

	const keep, view, stop = "Keep open", "Open viewer", "Stop"

	a.ask(fmt.Sprintf("VNC for %s is at %s\n\nAny program on this computer can connect to it. It stays open until you stop it here or in :vnc, or quit. "+
		"The VM needs console.vnc enabled.", vm, proxy.Addr), []string{keep, view, stop}, func(choice string) {
		switch choice {
		case view:
			a.launchViewer(proxy.Addr)
		case stop:
			a.stopVNC(proxy.Addr)
		}
	})
}

func (a *App) launchViewer(addr string) {
	go func() {
		if err := openViewer(addr); err != nil {
			a.update(a.ctx, func() { a.flash("red", "no VNC viewer could be opened (%s); connect one to %s", err, addr) })
		}
	}()
}

func (a *App) stopVNC(addr string) {
	i := slices.IndexFunc(a.proxies, func(p *talos.Proxy) bool { return p.Addr == addr })
	if i < 0 {
		return
	}

	proxy := a.proxies[i]
	a.proxies = slices.Delete(a.proxies, i, i+1)

	go proxy.Close()
	a.flash("green", "stopped VNC for %s", proxy.VM)
}
