package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/TWolfis/t9s/internal/model"
	"github.com/TWolfis/t9s/internal/talos"
)

// textPage shows lines of text. The variants below fill it.
type textPage struct {
	*tview.TextView

	app    *App
	name   string
	cancel context.CancelFunc
	query  string
	raw    string
	// markup turns a line into tview markup. Without it, text is shown as it is.
	markup func(line string) string

	load  func(ctx context.Context) // runs on start, in its own goroutine
	onKey func(ev *tcell.EventKey) *tcell.EventKey
	keys  []hint
}

func newTextPage(a *App, name string, markup func(string) string) *textPage {
	p := &textPage{TextView: tview.NewTextView(), app: a, name: name, markup: markup}

	p.SetDynamicColors(markup != nil).SetWrap(false).SetBorder(true)
	p.setTitle()

	return p
}

func (p *textPage) title() string  { return p.name }
func (p *textPage) hints() []hint  { return p.keys }
func (p *textPage) filter() string { return p.query }

func (p *textPage) setTitle() {
	title := " [aqua::b]" + esc(p.name) + "[-:-:-] "
	if p.query != "" {
		title += "[gray]</" + esc(p.query) + ">[-] "
	}

	p.SetTitle(title)
}

func (p *textPage) setFilter(q string) {
	p.query = q
	p.setTitle()
	p.render()
}

func (p *textPage) start() {
	if p.load == nil {
		return
	}

	ctx, cancel := context.WithCancel(p.app.ctx)
	p.cancel = cancel

	go p.load(ctx)
}

func (p *textPage) stop() {
	if p.cancel != nil {
		p.cancel()
	}
}

func (p *textPage) key(ev *tcell.EventKey) *tcell.EventKey {
	if p.onKey != nil {
		return p.onKey(ev)
	}

	return ev
}

func (p *textPage) setText(s string) {
	if s == p.raw {
		return
	}

	p.raw = s
	p.render()
}

// render keeps the scroll position, except for followed text, which TextView tracks itself.
func (p *textPage) render() {
	lines := strings.Split(strings.TrimSuffix(p.raw, "\n"), "\n")
	query := strings.ToLower(p.query)
	out := lines[:0]

	for _, l := range lines {
		if query != "" && !strings.Contains(strings.ToLower(l), query) {
			continue
		}

		if p.markup != nil {
			l = p.markup(l)
		}

		out = append(out, l)
	}

	p.SetText(strings.Join(out, "\n"))
}

func (p *textPage) fail(err error) {
	p.app.flash("red", "%s", talos.Explain(err))
}

// newYAMLPage shows the resources behind a row.
func newYAMLPage(a *App, r model.Row) *textPage {
	p := newTextPage(a, "yaml "+r.ID, yamlMarkup)
	sess := a.sess

	var reveal atomic.Bool

	p.keys = []hint{{"x", "show secrets"}, {"^r", "reload"}}

	p.load = func(ctx context.Context) {
		show := reveal.Load()

		callCtx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()

		text, masked, err := sess.YAML(callCtx, r.Node, r.Refs, show)

		a.update(ctx, func() {
			if err != nil {
				p.fail(err)

				return
			}

			p.setText(text)

			if masked {
				a.flash("orange", "some values are hidden; press x to show them")
			}
		})
	}

	p.onKey = func(ev *tcell.EventKey) *tcell.EventKey {
		if ev.Key() == tcell.KeyRune && ev.Rune() == 'x' {
			p.stop()
			reveal.Store(!reveal.Load())
			p.start()

			return nil
		}

		return ev
	}

	return p
}

func yamlMarkup(line string) string {
	line = strings.ReplaceAll(line, "\t", "    ")
	key, value, ok := strings.Cut(line, ":")

	if !ok || strings.ContainsAny(strings.TrimLeft(key, " -"), " \"'#") || (value != "" && value[0] != ' ') {
		return tview.Escape(printable(line))
	}

	return "[dodgerblue]" + tview.Escape(printable(key)) + "[-]:" + tview.Escape(printable(value))
}

// printable drops control characters but keeps indentation.
func printable(s string) string {
	trimmed := strings.TrimLeft(s, " ")

	return s[:len(s)-len(trimmed)] + model.Clean(trimmed)
}

// newDescribePage shows the details of a VM and keeps them up to date.
func newDescribePage(a *App, node, vm string) *textPage {
	// Describe already returns clean text, so only the markup has to be added.
	p := newTextPage(a, "vm "+vm, func(line string) string {
		if title, ok := strings.CutPrefix(line, "# "); ok {
			return "[orange::b]" + tview.Escape(title) + "[-:-:-]"
		}

		if len(line) > labelWidth {
			return "[dodgerblue]" + tview.Escape(line[:labelWidth]) + "[-]" + tview.Escape(line[labelWidth:])
		}

		return tview.Escape(line)
	})
	sess := a.sess

	p.keys = []hint{{"l", "serial log"}, {"d", "disks"}, {"c", "console"}, {"v", "vnc"}, {"p", "screenshot"}, {"^s", "save config"}}

	p.load = func(ctx context.Context) {
		for {
			callCtx, cancel := context.WithTimeout(ctx, fetchTimeout)
			vms, err := model.VMs(callCtx, sess, node)

			cancel()

			var found *model.VM

			for _, v := range vms {
				if v.Name == vm {
					found = v
				}
			}

			a.update(ctx, func() {
				switch {
				case found != nil:
					p.setText(layout(found.Describe()))

					if err != nil {
						p.fail(err)
					}
				case err != nil:
					p.fail(err)
				default:
					a.flash("red", "%s no longer exists on %s", vm, node)
				}
			})

			select {
			case <-ctx.Done():
				return
			case <-time.After(a.cfg.Refresh):
			}
		}
	}

	p.onKey = func(ev *tcell.EventKey) *tcell.EventKey {
		if ev.Key() == tcell.KeyCtrlS {
			a.saveConfig(node, vm)

			return nil
		}

		if ev.Key() != tcell.KeyRune {
			return ev
		}

		switch ev.Rune() {
		case 'l':
			a.push(newLogPage(a, node, vm))
		case 'd':
			a.pushOn(node, model.DiskView(vm))
		case 'c':
			a.console(node, vm)
		case 'v':
			a.vnc(node, vm)
		case 'p':
			a.screenshot(node, vm)
		default:
			return ev
		}

		return nil
	}

	return p
}

