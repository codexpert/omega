package tui

import (
	"context"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/codexpert/omega/internal/infra"
)

// runPage runs one command on several servers and shows each result.
type runPage struct {
	to   []infra.Server
	line string
	res  map[string]doneMsg // by server ID
	vp   viewport.Model
}

type rerunMsg struct{ page *runPage }

type ranMsg struct {
	page *runPage
	id   string
	doneMsg
}

func newRun(to []infra.Server, line string) *runPage {
	return &runPage{to: to, line: line, res: map[string]doneMsg{}, vp: viewport.New()}
}

func (p *runPage) title() string           { return "run: " + p.line }
func (p *runPage) field() *textinput.Model { return nil }
func (p *runPage) hints() string           { return "up/down scroll  R run again  y copy output  esc back" }

func (p *runPage) start(a *App) tea.Cmd {
	p.res = map[string]doneMsg{}
	var cmds []tea.Cmd
	for _, s := range p.to {
		c := a.perform(s.Name, "run: "+p.line, "", 5*time.Minute, func(ctx context.Context) (string, error) {
			return a.b.Command(ctx, s.SSH, p.line)
		})
		cmds = append(cmds, func() tea.Msg {
			m := c()
			st, ok := m.(startMsg)
			if !ok {
				return m
			}
			run := st.run
			st.run = func() tea.Msg {
				return ranMsg{p, s.ID, run().(doneMsg)}
			}
			return st
		})
	}
	return tea.Batch(cmds...)
}

func (p *runPage) update(a *App, msg tea.Msg) tea.Cmd {
	switch m := msg.(type) {
	case openedMsg:
		return p.start(a)
	case rerunMsg:
		if m.page == p {
			return p.start(a)
		}
	case ranMsg:
		if m.page == p {
			p.res[m.id] = m.doneMsg
		}
	case tea.KeyPressMsg:
		switch m.String() {
		case "R":
			if len(p.res) < len(p.to) {
				return warn("still running")
			}
			return show(newConfirm("Run again on "+plural(len(p.to), "server")+"?", p.line, "", func() tea.Msg { return rerunMsg{p} }))
		case "y":
			return tea.Batch(tea.SetClipboard(ansi.Strip(p.text(200))), say("copied the output"))
		}
		var cmd tea.Cmd
		p.vp, cmd = p.vp.Update(m)
		return cmd
	}
	return nil
}

func (p *runPage) text(w int) string {
	var b strings.Builder
	for _, s := range p.to {
		r, ok := p.res[s.ID]
		state := yellow.Render("running")
		if ok {
			state = green.Render("ok")
			if r.err != nil {
				state = red.Render(clean(r.err.Error()))
			}
		}
		b.WriteString(" " + bold.Render(clean(s.Name)) + "  " + state + "\n")
		if o := strings.TrimRight(cleanBlock(r.out), "\n "); o != "" {
			b.WriteString(ansi.Hardwrap(o, w, true) + "\n")
		} else if ok && r.err == nil {
			b.WriteString(dim.Render(" (no output)") + "\n")
		}
		b.WriteString("\n")
	}
	return b.String()
}

func (p *runPage) view(_ *App, w, h int) string {
	p.vp.SetWidth(w)
	p.vp.SetHeight(h)
	p.vp.SetContent(p.text(w))
	return p.vp.View()
}

// outputPage shows what a failed action printed.
type outputPage struct {
	name, text string
	vp         viewport.Model
}

func (p *outputPage) title() string           { return p.name }
func (p *outputPage) field() *textinput.Model { return nil }
func (p *outputPage) hints() string           { return "up/down scroll  esc back" }

func (p *outputPage) update(_ *App, msg tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	if k, ok := msg.(tea.KeyPressMsg); ok {
		p.vp, cmd = p.vp.Update(k)
	}
	return cmd
}

func (p *outputPage) view(_ *App, w, h int) string {
	p.vp.SetWidth(w)
	p.vp.SetHeight(h)
	p.vp.SetContent(ansi.Hardwrap(cleanBlock(p.text), w, true))
	return p.vp.View()
}
