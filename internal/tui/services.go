package tui

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/codexpert/omega/internal/services"
)

func sortItems(l []services.Item) {
	rank := map[services.Health]int{services.Bad: 0, services.Warn: 1, services.OK: 2}
	many := crowds(l)
	slices.SortStableFunc(l, func(a, b services.Item) int {
		return cmp.Or(cmp.Compare(btoi(many[crowdOf(a)] > 0), btoi(many[crowdOf(b)] > 0)), cmp.Compare(rank[a.Health], rank[b.Health]), cmp.Compare(a.Kind, b.Kind),
			cmp.Compare(a.Type, b.Type), cmp.Compare(a.Name, b.Name))
	})
}

// A crowd is a kind of item in one account with so many problems that listing
// each one would bury everything else, such as customers' unverified domains.
type crowd struct{ account, kind, typ string }

func crowdOf(it services.Item) crowd { return crowd{it.Account, it.Kind, it.Type} }

const crowdSize = 20

// crowds counts the problems in each crowd.
func crowds(l []services.Item) map[crowd]int {
	n := map[crowd]int{}
	for _, it := range l {
		n[crowdOf(it)] += btoi(it.Health != services.OK)
	}
	maps.DeleteFunc(n, func(_ crowd, n int) bool { return n < crowdSize })
	return n
}

// openCrowd shows a crowd's problems in the Services tab.
func (a *App) openCrowd(c crowd) tea.Cmd {
	for i, t := range a.tabs {
		if v, ok := t.(*servicesTab); ok {
			for len(a.stack) > 0 {
				a.pop()
			}
			a.tab, v.kind, v.sort = i, c.kind, 0
			v.l.clear()
			v.l.input.SetValue(c.account + " " + c.typ + " problem")
		}
	}
	return nil
}

func (a *App) service(it services.Item) services.Service {
	for _, s := range a.b.Services {
		if s.Account() == it.Account && s.Kind() == it.Kind {
			return s
		}
	}
	return nil
}

func itemID(rows []services.Item) func(int) string {
	return func(i int) string { return rows[i].Account + "/" + rows[i].Type + "/" + rows[i].ID }
}

func healthDot(h services.Health) string {
	switch h {
	case services.Bad:
		return red.Render("●")
	case services.Warn:
		return yellow.Render("▲")
	}
	return green.Render("●")
}

// openItem opens an item as panes when its provider has them.
func (a *App) openItem(it services.Item) tea.Cmd {
	if s, ok := a.service(it).(services.Paneler); ok {
		if l := s.Panes(it); len(l) > 0 {
			return push(newPanes(it, l))
		}
	}
	return push(newItem(it))
}

// servicesTab lists every item, or those of one provider.
type servicesTab struct {
	l    list
	kind string // "" is all
	sort int
}

var itemSorts = []string{"problems first", "volume", "failures", "name"}

func newServices() *servicesTab                { return &servicesTab{l: newList()} }
func (v *servicesTab) title() string           { return "Services" }
func (v *servicesTab) field() *textinput.Model { return v.l.field() }
func (v *servicesTab) hints() string {
	return "enter open  a actions  left/right provider  o sort  w dashboard  / filter  r refresh"
}

// kinds are the providers in use, after "" for all of them.
func (a *App) kinds() []string {
	out := []string{""}
	for _, s := range a.b.Services {
		if !slices.Contains(out, s.Kind()) {
			out = append(out, s.Kind())
		}
	}
	if slices.Sort(out); len(out) == 2 {
		return out[1:] // one provider needs no "all"
	}
	return out
}

func (v *servicesTab) rows(a *App) (out []services.Item) {
	for _, it := range a.items {
		state := string(it.Health)
		if it.Health != services.OK {
			state += " problem"
		}
		if (v.kind == "" || v.kind == it.Kind) &&
			v.l.match(strings.Join([]string{it.Account, it.Kind, it.Type, it.Name, it.Owner, it.Summary, state}, " ")) {
			out = append(out, it)
		}
	}
	num := func(it services.Item) (volume, failures int64) {
		switch {
		case it.Traffic != nil:
			return it.Traffic.Requests, it.Traffic.Errors
		case it.Mail != nil:
			return it.Mail.Sent, it.Mail.Bounced
		}
		return -1, -1
	}
	slices.SortStableFunc(out, func(x, y services.Item) int {
		xv, xf := num(x)
		yv, yf := num(y)
		switch itemSorts[v.sort] {
		case "volume":
			return cmp.Compare(yv, xv)
		case "failures":
			return cmp.Compare(yf, xf)
		case "name":
			return cmp.Compare(x.Name, y.Name)
		}
		return 0 // a.items has the problems first
	})
	return
}