const labelWidth = 20

func layout(sections []model.Section) string {
	var b strings.Builder

	for i, s := range sections {
		if i > 0 {
			b.WriteString("\n")
		}

		fmt.Fprintf(&b, "# %s\n", s.Title)

		for _, l := range s.Lines {
			// Cut labels by rune, so that a long one cannot split a character.
			label := []rune("  " + l[0])
			if len(label) > labelWidth-1 {
				label = append(label[:labelWidth-2], '~')
			}

			// Padding is by byte, which is what the markup above slices by.
			text := string(label)
			fmt.Fprintf(&b, "%s%s%s\n", text, strings.Repeat(" ", max(1, labelWidth-len(text))), l[1])
		}
	}

	return b.String()
}

const (
	logTail     = 1000
	logMaxBytes = 2 << 20
)

// newLogPage follows the serial log of a VM.
func newLogPage(a *App, node, vm string) *textPage {
	p := newTextPage(a, "log "+vm, nil)
	sess, follow, wrap := a.sess, true, false

	p.keys = []hint{{"s", "autoscroll"}, {"w", "wrap"}, {"g/G", "top/bottom"}, {"^r", "reconnect"}}

	p.load = func(ctx context.Context) {
		a.update(ctx, func() {
			p.raw = ""
			p.SetText("")

			if follow {
				p.ScrollToEnd()
			}
		})

		err := sess.Logs(ctx, node, vm, logTail, &logWriter{emit: func(s string) {
			a.update(ctx, func() { p.append(s) })
		}})

		a.update(ctx, func() {
			if err == nil {
				err = errors.New("the node ended the log stream; press ctrl-r to reconnect")
			}

			p.fail(err)
		})
	}

	p.onKey = func(ev *tcell.EventKey) *tcell.EventKey {
		if ev.Key() != tcell.KeyRune {
			return ev
		}

		switch ev.Rune() {
		case 's':
			follow = !follow
			if follow {
				p.ScrollToEnd()
			} else {
				p.ScrollTo(p.GetScrollOffset())
			}

			a.flash("green", "autoscroll %s", map[bool]string{true: "on", false: "off"}[follow])
		case 'w':
			wrap = !wrap
			p.SetWrap(wrap)
		default:
			return ev
		}

		return nil
	}

	return p
}

// append adds log text without redrawing everything, unless a filter or the size limit needs it.
func (p *textPage) append(s string) {
	p.raw += s

	if len(p.raw) > logMaxBytes {
		cut := p.raw[len(p.raw)-logMaxBytes/2:]
		if i := strings.IndexByte(cut, '\n'); i >= 0 {
			cut = cut[i+1:]
		}

		p.raw = cut
		p.render()

		return
	}

	if p.query != "" {
		p.render()

		return
	}

	fmt.Fprint(p.TextView, s)
}

// newHelpPage lists keys and commands.
func newHelpPage(a *App, from page) *textPage {
	p := newTextPage(a, "help", func(line string) string {
		if title, ok := strings.CutPrefix(line, "# "); ok {
			return "[orange::b]" + tview.Escape(title) + "[-:-:-]"
		}

		return tview.Escape(line)
	})

	var b strings.Builder

	line := func(k, text string) { fmt.Fprintf(&b, "  %-28s %s\n", k, text) }

	fmt.Fprintf(&b, "# This view\n")

	for _, h := range from.hints() {
		line(h.key, h.text)
	}

	fmt.Fprintf(&b, "\n# Everywhere\n")

	for _, h := range []hint{
		{":", "open a view, tab completes"},
		{"/", "filter, start with ! to exclude"},
		{"esc", "clear the filter, or go back"},
		{"ctrl-r", "reload"},
		{"0, 1-9", "all nodes, or one node"},
		{"< >", "choose the sort column"},
		{"I", "reverse the sort order"},
		{"j k g G, arrows", "move"},
		{"ctrl-c, :q", "quit"},
	} {
		line(h.key, h.text)
	}

	fmt.Fprintf(&b, "\n# Commands\n")

	for _, v := range a.views {
		line(":"+strings.Join(append([]string{v.Name}, v.Aliases...), " :"), v.Help)
	}

	line(":ctx <name>", "switch context")
	line(":node <address>|all", "switch node")
	line(":<type> [filter]", "any type that talosctl get knows, such as :links")

	p.raw = b.String()
	p.render()

	return p
}
