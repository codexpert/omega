package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/codexpert/omega/internal/github"
	"github.com/codexpert/omega/internal/infra"
	"github.com/codexpert/omega/internal/services"
)

// load is the average of all reachable servers at one moment.
type load struct {
	At       time.Time
	CPU, Mem float64
}

const loadSpan = time.Hour

// sampleLoad adds to the last hour's history once a minute. The history is
// saved, so the graph is still there after a restart.
func (a *App) sampleLoad(now time.Time) {
	if n := len(a.load); n > 0 && now.Sub(a.load[n-1].At) < time.Minute {
		return
	}
	var l load
	up, all := 0, 0
	for _, s := range a.servers {
		if s.Status == infra.Stopped {
			continue
		}
		all++
		if h := a.health[s.ID]; h != nil && h.have && h.err == nil {
			up++
			l.CPU += h.m.CPUPercent
			l.Mem += memPercent(h.m.MemUsedKB, h.m.MemTotalKB)
		}
	}
	if up == 0 || up*2 < all { // most have not answered yet
		return
	}
	l.At, l.CPU, l.Mem = now, l.CPU/float64(up), l.Mem/float64(up)
	a.load = append(a.load, l)
	a.load = slices.DeleteFunc(a.load, func(l load) bool { return now.Sub(l.At) > loadSpan || l.At.After(now) })
	_ = a.b.Store.Save("load", a.load)
}

// graph draws values as bars, rows high and exactly w wide. Negative values
// are gaps. paint picks a colour from the value.
func graph(v []float64, w, rows int, paint func(float64) lipgloss.Style) []string {
	out := make([]string, rows)
	if len(v) == 0 || w < 1 {
		for i := range out {
			out[i] = strings.Repeat(" ", max(0, w))
		}
		return out
	}
	top := slices.Max(v)
	if top <= 0 {
		top = 1
	}
	// Few values get wide bars with a gap; many are stretched to fill the width.
	step := w / len(v)
	for r := range rows {
		var b strings.Builder
		for x := range w {
			i := x * len(v) / w
			if step >= 3 {
				if i = x / step; i >= len(v) || x%step == step-1 {
					b.WriteByte(' ')
					continue
				}
			}
			n := v[i]
			fill := int(n/top*float64(rows*8) + 0.5)
			if n > 0 {
				fill = max(1, fill)
			}
			if fill -= (rows - 1 - r) * 8; fill <= 0 {
				b.WriteByte(' ')
				continue
			}
			b.WriteString(paint(n).Render(string(bars[min(8, fill)-1])))
		}
		out[r] = b.String()
	}
	return out
}

func always(s lipgloss.Style) func(float64) lipgloss.Style {
	return func(float64) lipgloss.Style { return s }
}

func floats(l []int64) []float64 {
	out := make([]float64, len(l))
	for i, n := range l {
		out[i] = float64(n)
	}
	return out
}

// sides puts one text on the left and one on the right.
func sides(l, r string, w int) string {
	gap := w - ansi.StringWidth(l) - ansi.StringWidth(r)
	if gap < 1 {
		return cell(l, w)
	}
	return l + strings.Repeat(" ", gap) + r
}

// panel draws a titled frame, w wide, around lines.
func panel(title, note string, lines []string, w int) []string {
	head := " " + bold.Render(title) + " "
	if note != "" {
		head += dim.Render(note + " ")
	}
	head = ansi.Truncate(head, w-4, "")
	out := []string{dim.Render("╭─") + head + dim.Render(strings.Repeat("─", w-3-ansi.StringWidth(head))+"╮")}
	for _, l := range lines {
		out = append(out, dim.Render("│")+" "+cell(l, w-4)+" "+dim.Render("│"))
	}
	return append(out, dim.Render("╰"+strings.Repeat("─", w-2)+"╯"))
}

const (
	graphRows  = 4
	panelLines = graphRows + 4 // what every panel holds, inside its frame
)

// block is a panel's usual content: headline, graph, its ends and a last line.
// strip is a one-line graph below the main one, such as failures.
func block(headline string, g []string, strip, ends, last string) []string {
	out := append([]string{headline}, g...)
	return append(out, strip, dim.Render(ends), last)
}

