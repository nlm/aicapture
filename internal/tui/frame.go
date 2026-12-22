package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
)

// frame is a part of the screen that is being filled from top to bottom.
type frame struct {
	width, height int
	rows          []row
	zones         []zone
}

type row struct {
	line     line
	selected bool
}

// zone is an area that reacts to a click.
type zone struct {
	y, x0, x1 int
	click     func(Model) (Model, tea.Cmd)
}

func newFrame(width, height int) *frame {
	return &frame{width: max(0, width), height: max(0, height)}
}

func (f *frame) left() int { return f.height - len(f.rows) }

// add drops what doesn't fit.
func (f *frame) add(lines ...line) {
	for _, l := range lines {
		if f.left() > 0 {
			f.rows = append(f.rows, row{line: l.fit(f.width, false)})
		}
	}
}

func (f *frame) blank(n int) {
	for range n {
		f.add(nil)
	}
}

// click makes a part of the last row clickable.
func (f *frame) click(x0, x1 int, do func(Model) (Model, tea.Cmd)) {
	if len(f.rows) > 0 {
		f.zones = append(f.zones, zone{y: len(f.rows) - 1, x0: x0, x1: x1, click: do})
	}
}

// sides adds a row with something at either end. The right end wins if there
// isn't enough room.
func (f *frame) sides(left, right line) {
	rw := min(right.width(), f.width)
	if rw == 0 {
		f.add(left)
		return
	}
	lw := max(0, f.width-rw-2)
	f.add(append(append(left.fit(lw, false), gap(f.width-rw-lw)), right...))
}

func (f *frame) rule() { f.add(line{{text: strings.Repeat("─", f.width), ink: inkRule}}) }

func (f *frame) heading(title string, right line) {
	f.sides(line{bold(title)}, right)
	f.rule()
}

// below puts g under what is already there.
func (f *frame) below(g *frame) { f.beside(0, g) }

// beside puts frames next to each other.
func (f *frame) beside(space int, parts ...*frame) {
	y, x, rows := len(f.rows), 0, 0
	for _, p := range parts {
		rows = max(rows, len(p.rows))
	}
	rows = min(rows, f.left())
	for i := range rows {
		var l line
		selected := false
		for j, p := range parts {
			if j > 0 {
				l = append(l, gap(space))
			}
			if i < len(p.rows) {
				l = append(l, p.rows[i].line...)
				selected = selected || p.rows[i].selected
			} else {
				l = append(l, gap(p.width))
			}
		}
		f.add(l)
		f.rows[len(f.rows)-1].selected = selected
	}
	for _, p := range parts {
		for _, z := range p.zones {
			if z.y < rows {
				f.zones = append(f.zones, zone{y: y + z.y, x0: x + z.x0, x1: x + z.x1, click: z.click})
			}
		}
		x += p.width + space
	}
}

func (f *frame) render(t *theme) string {
	lines := make([]string, len(f.rows))
	for i, r := range f.rows {
		lines[i] = t.render(r.line, r.selected)
	}
	return strings.Join(lines, "\n")
}
