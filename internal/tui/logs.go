package tui

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/codexpert/omega/internal/infra"
	"github.com/codexpert/omega/internal/inspect"
)

// logPicker chooses what to follow on a server.
type logPicker struct {
	s    infra.Server
	l    list
	src  []inspect.LogSource
	busy bool
	err  error
}

func newLogPicker(s infra.Server) *logPicker { return &logPicker{s: s, l: newList()} }
func (p *logPicker) title() string           { return p.s.Name + " logs" }
func (p *logPicker) field() *textinput.Model { return p.l.field() }
func (p *logPicker) hints() string           { return "enter follow  / filter  r reload  esc back" }
func (p *logPicker) esc() bool {
	used := p.l.input.Value() != ""
	p.l.clear()
	return used
}

func (p *logPicker) rows() (out []inspect.LogSource) {
	for _, s := range p.src {
		if p.l.match(s.Kind + " " + s.Label) {
			out = append(out, s)
		}
	}
	return
}

func (p *logPicker) load(a *App) tea.Cmd {
	if p.busy {
		return nil
	}
	if h := a.healthOf(p.s.ID); h.paused {
		p.err = h.err
		return nil
	}
	p.busy = true
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
		defer cancel()
		d, err := a.b.Details(ctx, p.s.SSH)
		return detailsMsg{p.s.ID, d, err}
	}
}

func (p *logPicker) update(a *App, msg tea.Msg) tea.Cmd {
	switch m := msg.(type) {
	case openedMsg, shellMsg:
		return p.load(a)
	case detailsMsg:
		if m.id == p.s.ID {
			p.busy, p.err = false, m.err
			if m.err == nil {
				p.src = m.d.Logs
			}
		}
	case tea.KeyPressMsg:
		rows := p.rows()
		id := func(i int) string { return rows[i].Kind + rows[i].Label }
		if used, cmd := p.l.key(m, len(rows), a.h-6, id); used {
			return cmd
		}
		switch m.String() {
		case "enter":
			if len(rows) > 0 {
				return push(newLog(p.s, rows[p.l.cur]))
			}
		case "r":
			a.wake(p.s.ID)
			return p.load(a)
		case "s":
			return a.shell(p.s)
		}
	}
	return nil
}

func (p *logPicker) view(_ *App, w, h int) string {
	out := []string{" " + bold.Render("Choose a log to follow") + "  " + p.l.filterLine()}
	rows := p.rows()
	switch {
	case p.err != nil:
		return out[0] + "\n\n " + red.Render(clean(p.err.Error())) + dim.Render("   s log in   r try again")
	case p.src == nil && p.busy:
		return out[0] + "\n\n Looking for logs..."
	case len(rows) == 0:
		return out[0] + "\n\n No logs found."
	}
	from, to := p.l.window(len(rows), h-1, func(i int) string { return rows[i].Kind + rows[i].Label })
	for i := from; i < to; i++ {
		out = append(out, row(w, i == p.l.cur, " "+dim.Render(cell(rows[i].Kind, 11))+clean(rows[i].Label)))
	}
	return strings.Join(out, "\n")
}

const maxLines = 10000

type logLine struct {
	text string
	sev  int // 0 plain, 1 warning, 2 error
}

type logMsg struct {
	page  *logPage
	gen   int
	lines []string
	ended bool
	err   error
}

// logPage follows one log.
type logPage struct {
	s      infra.Server
	src    inspect.LogSource
	lines  []logLine
	off    int // matching lines below the bottom of the screen; 0 follows
	hold   bool
	errs   bool
	wrap   bool
	typed  bool
	filter textinput.Model
	stop   context.CancelFunc
	gen    int
	state  string
}

func newLog(s infra.Server, src inspect.LogSource) *logPage {
	in := textinput.New()
	in.Prompt = "/"
	return &logPage{s: s, src: src, filter: in, wrap: true, errs: false}
}

func (p *logPage) title() string { return p.s.Name + ": " + p.src.Label }
func (p *logPage) field() *textinput.Model {
	if p.typed {
		return &p.filter
	}
	return nil
}
func (p *logPage) hints() string {
	return "/ filter  e errors only  space pause  G latest  w wrap  c clear  r reconnect  esc back"
}

func (p *logPage) esc() bool {
	if p.filter.Value() == "" {
		return false
	}
	p.filter.SetValue("")
	p.off = 0
	return true
}

func (p *logPage) close() {
	if p.stop != nil {
		p.stop()
	}
}

func (p *logPage) start(a *App) tea.Cmd {
	p.close()
	ctx, cancel := context.WithCancel(a.ctx)
	p.stop = cancel
	p.gen++
	gen := p.gen
	p.state = "connecting"
	return func() tea.Msg {
		ch, wait, err := a.b.Follow(ctx, p.s.SSH, p.src)
		if err != nil {
			return logMsg{page: p, gen: gen, ended: true, err: err}
		}
		return logOpen{p, gen, ch, wait}
	}
}

type logOpen struct {
	page *logPage
	gen  int
	ch   <-chan string
	wait func() error
}

// next waits for a line, then takes whatever else is ready, so a busy log
// costs one redraw per batch rather than one per line.
func (o logOpen) next() tea.Cmd {
	return func() tea.Msg {
		m := logMsg{page: o.page, gen: o.gen}
		l, ok := <-o.ch
		for ok {
			m.lines = append(m.lines, l)
			if len(m.lines) >= 1000 {
				break
			}
			select {
			case l, ok = <-o.ch:
				continue
			default:
			}
			break
		}
		if !ok {
			m.ended, m.err = true, o.wait()
		}
		return logBatch{m, o}
	}
}