func (a *App) serverPanel(w int) []string {
	in := w - 4
	n := a.count()
	if len(a.servers) == 0 {
		msg := []string{"None yet. Quit and run:", "", cyan.Render("omega auth add hetzner <name>")}
		if a.serversLoading {
			msg = []string{"Looking for servers..."}
		}
		return panel("Servers", "", pad(msg), w)
	}
	head := green.Render(fmt.Sprintf("%d up", n.up))
	for _, x := range []struct {
		n     int
		label string
		style lipgloss.Style
	}{{n.down, "not reachable", red}, {n.off, "off", yellow}, {n.wait, "checking", dim}} {
		if x.n > 0 {
			head += "  " + x.style.Render(fmt.Sprintf("%d %s", x.n, x.label))
		}
	}
	// One value per column, so that a closed Omega shows as a gap.
	now, sum, hits := time.Now(), make([]float64, in), make([]float64, in)
	for _, l := range a.load {
		if i := in - 1 - int(now.Sub(l.At)*time.Duration(in)/loadSpan); i >= 0 && i < in {
			sum[i] += l.CPU
			hits[i]++
		}
	}
	last := -1.0
	for i := range sum {
		switch {
		case hits[i] > 0:
			sum[i] /= hits[i]
			last = sum[i]
		case i > 0 && i < in-1 && hits[i-1] > 0 && last >= 0:
			sum[i] = last // between two samples a minute apart
		default:
			sum[i] = -1
		}
	}
	status := dim.Render("measuring...")
	mem := ""
	if k := len(a.load); k > 0 {
		c := a.load[k-1]
		status = "CPU " + whole(c.CPU, 70, 90)
		mem = "memory " + whole(c.Mem, 80, 90) + dim.Render(" on average")
	}
	return panel("Servers", "average CPU", block(sides(head, status, in), graph(sum, in, graphRows, func(p float64) lipgloss.Style { return level(p, 70, 90) }),
		"", sides("1h ago", "now", in), mem), w)
}

func whole(p, warn, bad float64) string { return level(p, warn, bad).Render(fmt.Sprintf("%.0f%%", p)) }

func pad(l []string) []string {
	for len(l) < panelLines {
		l = append(l, "")
	}
	return l[:panelLines]
}

func (a *App) trafficPanel(w int) []string {
	in := w - 4
	var t services.Traffic
	hours, bad := make([]int64, 24), make([]int64, 24)
	sites := 0
	for _, it := range a.items {
		x := it.Traffic
		if x == nil {
			continue
		}
		sites++
		t.Requests += x.Requests
		t.Cached += x.Cached
		t.Errors += x.Errors
		for i := range min(24, len(x.Hours)) {
			hours[i] += x.Hours[i]
		}
		for i := range min(24, len(x.Bad)) {
			bad[i] += x.Bad[i]
		}
	}
	if sites == 0 {
		return panel("Web traffic", "", pad([]string{"No domains yet. Quit and run:", "", cyan.Render("omega auth add cloudflare <name>")}), w)
	}
	share := func(n int64) float64 { return 100 * float64(n) / float64(max(1, t.Requests)) }
	failed := dim.Render("no failures")
	if t.Errors > 0 {
		st := yellow
		if t.Errors*100 >= t.Requests {
			st = red
		}
		failed = st.Render(fmt.Sprintf("%s failed (%.1f%%)", short(t.Errors), share(t.Errors)))
	}
	return panel("Web traffic", plural(sites, "domain"), block(sides(bold.Render(short(t.Requests))+" requests", fmt.Sprintf("%.0f%% cached", share(t.Cached)), in),
		graph(floats(hours), in, graphRows, always(cyan)), graph(floats(bad), in, 1, always(red))[0],
		sides("24h ago", "now", in), failed), w)
}

func (a *App) mailPanel(w int) []string {
	in := w - 4
	var m services.Mail
	days := make([]int64, 7)
	servers := 0
	for _, it := range a.items {
		if it.Mail == nil {
			continue
		}
		servers++
		m.Sent += it.Mail.Sent
		m.Bounced += it.Mail.Bounced
		m.Spam += it.Mail.Spam
		for i := range min(7, len(it.Mail.Days)) {
			days[i] += it.Mail.Days[i]
		}
	}
	if servers == 0 {
		return panel("Email", "", pad([]string{"No mail servers yet. Quit and run:", "", cyan.Render("omega auth add postmark <name>")}), w)
	}
	rate := 100 * float64(m.Bounced) / float64(max(1, m.Sent))
	return panel("Email", plural(servers, "server"), block(sides(bold.Render(short(m.Sent))+" sent", level(rate, 5, 10).Render(fmt.Sprintf("%.1f%% bounced", rate)), in),
		graph(floats(days), in, graphRows, always(cyan)), "", sides("7 days ago", "today", in), plural(int(m.Spam), "spam report")), w)
}

