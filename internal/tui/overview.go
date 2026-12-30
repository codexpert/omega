package tui

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/codexpert/omega/internal/github"
	"github.com/codexpert/omega/internal/infra"
	"github.com/codexpert/omega/internal/services"
)

// alert is one thing that needs attention. Severity: 2 bad, 1 warning, 0 note.
type alert struct {
	sev         int
	where, text string
	open        func() tea.Cmd
}

func (a *App) alerts() []alert {
	var out []alert
	add := func(sev int, where, text string, open func() tea.Cmd) {
		out = append(out, alert{sev, clean(where), clean(text), open})
	}
	if a.update {
		add(0, "omega", "a new version is available: quit and run  omega update", nil)
	}
	for _, w := range a.b.Warnings {
		add(1, "setup", w, nil)
	}
	for _, e := range a.serverErrs {
		add(2, "servers", e, nil)
	}
	if a.ghErr != "" {
		add(2, "github", a.ghErr, nil)
	}
	for _, e := range a.itemErrs {
		add(2, "services", e, nil)
	}
	for _, s := range a.servers {
		open := func() tea.Cmd { return push(newServer(s.ID, s.Name)) }
		if s.Status == infra.Stopped {
			add(1, s.Name, "powered off", open)
			continue
		}
		h := a.health[s.ID]
		if h == nil {
			continue
		}
		if h.err != nil {
			sev := 2
			if h.paused {
				sev = 1
			}
			add(sev, s.Name, h.err.Error(), open)
			continue
		}
		if !h.have {
			continue
		}
		for _, d := range h.m.Disks {
			if d.UsedPercent >= 80 {
				add(1+btoi(d.UsedPercent >= 90), s.Name, fmt.Sprintf("disk %s is %.0f%% full", d.Mount, d.UsedPercent), open)
			}
		}
		if p := memPercent(h.m.MemUsedKB, h.m.MemTotalKB); p >= 90 {
			add(1+btoi(p >= 96), s.Name, fmt.Sprintf("memory is %.0f%% used", p), open)
		}
		if n := len(h.cpu); n >= 4 && avg(h.cpu[n-4:]) >= 90 {
			add(1, s.Name, fmt.Sprintf("CPU has averaged %.0f%% over the last 4 checks", avg(h.cpu[n-4:])), open)
		}
		if h.m.StealPercent >= 15 {
			add(1, s.Name, fmt.Sprintf("%.0f%% of CPU time is lost to the host (steal)", h.m.StealPercent), open)
		}
		if n := len(h.m.FailedUnits); n > 0 {
			add(2, s.Name, plural(n, "failed service")+": "+strings.Join(h.m.FailedUnits, ", "), open)
		}
		if h.m.RebootRequired {
			add(0, s.Name, "reboot needed to finish updates", open)
		}
	}
	for _, p := range a.prs.Items {
		open := func() tea.Cmd { return push(newIssue(p)) }
		ref := fmt.Sprintf("%s#%d", shortRepo(p.Repo), p.Number)
		switch {
		case a.viewer == "":
		case p.Author == a.viewer && failing(p):
			add(2, ref, "your PR is failing checks: "+p.Title, open)
		case p.Author == a.viewer && p.Review == "CHANGES_REQUESTED":
			add(1, ref, "changes requested on your PR: "+p.Title, open)
		case p.Author == a.viewer && p.Review == "APPROVED" && !p.Draft:
			add(0, ref, "approved, ready to merge: "+p.Title, open)
		case slices.Contains(p.Reviewers, a.viewer):
			add(1, ref, "review requested: "+p.Title, open)
		}
	}
	many := crowds(a.items)
	worst := map[crowd]int{}
	for _, it := range a.items {
		if c := crowdOf(it); many[c] > 0 {
			worst[c] = max(worst[c], btoi(it.Health != services.OK)+btoi(it.Health == services.Bad))
			continue
		}
		if it.Health != services.OK {
			add(1+btoi(it.Health == services.Bad), it.Name, it.Type+": "+it.Summary, func() tea.Cmd { return a.openItem(it) })
		}
	}
	for c, n := range many {
		add(worst[c], c.account, plural(n, c.typ)+" with a problem", func() tea.Cmd { return a.openCrowd(c) })
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].sev > out[j].sev })
	return out
}

func failing(p github.Item) bool { return p.Checks == "FAILURE" || p.Checks == "ERROR" }

func shortRepo(r string) string { return r[strings.LastIndex(r, "/")+1:] }

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func avg(v []float64) float64 {
	t := 0.0
	for _, x := range v {
		t += x
	}
	return t / float64(max(1, len(v)))
}

func memPercent(used, total uint64) float64 {
	if total == 0 {
		return 0
	}
	return float64(used) / float64(total) * 100
}

func alertID(rows []alert) func(int) string {
	return func(i int) string { return rows[i].where + " " + rows[i].text }
}

type overview struct{ l list }

func newOverview() *overview                { return &overview{l: newList()} }
func (o *overview) title() string           { return "Overview" }
func (o *overview) field() *textinput.Model { return o.l.field() }
func (o *overview) hints() string           { return "enter open  / filter  r refresh  q quit" }