func (v *servicesTab) update(a *App, msg tea.Msg) tea.Cmd {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	rows := v.rows(a)
	if used, cmd := v.l.key(k, len(rows), a.h-7, itemID(rows)); used {
		return cmd
	}
	switch k.String() {
	case "left", "right":
		kinds := a.kinds()
		d := 1
		if k.String() == "left" {
			d = len(kinds) - 1
		}
		v.kind = kinds[(max(0, slices.Index(kinds, v.kind))+d)%len(kinds)]
		v.l.to(0)
		return nil
	case "o":
		v.sort = (v.sort + 1) % len(itemSorts)
		v.l.to(0)
		return nil
	}
	if len(rows) == 0 {
		return nil
	}
	if k.String() == "enter" {
		return a.openItem(rows[v.l.cur])
	}
	return a.itemKey(k, rows[v.l.cur])
}

func (a *App) itemKey(k tea.KeyPressMsg, it services.Item) tea.Cmd {
	switch k.String() {
	case "w":
		return openURL(it.URL)
	case "a":
		s := a.service(it)
		if s == nil {
			return warn("the account %s is no longer set up", it.Account)
		}
		if a.b.Config.ReadOnly {
			return warn("read_only is on in the config, so actions are off")
		}
		m := &menu{title: clean(it.Name)}
		for _, act := range s.Actions(it) {
			m.choices = append(m.choices, choice{act.Label, false, func() tea.Cmd {
				return show(newConfirm(act.Label+": "+clean(it.Name)+"?", act.Confirm, "",
					a.perform(it.Name, act.Label, "services", time.Minute, func(ctx context.Context) (string, error) { return "", s.Do(ctx, it, act.ID) })))
			}})
		}
		if len(m.choices) == 0 {
			return warn("no actions for this %s", it.Type)
		}
		return show(m)
	}
	return nil
}

func (v *servicesTab) view(a *App, w, h int) string {
	if len(a.b.Services) == 0 {
		return "\n No DNS, CDN or email accounts yet. Quit and run any of these:\n\n" +
			"   omega auth add cloudflare <name>\n   omega auth add bunny <name>\n   omega auth add postmark <name>\n   omega auth add postshiba <name>"
	}
	kinds := a.kinds()
	if len(kinds) == 1 {
		v.kind = kinds[0]
	}
	rows := v.rows(a)
	line := " "
	for _, k := range kinds {
		n := 0
		for _, it := range a.items {
			n += btoi(k == "" || it.Kind == k)
		}
		l := fmt.Sprintf(" %s %d ", cmp.Or(k, "all"), n)
		if k == v.kind {
			l = invert.Render(l)
		}
		line += l + " "
	}
	line += dim.Render("sorted by " + itemSorts[v.sort])
	if a.itemsBusy {
		line += dim.Render(", refreshing")
	}
	out := []string{line + "  " + v.l.filterLine()}
	for _, e := range a.itemErrs {
		out = append(out, " "+red.Render(e))
	}
	traffic, mail, owners := false, false, map[string]bool{}
	for _, it := range rows {
		traffic = traffic || v.kind != "" && it.Traffic != nil
		mail = mail || v.kind != "" && it.Mail != nil
		owners[it.Owner] = true
	}
	name := min(34, w/4)
	head := "   " + cell("NAME", name) + " "
	if traffic {
		head += right("REQUESTS", 9) + "  " + cell("LAST 24 HOURS", 24) + " " + right("CACHED", 7) + right("DATA", 8) + right("5XX", 8) + right("THREATS", 9) + "  "
	}
	if mail {
		head += right("SENT 7D", 8) + "  " + cell("DAILY", 7) + right("BOUNCED", 9) + right("SPAM", 6) + "  "
	}
	owner := btoi(len(owners) > 1 && w >= 120) * 18
	if owner > 0 {
		head += cell("OWNER", owner) + " "
	}
	out = append(out, dim.Render(cell(head+"SUMMARY", w)))
	if len(rows) == 0 && !a.itemsBusy {
		out = append(out, dim.Render(" Nothing to show."))
	}
	from, to := v.l.window(len(rows), h-len(out), itemID(rows))
	for i := from; i < to; i++ {
		it := rows[i]
		s := " " + healthDot(it.Health) + " " + bold.Render(cell(clean(it.Name), name)) + " "
		if traffic {
			s += trafficCells(it.Traffic) + "  "
		}
		if mail {
			s += mailCells(it.Mail) + "  "
		}
		if owner > 0 {
			s += dim.Render(cell(clean(it.Owner), owner)) + " "
		}
		sum := clean(it.Summary)
		if t := it.Traffic; t != nil && !traffic {
			sum = short(t.Requests) + " requests in 24h, " + sum
		}
		if it.Kind != "cloudflare" || v.kind == "" { // Cloudflare has only zones
			sum = dim.Render(clean(it.Type)+"  ") + sum
		}
		out = append(out, row(w, i == v.l.cur, s+sum))
	}
	return strings.Join(out, "\n")
}

// trafficCells fills the traffic columns of the list.
func trafficCells(t *services.Traffic) string {
	if t == nil {
		return right("-", 9) + "  " + strings.Repeat(" ", 24) + " " + right("-", 7) + right("-", 8) + right("-", 8) + right("-", 9)
	}
	cached := "-"
	if t.Requests > 0 {
		cached = fmt.Sprintf("%.0f%%", 100*float64(t.Cached)/float64(t.Requests))
	}
	bad := right(short(t.Errors), 8)
	switch {
	case t.Errors == 0:
		bad = dim.Render(bad)
	case t.Errors*100 >= t.Requests:
		bad = red.Render(bad)
	}
	return right(short(t.Requests), 9) + "  " + cyan.Render(cell(trend(t.Hours), 24)) + " " + right(cached, 7) + right(size(float64(t.Bytes)), 8) + bad + right(short(t.Threats), 9)
}

