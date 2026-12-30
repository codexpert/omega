package tui

import (
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
)

// list is the cursor, scrolling and "/" filter shared by every table.
type list struct {
	cur, off  int
	sel       string // ID of the selected row, so a refresh cannot swap it
	filtering bool
	input     textinput.Model
}

func newList() list {
	in := textinput.New()
	in.Prompt = "/"
	in.Placeholder = "type to filter"
	return list{input: in}
}

// track puts the cursor back on the selected item after rows have changed.
func (l *list) track(n int, id func(int) string) {
	l.cur = max(0, min(l.cur, n-1))
	if n == 0 {
		return
	}
	if l.sel != "" && id(l.cur) != l.sel {
		for i := range n {
			if id(i) == l.sel {
				l.cur = i
				return
			}
		}
	}
	l.sel = id(l.cur)
}

// to moves the cursor to row i.
func (l *list) to(i int) { l.cur, l.sel = i, "" }

// field is the filter's text input while it has the keyboard.
func (l *list) field() *textinput.Model {
	if l.filtering {
		return &l.input
	}
	return nil
}

// key handles navigation and filtering, reporting whether it used the key.
// When it did not, cur is a valid row as long as n > 0.
func (l *list) key(k tea.KeyPressMsg, n, page int, id func(int) string) (bool, tea.Cmd) {
	l.track(n, id)
	was := l.cur
	used, cmd := l.press(k, n, page)
	if l.cur != was {
		l.sel = ""
	}
	if !l.filtering && used && k.String() != "esc" {
		l.track(n, id)
	}
	return used, cmd
}

func (l *list) press(k tea.KeyPressMsg, n, page int) (bool, tea.Cmd) {
	if l.filtering {
		switch k.String() {
		case "enter":
			l.filtering = false
			l.input.Blur()
			return true, nil
		case "esc":
			l.clear()
			return true, nil
		case "up", "down":
		default:
			var cmd tea.Cmd
			l.input, cmd = l.input.Update(k)
			l.to(0)
			return true, cmd
		}
	}
	switch k.String() {
	case "up", "k":
		l.cur--
	case "down", "j":
		l.cur++
	case "pgup", "ctrl+u":
		l.cur -= page
	case "pgdown", "ctrl+d":
		l.cur += page
	case "home", "g":
		l.cur = 0
	case "end", "G":
		l.cur = n - 1
	case "/":
		l.filtering = true
		return true, l.input.Focus()
	case "esc":
		if l.input.Value() == "" {
			return false, nil
		}
		l.clear()
		return true, nil
	default:
		return false, nil
	}
	l.cur = max(0, min(l.cur, n-1))
	return true, nil
}

func (l *list) clear() {
	l.filtering = false
	l.input.Blur()
	l.input.SetValue("")
	l.to(0)
}

// window returns the visible slice of n rows for a height of h.
func (l *list) window(n, h int, id func(int) string) (int, int) {
	l.track(n, id)
	h = max(1, h)
	if l.cur < l.off {
		l.off = l.cur
	}
	if l.cur >= l.off+h {
		l.off = l.cur - h + 1
	}
	l.off = max(0, min(l.off, n-h))
	return l.off, min(n, l.off+h)
}

// match reports whether every word of the filter appears in the text.
func (l *list) match(text string) bool {
	text = strings.ToLower(text)
	for _, w := range strings.Fields(strings.ToLower(l.input.Value())) {
		if !strings.Contains(text, w) {
			return false
		}
	}
	return true
}

func (l *list) filterLine() string {
	if !l.filtering && l.input.Value() == "" {
		return ""
	}
	return cyan.Render(l.input.View())
}
