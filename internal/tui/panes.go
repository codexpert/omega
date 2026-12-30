package tui

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/codexpert/omega/internal/infra"
	"github.com/codexpert/omega/internal/services"
)

// panesPage is one item of a provider with several views, such as a domain.
type panesPage struct {
	it    services.Item
	panes []paneState
	cur   int
	rng   services.Range
}

type paneState struct {
	services.Pane
	c    services.Content
	have bool
	busy bool
	err  error
	at   time.Time
	seq  int // of the newest request; older replies are dropped
	l    list
	vp   viewport.Model
}

func (s *paneState) old() bool { return !s.Manual && time.Since(s.at) > time.Minute }

type paneMsg struct {
	page *panesPage
	pane int
	seq  int
	c    services.Content
	err  error
}

func newPanes(it services.Item, panes []services.Pane) *panesPage {
	p := &panesPage{it: it}
	for _, x := range panes {
		p.panes = append(p.panes, paneState{Pane: x, l: newList(), vp: viewport.New()})
	}
	if i := slices.IndexFunc(panes, func(x services.Pane) bool { return len(x.Ranges) > 0 }); i >= 0 {
		p.rng = panes[i].Ranges[0]
	}
	return p
}

func (p *panesPage) title() string { return p.it.Name }

func (p *panesPage) field() *textinput.Model { return p.panes[p.cur].l.field() }

func (p *panesPage) hints() string {
	s := &p.panes[p.cur]
	h := "tab switch  "
	if s.c.List != nil {
		h += "enter details  y copy  / filter  "
	}
	if s.ID == "dns" {
		h += "s server  "
	}
	if len(s.Ranges) > 0 {
		h += "t time range  "
	}
	return h + "a actions  w dashboard  r refresh  esc back"
}

func (p *panesPage) esc() bool {
	if l := &p.panes[p.cur].l; l.input.Value() != "" {
		l.clear()
		return true
	}
	return false
}

func (p *panesPage) load(a *App) tea.Cmd {
	i, s := p.cur, &p.panes[p.cur]
	svc, ok := a.service(p.it).(services.Paneler)
	if !ok {
		s.err = fmt.Errorf("the account %s is no longer set up", p.it.Account)
		return nil
	}
	s.busy, s.at = true, time.Now()
	s.seq++
	it, id, seq, r := p.it, s.ID, s.seq, p.rng
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(a.ctx, time.Minute)
		defer cancel()
		c, err := svc.Load(ctx, it, id, r)
		return paneMsg{p, i, seq, c, err}
	}
}

// open shows a pane, loading it if it has nothing recent.
func (p *panesPage) open(a *App, i int) tea.Cmd {
	p.cur = (i + len(p.panes)) % len(p.panes)
	if s := &p.panes[p.cur]; !s.busy && (!s.have || s.old()) {
		return p.load(a)
	}
	return nil
}

func (p *panesPage) rows() (out []services.Row) {
	s := &p.panes[p.cur]
	if s.c.List == nil {
		return nil
	}
	for _, r := range s.c.List.Rows {
		if s.l.match(strings.Join(r.Cells, " ")) {
			out = append(out, r)
		}
	}
	return
}

func rowID(rows []services.Row) func(int) string {
	return func(i int) string { return cmp.Or(rows[i].ID, strings.Join(rows[i].Cells, "\x00")) }
}

// serverAt finds the user's server with this address.
func (a *App) serverAt(ip string) (infra.Server, bool) {
	if ip != "" {
		for _, s := range a.servers {
			if s.IP == ip || s.PrivateIP == ip {
				return s, true
			}
		}
	}
	return infra.Server{}, false
}