func (a *App) githubPanel(w int) []string {
	in := w - 4
	switch {
	case a.b.GitHub == nil:
		return panel("GitHub", "", pad([]string{"Not set up. Run " + cyan.Render("gh auth login"), "and list your organizations in the", "file shown by " + cyan.Render("omega config")}), w)
	case a.ghAt.IsZero() && a.prs.Total == 0:
		return panel("GitHub", "", pad([]string{"Loading..."}), w)
	}
	span := min(30, in/3) // days, each a bar two wide and a gap
	days := make([]int64, span)
	y, mo, d := time.Now().Date()
	tomorrow := time.Date(y, mo, d+1, 0, 0, 0, 0, time.Local)
	opened := int64(0)
	for _, l := range [][]github.Item{a.prs.Items, a.issues.Items} {
		for _, it := range l {
			if i := span - 1 - int(tomorrow.Sub(it.Created)/(24*time.Hour)); i >= 0 && i < span {
				days[i]++
				opened++
			}
		}
	}
	bad, mine := 0, 0
	for _, p := range a.prs.Items {
		bad += btoi(failing(p))
		mine += btoi(a.viewer != "" && slices.Contains(p.Reviewers, a.viewer))
	}
	last := dim.Render("all checks pass")
	if bad > 0 {
		last = red.Render(fmt.Sprintf("%d failing", bad))
	}
	if mine > 0 {
		last += yellow.Render(fmt.Sprintf("  %d to review", mine))
	}
	return panel("GitHub", "updated "+ago(a.ghAt)+" ago", block(sides(fmt.Sprintf("%s PRs  %s issues", bold.Render(fmt.Sprint(a.prs.Total)), bold.Render(fmt.Sprint(a.issues.Total))), fmt.Sprintf("%d new", opened), in),
		graph(floats(days), in, graphRows, always(cyan)), "", sides(fmt.Sprintf("%d days, still open", span), "today", in), last), w)
}

// dashboard lays the panels out for the window, or returns nil when they would
// leave too little room for the list below.
func (a *App) dashboard(w, h int) []string {
	cols := 0
	for _, c := range []int{4, 2} {
		if w/c >= 36 && panelRows(4/c)+8 <= h {
			cols = c
			break
		}
	}
	if cols == 0 {
		return nil
	}
	pw := w / cols
	all := [][]string{a.serverPanel(pw), a.trafficPanel(pw), a.mailPanel(pw), a.githubPanel(pw)}
	var out []string
	for group := range slices.Chunk(all, cols) {
		for i := range group[0] {
			var b strings.Builder
			for _, p := range group {
				b.WriteString(p[i])
			}
			out = append(out, b.String())
		}
	}
	return out
}

func panelRows(rows int) int { return rows * (panelLines + 2) }

// busiest lists the servers closest to a limit, for the side of a wide screen.
func (a *App) busiest(w, h int) []string {
	type row struct {
		s              infra.Server
		cpu, mem, disk float64
		hist           []float64
	}
	var l []row
	for _, s := range a.servers {
		if x := a.health[s.ID]; s.Status != infra.Stopped && x != nil && x.have && x.err == nil {
			l = append(l, row{s, x.m.CPUPercent, memPercent(x.m.MemUsedKB, x.m.MemTotalKB), rootDisk(x), x.cpu})
		}
	}
	if len(l) == 0 || h < 3 {
		return nil
	}
	slices.SortStableFunc(l, func(x, y row) int {
		return cmp.Or(cmp.Compare(max(y.cpu, y.mem, y.disk), max(x.cpu, x.mem, x.disk)), cmp.Compare(x.s.Name, y.s.Name))
	})
	name := w - 31
	out := []string{accent.Render(cell("Busiest servers", name+1)) + dim.Render(cell("CPU", 14)+" "+right("MEM", 5)+"  "+right("DISK", 5))}
	for _, r := range l[:min(len(l), h-1)] {
		out = append(out, cell(clean(r.s.Name), name)+" "+spark(r.hist, 8)+" "+percent(r.cpu, 70, 90)+"  "+right(percent(r.mem, 80, 90), 5)+"  "+right(percent(r.disk, 80, 90), 5))
	}
	return out
}