// trend draws counts relative to the highest one.
func trend(l []int64) string {
	top := int64(1)
	for _, n := range l {
		top = max(top, n)
	}
	var b strings.Builder
	for _, n := range l {
		if n == 0 {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(bars[min(7, int(n*8/top))])
	}
	return b.String()
}

// mailCells fills the mail columns of the list.
func mailCells(m *services.Mail) string {
	if m == nil {
		return strings.Repeat(" ", 32)
	}
	bounced := "-"
	if m.Sent > 0 {
		bounced = fmt.Sprintf("%.1f%%", 100*float64(m.Bounced)/float64(m.Sent))
	}
	return right(short(m.Sent), 8) + "  " + cyan.Render(cell(trend(m.Days), 7)) + right(bounced, 9) + right(short(m.Spam), 6)
}

// short writes a count in at most 5 characters: 950, 12.3k, 4.5M.
func short(n int64) string {
	v := float64(n)
	switch {
	case n < 1000:
		return fmt.Sprint(n)
	case n < 99_950:
		return fmt.Sprintf("%.1fk", v/1e3)
	case n < 999_500:
		return fmt.Sprintf("%.0fk", v/1e3)
	case n < 99_950_000:
		return fmt.Sprintf("%.1fM", v/1e6)
	case n < 999_500_000:
		return fmt.Sprintf("%.0fM", v/1e6)
	}
	return fmt.Sprintf("%.1fB", v/1e9)
}

type factsMsg struct {
	it    services.Item
	facts []services.Fact
	err   error
}

type itemPage struct {
	it    services.Item
	facts []services.Fact
	have  bool
	err   error
	vp    viewport.Model
}

func newItem(it services.Item) *itemPage    { return &itemPage{it: it, vp: viewport.New()} }
func (p *itemPage) title() string           { return p.it.Name }
func (p *itemPage) field() *textinput.Model { return nil }
func (p *itemPage) hints() string {
	return "up/down scroll  a actions  w dashboard  r refresh  esc back"
}

func (p *itemPage) load(a *App) tea.Cmd {
	s := a.service(p.it)
	if s == nil {
		p.err = fmt.Errorf("the account %s is no longer set up", p.it.Account)
		return nil
	}
	it := p.it
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(a.ctx, time.Minute)
		defer cancel()
		f, err := s.Open(ctx, it)
		return factsMsg{it, f, err}
	}
}

func (p *itemPage) update(a *App, msg tea.Msg) tea.Cmd {
	switch m := msg.(type) {
	case openedMsg:
		return p.load(a)
	case doneMsg:
		if m.target == p.it.Name {
			return p.load(a)
		}
	case itemsMsg:
		for _, it := range a.items {
			if it.ID == p.it.ID && it.Account == p.it.Account && it.Type == p.it.Type {
				p.it = it
			}
		}
	case factsMsg:
		if m.it.ID == p.it.ID && m.it.Account == p.it.Account && m.it.Type == p.it.Type {
			p.facts, p.err, p.have = m.facts, m.err, m.err == nil
		}
	case tea.KeyPressMsg:
		if m.String() == "r" {
			return p.load(a)
		}
		if cmd := a.itemKey(m, p.it); cmd != nil {
			return cmd
		}
		var cmd tea.Cmd
		p.vp, cmd = p.vp.Update(m)
		return cmd
	}
	return nil
}

func (p *itemPage) view(_ *App, w, h int) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("\n %s %s\n %s\n\n", healthDot(p.it.Health), bold.Render(clean(p.it.Name)),
		dim.Render(clean(p.it.Kind+"  ·  "+p.it.Type+"  ·  "+p.it.Account+"  ·  "+p.it.Summary))))
	b.WriteString(factLines(append(slices.Clone(p.it.Facts), p.facts...), w))
	switch {
	case p.err != nil:
		b.WriteString("\n " + red.Render(clean(p.err.Error())) + "\n")
	case !p.have:
		b.WriteString("\n " + dim.Render("Loading...") + "\n")
	}
	p.vp.SetWidth(w)
	p.vp.SetHeight(h)
	p.vp.SetContent(b.String())
	return p.vp.View()
}

func factLines(all []services.Fact, w int) string {
	var b strings.Builder
	lw := 0
	for _, f := range all {
		lw = max(lw, min(28, ansi.StringWidth(clean(f.Label))))
	}
	for _, f := range all {
		v := strings.Split(ansi.Wrap(cleanBlock(f.Value), max(20, w-lw-5), ""), "\n")
		b.WriteString(" " + dim.Render(cell(clean(f.Label), lw)) + "  " + strings.Join(v, "\n"+strings.Repeat(" ", lw+3)) + "\n")
	}
	return b.String()
}