func (p *panesPage) update(a *App, msg tea.Msg) tea.Cmd {
	switch m := msg.(type) {
	case openedMsg:
		return p.open(a, p.cur)
	case tickMsg:
		if s := &p.panes[p.cur]; !s.busy && !s.at.IsZero() && s.old() {
			return p.load(a)
		}
	case doneMsg:
		if m.target == p.it.Name {
			for i := range p.panes {
				p.panes[i].at = time.Time{} // out of date now
			}
			return p.load(a)
		}
	case itemsMsg:
		for _, it := range a.items {
			if it.ID == p.it.ID && it.Account == p.it.Account && it.Type == p.it.Type {
				p.it = it
			}
		}
	case paneMsg:
		if m.page != p || m.seq != p.panes[m.pane].seq {
			return nil
		}
		s := &p.panes[m.pane]
		s.busy, s.err = false, m.err
		if m.err == nil {
			s.c, s.have = m.c, true
		}
	case tea.KeyPressMsg:
		return p.key(a, m)
	}
	return nil
}

func (p *panesPage) key(a *App, k tea.KeyPressMsg) tea.Cmd {
	s := &p.panes[p.cur]
	rows := p.rows()
	if s.c.List != nil {
		if used, cmd := s.l.key(k, len(rows), a.h-10, rowID(rows)); used {
			return cmd
		}
	}
	switch k.String() {
	case "tab", "right":
		return p.open(a, p.cur+1)
	case "shift+tab", "left":
		return p.open(a, p.cur-1)
	case "r":
		return p.load(a)
	case "t":
		if len(s.Ranges) == 0 {
			return nil
		}
		p.rng = s.Ranges[(slices.Index(s.Ranges, p.rng)+1)%len(s.Ranges)]
		for i := range p.panes {
			if x := &p.panes[i]; len(x.Ranges) > 0 { // drop the numbers of the old range
				x.seq++
				x.have, x.busy, x.err, x.c = false, false, nil, services.Content{}
			}
		}
		return p.load(a)
	}
	if s.c.List == nil {
		if cmd := a.itemKey(k, p.it); cmd != nil {
			return cmd
		}
		var cmd tea.Cmd
		s.vp, cmd = s.vp.Update(k)
		return cmd
	}
	if len(rows) > 0 {
		r := rows[s.l.cur]
		switch k.String() {
		case "enter":
			f := &factsPage{name: clean(r.Cells[0]), facts: r.Facts, vp: viewport.New()}
			if o, ok := a.service(p.it).(services.RowOpener); ok && r.ID != "" {
				it, id := p.it, s.ID
				f.more = func(ctx context.Context) ([]services.Fact, error) { return o.OpenRow(ctx, it, id, r) }
			}
			return push(f)
		case "y":
			return copyText(clean(r.Copy))
		case "s":
			if srv, ok := a.serverAt(r.IP); ok {
				return push(newServer(srv.ID, srv.Name))
			}
			if s.ID == "dns" {
				return warn("this record does not point at one of your servers")
			}
		}
	}
	return a.itemKey(k, p.it)
}

func (p *panesPage) view(a *App, w, h int) string {
	s := &p.panes[p.cur]
	var about []string
	for _, x := range []string{p.it.Type, p.it.Owner, p.it.Account, p.it.Summary} {
		if x != "" {
			about = append(about, clean(x))
		}
	}
	line := " "
	for i, x := range p.panes {
		l := " " + x.Title
		if x.c.List != nil {
			l += fmt.Sprintf(" %d", len(x.c.List.Rows))
		}
		if l += " "; i == p.cur {
			l = invert.Render(l)
		}
		line += l + " "
	}
	if len(s.Ranges) > 0 {
		line += dim.Render("last " + p.rng.String())
	}
	if s.busy && s.have {
		line += dim.Render("  refreshing")
	}
	out := []string{" " + healthDot(p.it.Health) + " " + dim.Render(strings.Join(about, "  ·  ")), "", line + "  " + s.l.filterLine()}
	if s.err != nil {
		note := ""
		if s.have {
			note = dim.Render("   showing what was loaded before")
		}
		out = append(out, " "+red.Render(clean(s.err.Error()))+note)
	}
	for _, n := range s.c.Notes {
		out = append(out, " "+yellow.Render(clean(n)))
	}
	switch {
	case !s.have && s.err != nil:
		return strings.Join(out, "\n")
	case !s.have:
		return strings.Join(append(out, "", dim.Render(" Loading...")), "\n")
	case s.c.List != nil:
		return strings.Join(append(out, p.table(a, w, h-len(out))...), "\n")
	}
	s.vp.SetWidth(w)
	s.vp.SetHeight(max(1, h-len(out)))
	s.vp.SetContent(contentText(s.c, w))
	return strings.Join(append(out, s.vp.View()), "\n")
}