type logBatch struct {
	logMsg
	from logOpen
}

var (
	errRE  = regexp.MustCompile(`(?i)\b(error|err|fatal|crit(ical)?|panic|emerg(ency)?|alert|exception|segfault|failed|failure|denied)\b`)
	warnRE = regexp.MustCompile(`(?i)\b(warn(ing)?|deprecated|timed? ?out|retry(ing)?)\b`)
)

func (p *logPage) add(lines []string) {
	for _, t := range lines {
		l := logLine{text: clean(t)}
		if errRE.MatchString(l.text) {
			l.sev = 2
		} else if warnRE.MatchString(l.text) {
			l.sev = 1
		}
		p.lines = append(p.lines, l)
		// Keep the same lines on screen while the user reads older ones.
		if (p.hold || p.off > 0) && p.shows(l) {
			p.off++
		}
	}
	if n := len(p.lines) - maxLines; n > 0 {
		p.lines = append([]logLine(nil), p.lines[n:]...)
	}
}

func (p *logPage) shows(l logLine) bool {
	if p.errs && l.sev == 0 {
		return false
	}
	f := strings.ToLower(p.filter.Value())
	return f == "" || strings.Contains(strings.ToLower(l.text), f)
}

func (p *logPage) update(a *App, msg tea.Msg) tea.Cmd {
	switch m := msg.(type) {
	case openedMsg:
		return p.start(a)
	case logOpen:
		if m.page != p || m.gen != p.gen {
			return nil
		}
		p.state = "following"
		return m.next()
	case logBatch:
		if m.page != p || m.gen != p.gen {
			return nil
		}
		p.add(m.lines)
		if !m.ended {
			return m.from.next()
		}
		p.ended(m.err)
	case logMsg:
		if m.page == p && m.gen == p.gen {
			p.ended(m.err)
		}
	case tea.KeyPressMsg:
		return p.key(a, m)
	}
	return nil
}

func (p *logPage) ended(err error) {
	p.state = "ended, press r to reconnect"
	if err != nil {
		p.state = "stopped: " + clean(err.Error()) + " (r to reconnect)"
	}
}

func (p *logPage) key(a *App, k tea.KeyPressMsg) tea.Cmd {
	if p.typed {
		switch k.String() {
		case "enter":
			p.typed = false
			p.filter.Blur()
			return nil
		case "esc":
			p.typed = false
			p.filter.Blur()
			p.filter.SetValue("")
			p.off = 0
			return nil
		}
		var cmd tea.Cmd
		p.filter, cmd = p.filter.Update(k)
		p.off = 0
		return cmd
	}
	page := max(1, a.h-6)
	switch k.String() {
	case "/":
		p.typed = true
		return p.filter.Focus()
	case "e":
		p.errs, p.off = !p.errs, 0
	case "w":
		p.wrap = !p.wrap
	case "c":
		p.lines, p.off = nil, 0
	case "space":
		p.hold = !p.hold
		if !p.hold {
			p.off = 0
		}
	case "up", "k":
		p.off++
	case "down", "j":
		p.off--
	case "pgup", "ctrl+u":
		p.off += page
	case "pgdown", "ctrl+d":
		p.off -= page
	case "home", "g":
		p.off = len(p.lines)
	case "end", "G":
		p.off, p.hold = 0, false
	case "r":
		p.lines, p.off, p.hold = nil, 0, false
		return p.start(a)
	}
	p.off = max(0, p.off)
	return nil
}

func (p *logPage) view(_ *App, w, h int) string {
	var match []logLine
	for _, l := range p.lines {
		if p.shows(l) {
			match = append(match, l)
		}
	}
	h--
	p.off = max(0, min(p.off, len(match)-1))
	var rows []string // bottom to top
	for i := len(match) - 1 - p.off; i >= 0 && len(rows) < h; i-- {
		l := match[i]
		parts := []string{ansi.Truncate(l.text, w, "…")}
		if p.wrap {
			parts = strings.Split(ansi.Hardwrap(l.text, w, true), "\n")
		}
		for j := len(parts) - 1; j >= 0 && len(rows) < h; j-- {
			switch l.sev {
			case 2:
				parts[j] = red.Render(parts[j])
			case 1:
				parts[j] = yellow.Render(parts[j])
			}
			rows = append(rows, parts[j])
		}
	}
	state := p.state
	switch {
	case state != "following":
	case p.hold:
		state = "paused"
	case p.off > 0:
		state = fmt.Sprintf("scrolled back, %d newer", p.off)
	}
	st := green
	if state != "following" {
		st = yellow
	}
	head := " " + st.Render("● "+state) + dim.Render(fmt.Sprintf("  %d of %s", len(match), plural(len(p.lines), "line")))
	if p.errs {
		head += "  " + red.Render("errors and warnings only")
	}
	if p.typed || p.filter.Value() != "" {
		head += "  " + cyan.Render(p.filter.View())
	}
	out := []string{head}
	for i := len(rows) - 1; i >= 0; i-- {
		out = append(out, rows[i])
	}
	if len(rows) == 0 && p.state == "following" {
		out = append(out, dim.Render(" Nothing to show yet."))
	}
	return strings.Join(out, "\n")
}
