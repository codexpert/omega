package tui

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Only the terminal's own 16 colours are used, so Omega follows its theme.
var (
	red    = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	green  = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	yellow = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	cyan   = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	dim    = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	bold   = lipgloss.NewStyle().Bold(true)
	invert = lipgloss.NewStyle().Reverse(true)
	accent = lipgloss.NewStyle().Foreground(lipgloss.Color("6")).Bold(true)
	box    = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("6")).Padding(0, 1)
)

// clean makes remote text safe to print on one line. Server names, log lines
// and issue titles are all written by others and could carry escape codes.
func clean(s string) string {
	s = ansi.Strip(s)
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n':
			return ' '
		case unicode.IsControl(r),
			r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069, r == 0x200E, r == 0x200F:
			return -1
		}
		return r
	}, s)
}

func cleanBlock(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, l := range lines {
		lines[i] = clean(strings.ReplaceAll(l, "\t", "    "))
	}
	return strings.Join(lines, "\n")
}

// cell fits s to exactly w columns.
func cell(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = ansi.Truncate(s, w, "…")
	return s + strings.Repeat(" ", max(0, w-ansi.StringWidth(s)))
}

func right(s string, w int) string {
	if n := w - ansi.StringWidth(s); n > 0 {
		return strings.Repeat(" ", n) + s
	}
	return cell(s, w)
}

func row(w int, selected bool, s string) string {
	s = cell(s, w)
	if selected {
		return invert.Render(ansi.Strip(s))
	}
	return s
}

func level(p, warn, bad float64) lipgloss.Style {
	switch {
	case p >= bad:
		return red
	case p >= warn:
		return yellow
	}
	return green
}

func percent(p, warn, bad float64) string {
	return level(p, warn, bad).Render(fmt.Sprintf("%3.0f%%", p))
}

func meter(p float64, w int, warn, bad float64) string {
	n := min(w, max(0, int(p/100*float64(w)+0.5)))
	return level(p, warn, bad).Render(strings.Repeat("█", n)) + dim.Render(strings.Repeat("░", w-n))
}

var bars = []rune("▁▂▃▄▅▆▇█")

func spark(v []float64, w int) string {
	if len(v) > w {
		v = v[len(v)-w:]
	}
	var b strings.Builder
	for _, p := range v {
		b.WriteString(level(p, 70, 90).Render(string(bars[min(7, max(0, int(p/100*8)))])))
	}
	b.WriteString(strings.Repeat(" ", w-len(v)))
	return b.String()
}

func size(b float64) string {
	for _, u := range []string{"B", "K", "M", "G", "T"} {
		if b < 1000 || u == "T" {
			if b < 10 && u != "B" {
				return fmt.Sprintf("%.1f%s", b, u)
			}
			return fmt.Sprintf("%.0f%s", b, u)
		}
		b /= 1024
	}
	return ""
}

func span(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 365*24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
	return fmt.Sprintf("%.1fy", d.Hours()/24/365)
}

func ago(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return span(max(0, time.Since(t)))
}

func plural(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

// fill pads or cuts a block to exactly h lines.
func fill(s string, h int) string {
	l := strings.Split(s, "\n")
	if len(l) > h {
		l = l[:max(0, h)]
	}
	for len(l) < h {
		l = append(l, "")
	}
	return strings.Join(l, "\n")
}