func (p *panesPage) table(a *App, w, h int) []string {
	s := &p.panes[p.cur]
	t, rows := s.c.List, p.rows()
	if len(rows) == 0 {
		msg := t.Empty
		if s.l.input.Value() != "" {
			msg = "Nothing matches the filter."
		}
		return []string{"", dim.Render(" " + msg)}
	}
	// On a narrow screen every fixed column gives up some room.
	fixed := 0
	for _, c := range t.Columns {
		fixed += c.Width + 1
	}
	width := func(c services.Column) int {
		if limit := w * 7 / 10; fixed > limit {
			return max(min(c.Width, 6), c.Width*limit/fixed)
		}
		return c.Width
	}
	line := func(get func(int) string) string {
		var b strings.Builder
		for i, c := range t.Columns {
			if c.Width == 0 {
				b.WriteString(get(i))
			} else {
				b.WriteString(cell(get(i), width(c)) + " ")
			}
		}
		return b.String()
	}
	out := []string{dim.Render(cell(" "+line(func(i int) string { return t.Columns[i].Name }), w))}
	from, to := s.l.window(len(rows), h-1, rowID(rows))
	for i := from; i < to; i++ {
		r := rows[i]
		text := line(func(j int) string {
			v := clean(r.Cells[j])
			if j == len(r.Cells)-1 {
				if srv, ok := a.serverAt(r.IP); ok {
					v += cyan.Render("  → " + clean(srv.Name))
				}
			}
			return v
		})
		out = append(out, row(w, i == s.l.cur, " "+text))
	}
	return out
}

func contentText(c services.Content, w int) string {
	var b strings.Builder
	b.WriteString("\n")
	if len(c.Stats) > 0 {
		cw := max(13, min(20, (w-2)/len(c.Stats)))
		var top, low string
		for _, f := range c.Stats {
			top += bold.Render(cell(clean(f.Value), cw))
			low += dim.Render(cell(clean(f.Label), cw))
		}
		b.WriteString(" " + top + "\n " + low + "\n\n")
	}
	if len(c.Chart) > 0 {
		b.WriteString(chart(c.Chart, cmp.Or(c.BadLabel, "5xx"), w-2, 8) + "\n")
	}
	if len(c.Tops) > 0 {
		b.WriteString(tops(c.Tops, w) + "\n")
	}
	b.WriteString(factLines(c.Facts, w))
	return b.String()
}