func (o *overview) rows(a *App) []alert {
	return slices.DeleteFunc(a.alerts(), func(x alert) bool { return !o.l.match(x.where + " " + x.text) })
}

func (o *overview) update(a *App, msg tea.Msg) tea.Cmd {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	rows := o.rows(a)
	if used, cmd := o.l.key(k, len(rows), a.h-10, alertID(rows)); used {
		return cmd
	}
	if k.String() == "enter" && len(rows) > 0 {
		if r := rows[o.l.cur]; r.open != nil {
			return r.open()
		}
	}
	return nil
}

// tally counts the servers by state.
type tally struct{ up, down, off, wait int }

func (a *App) count() (n tally) {
	for _, s := range a.servers {
		switch hl := a.health[s.ID]; {
		case s.Status == infra.Stopped:
			n.off++
		case hl == nil || (hl.err == nil && !hl.have):
			n.wait++
		case hl.err != nil:
			n.down++
		default:
			n.up++
		}
	}
	return
}

func (o *overview) view(a *App, w, h int) string {
	out := a.dashboard(w, h)
	if out == nil {
		out = a.brief(w)
	}
	room := h - len(out)
	list, side := w, []string(nil)
	if w >= 130 {
		sw := min(62, w*2/5)
		if side = a.busiest(sw, room); side != nil {
			list = w - sw - 2
		}
	}
	rows := o.rows(a)
	left := []string{" " + accent.Render("Needs attention") + dim.Render(fmt.Sprintf("  %d", len(rows))) + "  " + o.l.filterLine()}
	if len(rows) == 0 {
		msg := "Nothing right now."
		if a.count().wait > 0 || a.serversLoading {
			msg = "Nothing so far, still checking servers."
		}
		left = append(left, " "+green.Render(msg))
	}
	from, to := o.l.window(len(rows), room-len(left), alertID(rows))
	for i := from; i < to; i++ {
		r := rows[i]
		mark := []string{cyan.Render("·"), yellow.Render("▲"), red.Render("●")}[r.sev]
		left = append(left, row(list, i == o.l.cur, " "+mark+" "+bold.Render(cell(r.where, 24))+" "+r.text))
	}
	for i := range max(len(left), len(side)) {
		l, r := "", ""
		if i < len(left) {
			l = left[i]
		}
		if i < len(side) {
			r = "  " + side[i]
		}
		if side != nil {
			l = cell(l, list)
		}
		out = append(out, l+r)
	}
	return strings.Join(out, "\n")
}

// brief is the dashboard in words, for a small window.
func (a *App) brief(w int) []string {
	n := a.count()
	line := " " + bold.Render("Servers  ") + green.Render(fmt.Sprintf("%d reachable", n.up))
	if n.down > 0 {
		line += "  " + red.Render(fmt.Sprintf("%d not reachable", n.down))
	}
	if n.off > 0 {
		line += "  " + yellow.Render(fmt.Sprintf("%d off", n.off))
	}
	if n.wait > 0 {
		line += "  " + dim.Render(fmt.Sprintf("%d checking", n.wait))
	}
	if len(a.servers) == 0 && !a.serversLoading {
		line = " " + bold.Render("Servers  ") + dim.Render("none yet: run  omega auth add hetzner <name>")
	}
	bad := 0
	for _, p := range a.prs.Items {
		bad += btoi(failing(p))
	}
	gh := " " + bold.Render("GitHub   ") + fmt.Sprintf("%d open PRs", a.prs.Total)
	if bad > 0 {
		gh += "  " + red.Render(fmt.Sprintf("%d failing checks", bad))
	}
	gh += fmt.Sprintf("  %d open issues", a.issues.Total) + dim.Render("  updated "+ago(a.ghAt)+" ago")
	if a.ghAt.IsZero() || a.ghLoading && a.prs.Total == 0 {
		gh = " " + bold.Render("GitHub   ") + dim.Render("loading...")
	}
	if a.b.GitHub == nil {
		gh = " " + bold.Render("GitHub   ") + dim.Render("not set up: run  gh auth login  and list your organizations in the file shown by  omega config")
	}
	sv := " " + bold.Render("Services ") + plural(len(a.items), "item")
	var requests, failed, mails int64
	for _, it := range a.items {
		if it.Mail != nil {
			mails += it.Mail.Sent
		}
		if t := it.Traffic; t != nil {
			requests += t.Requests
			failed += t.Errors
		}
	}
	if requests > 0 {
		sv += fmt.Sprintf("  %s requests in 24h  %s failed (5xx)", short(requests), short(failed))
	}
	if mails > 0 {
		sv += fmt.Sprintf("  %s emails in 7 days", short(mails))
	}
	if len(a.b.Services) == 0 {
		sv = " " + bold.Render("Services ") + dim.Render("none yet: run  omega auth add cloudflare <name>")
	}
	return []string{"", cell(line, w), cell(gh, w), cell(sv, w), ""}
}
