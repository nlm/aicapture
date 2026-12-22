package tui

import (
	"slices"

	tea "charm.land/bubbletea/v2"
)

// column describes a table column. Widths include a space after the text.
type column struct {
	title string
	short string // title in a narrow terminal
	width int
	min   int // 0: can't get narrower
	right bool
	drop  int    // the highest go first if there isn't enough room; 0 stays
	sort  string // sort order that a click on the title chooses
}

// layout returns the columns that fit, and how wide they are.
func layout(cols []column, width int) (visible, widths []int) {
	for i := range cols {
		visible = append(visible, i)
	}
	least := func(c column) int {
		if c.min > 0 {
			return c.min
		}
		return c.width
	}
	total := func(of func(column) int) (n int) {
		for _, i := range visible {
			n += of(cols[i])
		}
		return n
	}
	for total(least) > width {
		worst := -1
		for at, i := range visible {
			if cols[i].drop > 0 && (worst < 0 || cols[i].drop > cols[visible[worst]].drop) {
				worst = at
			}
		}
		if worst < 0 {
			break
		}
		visible = slices.Delete(visible, worst, worst+1)
	}
	wanted, minimum := total(func(c column) int { return c.width }), total(least)
	used := 0
	for _, i := range visible {
		w := cols[i].width
		if wanted <= width {
			w = w * width / max(1, wanted)
		} else if wanted > minimum {
			w -= (w - least(cols[i])) * (wanted - max(width, minimum)) / (wanted - minimum)
		}
		widths = append(widths, w)
		used += w
	}
	for _, limit := range []func(column) int{least, func(column) int { return 1 }} { // rounding, or a tiny terminal
		for shrunk := true; shrunk && used > width; {
			shrunk = false
			for at := range widths {
				if used > width && widths[at] > limit(cols[visible[at]]) {
					widths[at]--
					used--
					shrunk = true
				}
			}
		}
	}
	return visible, widths
}

type table struct {
	cols     []column
	rows     [][]line
	selected int // -1: none
	scroll   int // first row to show
	sorted   string
	onSort   func(Model, string) (Model, tea.Cmd)
	onClick  func(m Model, row int) (Model, tea.Cmd)
}

// draw adds the header and as many rows as fit in height to f.
func (t table) draw(f *frame, height int) (from, to int) {
	visible, widths := layout(t.cols, f.width)
	var head line
	type title struct {
		x0, x1 int
		sort   string
	}
	var titles []title
	x := 0
	for j, i := range visible {
		c := t.cols[i]
		text := c.title
		if len(text) > widths[j]-1 && c.short != "" {
			text = c.short
		}
		s := sp(text, inkDim)
		if c.sort != "" && c.sort == t.sorted {
			s = bold(text)
		}
		head = append(head, cell(line{s}, widths[j], c.right)...)
		if c.sort != "" {
			titles = append(titles, title{x, x + widths[j], c.sort})
		}
		x += widths[j]
	}
	f.add(head)
	if t.onSort != nil {
		for _, h := range titles {
			f.click(h.x0, h.x1, func(m Model) (Model, tea.Cmd) { return t.onSort(m, h.sort) })
		}
	}
	n := max(0, min(height-1, f.left()))
	from = window(len(t.rows), n, t.scroll, t.selected)
	to = min(len(t.rows), from+n)
	for r := from; r < to; r++ {
		var l line
		for j, i := range visible {
			var c line
			if i < len(t.rows[r]) {
				c = t.rows[r][i]
			}
			l = append(l, cell(c, widths[j], t.cols[i].right)...)
		}
		f.add(l)
		f.rows[len(f.rows)-1].selected = r == t.selected
		if t.onClick != nil {
			f.click(0, f.width, func(m Model) (Model, tea.Cmd) { return t.onClick(m, r) })
		}
	}
	return from, to
}

func cell(l line, width int, right bool) line {
	return append(l.fit(width-1, right), gap(1))
}

// window returns the first of n visible rows, so that the selected one shows.
func window(total, n, scroll, selected int) int {
	if selected >= 0 {
		scroll = max(min(scroll, selected), selected-n+1)
	}
	return max(0, min(scroll, total-n))
}