// chart draws bars h rows high, with a second strip for failures.
func chart(pts []services.Point, badLabel string, w, h int) string {
	const axis = 7
	var top, bad int64 = 1, 0
	for _, p := range pts {
		top, bad = max(top, p.Value), max(bad, p.Bad)
	}
	if bad > 0 {
		w -= 10 // room for the label after the failures
	}
	step := max(1, min(8, (w-axis)/len(pts))) // columns per bar, with its gap
	if fit := max(1, (w-axis)/step); len(pts) > fit {
		pts = pts[len(pts)-fit:]
	}
	gap := btoi(step > 1)
	bar := func(n, of int64, r, rows int) string {
		fill := int(float64(n) / float64(of) * float64(rows*8))
		if n > 0 {
			fill = max(fill, 1)
		}
		switch fill -= r * 8; {
		case fill <= 0:
			return strings.Repeat(" ", step)
		default:
			return strings.Repeat(string(bars[min(8, fill)-1]), step-gap) + strings.Repeat(" ", gap)
		}
	}
	var out []string
	for r := h - 1; r >= 0; r-- {
		l := ""
		switch r {
		case h - 1:
			l = short(top)
		case 0:
			l = "0"
		}
		var s strings.Builder
		for _, p := range pts {
			s.WriteString(bar(p.Value, top, r, h))
		}
		out = append(out, " "+dim.Render(right(l, axis-1))+" "+cyan.Render(s.String()))
	}
	if bad > 0 {
		var s strings.Builder
		for _, p := range pts {
			s.WriteString(bar(p.Bad, bad, 0, 1))
		}
		out = append(out, " "+dim.Render(right(badLabel, axis-1))+" "+red.Render(s.String())+dim.Render(" max "+short(bad)))
	}
	var s strings.Builder
	for i, p := range pts {
		if at := i * step; ansi.StringWidth(s.String()) <= at && at+len(p.Label) <= w-axis {
			s.WriteString(strings.Repeat(" ", at-ansi.StringWidth(s.String())) + p.Label + "  ")
		}
	}
	return strings.Join(append(out, strings.Repeat(" ", axis+1)+dim.Render(s.String())), "\n") + "\n"
}

// tops lays the rankings out in two columns when there is room.
func tops(l []services.Top, w int) string {
	cols := 1 + btoi(w >= 110)
	cw := (w - 1) / cols
	var out []string
	for ; len(l) > 0; l = l[min(cols, len(l)):] {
		group := l[:min(cols, len(l))]
		n := 1
		for _, t := range group {
			n = max(n, len(t.Rows))
		}
		for r := -1; r < n; r++ {
			line := " "
			for _, t := range group {
				s := ""
				switch {
				case r < 0:
					s = bold.Render(clean(t.Title))
				case r < len(t.Rows):
					x := t.Rows[r]
					share := meter(100*float64(x.N)/float64(max(1, t.Rows[0].N)), 8, 101, 101)
					s = right(short(x.N), 6) + " " + ansi.Strip(share) + " " + clean(x.Label)
				case r == 0:
					s = dim.Render("  none")
				}
				line += cell(s, cw-2) + "  "
			}
			out = append(out, strings.TrimRight(line, " "))
		}
		out = append(out, "")
	}
	return strings.Join(out, "\n")
}

// factsPage shows everything about one row.
type factsPage struct {
	name  string
	facts []services.Fact
	vp    viewport.Model
	more  func(context.Context) ([]services.Fact, error) // nil when there is nothing to fetch
	busy  bool
	err   error
}

type rowMsg struct {
	page  *factsPage
	facts []services.Fact
	err   error
}

func (p *factsPage) title() string           { return p.name }
func (p *factsPage) field() *textinput.Model { return nil }
func (p *factsPage) hints() string           { return "up/down scroll  esc back" }

func (p *factsPage) update(a *App, msg tea.Msg) tea.Cmd {
	switch m := msg.(type) {
	case openedMsg:
		if p.more == nil {
			return nil
		}
		p.busy = true
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
			defer cancel()
			f, err := p.more(ctx)
			return rowMsg{p, f, err}
		}
	case rowMsg:
		if m.page == p {
			p.busy, p.err = false, m.err
			p.facts = append(slices.Clone(p.facts), m.facts...)
		}
	case tea.KeyPressMsg:
		var cmd tea.Cmd
		p.vp, cmd = p.vp.Update(m)
		return cmd
	}
	return nil
}

func (p *factsPage) view(_ *App, w, h int) string {
	s := "\n" + factLines(p.facts, w)
	switch {
	case p.busy:
		s += "\n " + dim.Render("Loading...")
	case p.err != nil:
		s += "\n " + red.Render(clean(p.err.Error()))
	}
	p.vp.SetWidth(w)
	p.vp.SetHeight(h)
	p.vp.SetContent(s)
	return p.vp.View()
}
