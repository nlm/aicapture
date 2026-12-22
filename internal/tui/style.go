package tui

import (
	"image/color"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type ink uint8

const (
	inkText ink = iota
	inkDim
	inkBlue
	inkOrange
	inkRed
	inkRule
	inkGray // bars that are neither good nor bad
	inkWait // the waiting part of a request
	inkCount
)

// span is a piece of text in one style. Create it with sp, which removes
// control characters.
type span struct {
	text    string
	ink     ink
	bold    bool
	reverse bool
}

type line []span

func sp(text string, c ink) span  { return span{text: clean(text), ink: c} }
func bold(text string) span       { return span{text: clean(text), bold: true} }
func txt(text string) line        { return line{sp(text, inkText)} }
func dim(text string) line        { return line{sp(text, inkDim)} }
func in(c ink, text string) line  { return line{sp(text, c)} }
func gap(n int) span              { return span{text: strings.Repeat(" ", max(0, n))} }
func (l line) width() (width int) { return ansi.StringWidth(l.plain()) }

func (l line) plain() string {
	var b strings.Builder
	for _, s := range l {
		b.WriteString(s.text)
	}
	return b.String()
}

// fit cuts or pads l to exactly width cells.
func (l line) fit(width int, right bool) line {
	width = max(0, width)
	w := l.width()
	if w <= width {
		if right {
			return append(line{gap(width - w)}, l...)
		}
		return append(l[:len(l):len(l)], gap(width-w))
	}
	var out line
	left := width
	for i, s := range l {
		sw := ansi.StringWidth(s.text)
		more := i < len(l)-1
		if sw < left || sw == left && !more {
			out = append(out, s)
			left -= sw
			continue
		}
		s.text = ansi.Truncate(s.text+" ", left, "…")
		out = append(out, s)
		left -= ansi.StringWidth(s.text)
		break
	}
	return append(out, gap(left))
}

// clean makes text from outside safe to show on one line.
func clean(s string) string {
	plain := true
	for i := range len(s) {
		if s[i] < 0x20 || s[i] >= 0x7f {
			plain = false
			break
		}
	}
	if plain {
		return s
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t' || unicode.IsControl(r):
			return ' '
		case r == utf8.RuneError || unicode.Is(unicode.Cf, r): // such as text direction changes
			return -1
		}
		return r
	}, ansi.Strip(strings.ToValidUTF8(s, "\uFFFD")))
}

// theme turns lines into terminal output.
type theme struct {
	inks     [inkCount]color.Color
	selected color.Color
	noColor  bool
}

func newTheme(dark, noColor bool) *theme {
	c := lipgloss.Color
	t := &theme{noColor: noColor}
	if dark {
		t.inks = [inkCount]color.Color{nil, c("#93a1af"), c("#5bb8ff"), c("#ffb454"), c("#ff8a80"), c("#2b3641"), c("#8796a5"), c("#64727f")}
		t.selected = c("#1b3b57")
	} else {
		t.inks = [inkCount]color.Color{nil, c("#586572"), c("#0a62b0"), c("#955400"), c("#bb2d24"), c("#c5cdd5"), c("#7d8a97"), c("#97a3ae")}
		t.selected = c("#cbe3f8")
	}
	return t
}

func (t *theme) render(l line, selected bool) string {
	var b strings.Builder
	for _, s := range l {
		if s.text == "" {
			continue
		}
		st := lipgloss.NewStyle().Bold(s.bold).Reverse(s.reverse)
		if !t.noColor {
			if c := t.inks[s.ink]; c != nil {
				st = st.Foreground(c)
			}
			if selected {
				st = st.Background(t.selected)
			}
		} else if selected {
			st = st.Reverse(true)
		}
		b.WriteString(st.Render(s.text))
	}
	return b.String()
}
