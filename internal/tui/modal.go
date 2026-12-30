package tui

import (
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// modal is a box drawn over the current screen. update returns false to close.
type modal interface {
	update(tea.KeyPressMsg) (bool, tea.Cmd)
	view(w int) string
	field() *textinput.Model // where a paste goes, nil for nowhere
}

// confirm asks before an action. When word is set it must be typed in full.
type confirm struct {
	title, body, word string
	input             textinput.Model
	yes               tea.Cmd
}

func newConfirm(title, body, word string, yes tea.Cmd) *confirm {
	in := textinput.New()
	in.Prompt = "> "
	in.Focus()
	return &confirm{title: title, body: body, word: word, input: in, yes: yes}
}

func (c *confirm) update(k tea.KeyPressMsg) (bool, tea.Cmd) {
	switch key := k.String(); {
	case key == "esc":
		return false, nil
	case c.word == "":
		if key == "y" || key == "Y" {
			return false, c.yes
		}
		return key != "n" && key != "N", nil
	case key == "enter":
		if strings.TrimSpace(c.input.Value()) == c.word {
			return false, c.yes
		}
		return true, nil
	}
	var cmd tea.Cmd
	c.input, cmd = c.input.Update(k)
	return true, cmd
}

func (c *confirm) field() *textinput.Model {
	if c.word == "" {
		return nil
	}
	return &c.input
}

func (c *confirm) view(w int) string {
	s := yellow.Bold(true).Render(c.title) + "\n\n" + ansi.Wrap(c.body, w, "") + "\n\n"
	if c.word == "" {
		return s + accent.Render("y") + " yes   " + accent.Render("n") + " no"
	}
	return s + "Type " + bold.Render(c.word) + " and press enter:\n" + c.input.View() + "\n\n" + dim.Render("esc cancels")
}

type prompt struct {
	title, body string
	input       textinput.Model
	submit      func(string) tea.Cmd
}

func newPrompt(title, body, value string, submit func(string) tea.Cmd) *prompt {
	in := textinput.New()
	in.Prompt = "> "
	in.SetValue(value)
	in.Focus()
	return &prompt{title, body, in, submit}
}

func (p *prompt) update(k tea.KeyPressMsg) (bool, tea.Cmd) {
	switch k.String() {
	case "esc":
		return false, nil
	case "enter":
		if v := strings.TrimSpace(p.input.Value()); v != "" {
			return false, p.submit(v)
		}
		return true, nil
	}
	var cmd tea.Cmd
	p.input, cmd = p.input.Update(k)
	return true, cmd
}

func (p *prompt) field() *textinput.Model { return &p.input }

func (p *prompt) view(w int) string {
	p.input.SetWidth(w - 3)
	return bold.Render(p.title) + "\n" + dim.Render(ansi.Wrap(p.body, w, "")) + "\n\n" + p.input.View() +
		"\n\n" + dim.Render("enter runs, esc cancels")
}

type choice struct {
	label  string
	danger bool
	run    func() tea.Cmd
}

type menu struct {
	title   string
	choices []choice
	cur     int
}

func (m *menu) update(k tea.KeyPressMsg) (bool, tea.Cmd) {
	s := k.String()
	switch s {
	case "esc", "q":
		return false, nil
	case "up", "k":
		m.cur = max(0, m.cur-1)
	case "down", "j":
		m.cur = min(len(m.choices)-1, m.cur+1)
	case "enter":
		return false, m.choices[m.cur].run()
	default:
		if len(s) == 1 && s[0] >= '1' && int(s[0]-'1') < len(m.choices) {
			return false, m.choices[s[0]-'1'].run()
		}
	}
	return true, nil
}

func (m *menu) field() *textinput.Model { return nil }

func (m *menu) view(w int) string {
	var b strings.Builder
	b.WriteString(bold.Render(cell(m.title, min(w, ansi.StringWidth(m.title)))) + "\n\n")
	for i, c := range m.choices {
		l := " " + string(rune('1'+i)) + "  " + c.label + " "
		switch {
		case i == m.cur:
			l = invert.Render(l)
		case c.danger:
			l = red.Render(l)
		}
		b.WriteString(l + "\n")
	}
	return b.String() + "\n" + dim.Render("enter selects, esc closes")
}

type helpBox struct{ text string }

func (h helpBox) update(tea.KeyPressMsg) (bool, tea.Cmd) { return false, nil }
func (h helpBox) field() *textinput.Model                { return nil }
func (h helpBox) view(int) string                        { return h.text }
