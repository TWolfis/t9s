// Package model turns Talos resources into tables and detail pages.
package model

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/TWolfis/t9s/internal/talos"
)

// Health decides the colour of a row.
type Health int

// Health values.
const (
	OK Health = iota
	Off
	Pending
	Bad
)

// Column describes a table column.
type Column struct {
	Name  string
	Right bool
}

// Cell is a value in a table. Cells with Numeric set sort by Num instead of Text.
type Cell struct {
	Text    string
	Num     float64
	Numeric bool
}

// Row is one resource.
type Row struct {
	Node   string
	ID     string
	Cells  []Cell
	Health Health
	// Refs are the resources behind the row, shown by the YAML view.
	Refs []talos.Ref
	// Parent is the VM, pool or library the row belongs to, if any.
	Parent string
}

// Key identifies the row across refreshes.
func (r Row) Key() string { return r.Node + "\x00" + r.ID }

// Table is the content of a view.
type Table struct {
	Columns []Column
	Rows    []Row
}

// Kind tells the UI which actions a view offers.
type Kind int

// Kinds of views.
const (
	KindOther Kind = iota
	KindVM
	KindLibrary
	KindPool
	KindNode
	KindContext
	KindDefinition
	KindVNC
)

// View is a named table.
type View struct {
	Name    string
	Aliases []string
	Help    string
	Kind    Kind
	// Scope limits the view to one parent, such as the disks of a VM.
	Scope string
	// Local views do not come from a node.
	Local bool
	// Fetch loads the table of one node. A table returned with an error is incomplete but usable.
	Fetch func(ctx context.Context, s *talos.Session, node string) (Table, error)
}

// Title is the name of the view with its scope.
func (v View) Title() string {
	if v.Scope != "" {
		return v.Name + "(" + v.Scope + ")"
	}

	return v.Name
}

// Text is a plain cell.
func Text(s string) Cell { return Cell{Text: Clean(s)} }

// Num is a cell that sorts by n.
func Num(text string, n float64) Cell { return Cell{Text: text, Num: n, Numeric: true} }

// Count is an integer cell.
func Count[T ~int | ~uint32 | ~uint64](n T) Cell { return Num(fmt.Sprint(n), float64(n)) }

// Size is a byte count cell.
func Size(n uint64) Cell {
	if n == 0 {
		return Num("-", 0)
	}

	return Num(Bytes(n), float64(n))
}

// Since is an age cell.
func Since(t time.Time) Cell {
	if t.IsZero() || t.Unix() <= 0 {
		return Num("-", -1)
	}

	d := max(time.Since(t), 0)

	return Num(Duration(d), d.Seconds())
}

// Bytes formats a size with binary units.
func Bytes(n uint64) string {
	if n < 1024 {
		return fmt.Sprintf("%dB", n)
	}

	f, unit := float64(n), 0
	for f >= 1024 && unit < 6 {
		f /= 1024
		unit++
	}

	return strings.TrimSuffix(fmt.Sprintf("%.1f", f), ".0") + string(" KMGTPE"[unit]) + "iB"
}

// Duration formats an age the way kubectl does.
func Duration(d time.Duration) string {
	day := 24 * time.Hour

	switch {
	case d < 2*time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < day:
		return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd%dh", int(d/day), int(d.Hours())%24)
	}
}

// Clean makes text from a node or guest safe to show on one line.
func Clean(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			return -1
		}

		return r
	}, s))
}

// Filter keeps the rows that contain query in any cell. A leading ! inverts the match.
func Filter(rows []Row, query string) []Row {
	query = strings.ToLower(strings.TrimSpace(query))
	query, inverse := strings.CutPrefix(query, "!")

	if query == "" {
		return rows
	}

	return slices.DeleteFunc(slices.Clone(rows), func(r Row) bool {
		match := strings.Contains(strings.ToLower(r.Node), query)

		for _, c := range r.Cells {
			match = match || strings.Contains(strings.ToLower(c.Text), query)
		}

		return match == inverse
	})
}

// Sort orders rows by a column. Column -1 is the node. Ties fall back to node and ID.
func Sort(rows []Row, col int, desc bool) {
	slices.SortStableFunc(rows, func(a, b Row) int {
		c := 0

		if col < 0 {
			c = strings.Compare(a.Node, b.Node)
		} else if col < len(a.Cells) && col < len(b.Cells) {
			x, y := a.Cells[col], b.Cells[col]
			if x.Numeric && y.Numeric {
				switch {
				case x.Num < y.Num:
					c = -1
				case x.Num > y.Num:
					c = 1
				}
			} else {
				c = strings.Compare(strings.ToLower(x.Text), strings.ToLower(y.Text))
			}
		}

		if desc {
			c = -c
		}

		if c == 0 {
			c = strings.Compare(a.Key(), b.Key())
		}

		return c
	})
}

func columns(names ...string) []Column {
	out := make([]Column, len(names))

	for i, n := range names {
		// A leading > right-aligns the column.
		n, right := strings.CutPrefix(n, ">")
		out[i] = Column{Name: n, Right: right}
	}

	return out
}
