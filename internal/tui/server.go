package tui

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/codexpert/omega/internal/infra"
	"github.com/codexpert/omega/internal/inspect"
)

type detailsMsg struct {
	id  string
	d   inspect.Details
	err error
}

var panes = []string{"Services", "Containers", "Processes"}

// serverPage is one server: its health on top, and three lists below.
type serverPage struct {
	id, name string
	pane     int
	lists    [3]list
	d        inspect.Details
	have     bool
	busy     bool
	err      error
	at       time.Time
}

func newServer(id, name string) *serverPage {
	return &serverPage{id: id, name: name, lists: [3]list{newList(), newList(), newList()}}
}

func (p *serverPage) title() string           { return p.name }
func (p *serverPage) field() *textinput.Model { return p.lists[p.pane].field() }
func (p *serverPage) hints() string {
	return "tab switch  enter actions  l logs  L all logs  s ssh  p power  ! run  r refresh  esc back"
}

func (p *serverPage) esc() bool {
	if l := &p.lists[p.pane]; l.input.Value() != "" {
		l.clear()
		return true
	}
	return false
}

func (p *serverPage) load(a *App) tea.Cmd {
	s, ok := a.server(p.id)
	if !ok || p.busy {
		return nil
	}
	if h := a.healthOf(p.id); h.paused {
		p.err = h.err // another refused login could get us banned
		return nil
	}
	p.busy = true
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
		defer cancel()
		d, err := a.b.Details(ctx, s.SSH)
		return detailsMsg{p.id, d, err}
	}
}

func (p *serverPage) services() (out []inspect.Service) {
	for _, s := range p.d.Services {
		if p.lists[0].match(s.Unit + " " + s.Active + " " + s.Sub + " " + s.Description) {
			out = append(out, s)
		}
	}
	return
}

func (p *serverPage) containers() (out []inspect.Container) {
	for _, c := range p.d.Containers {
		if p.lists[1].match(c.Name + " " + c.Image + " " + c.State + " " + c.Status) {
			out = append(out, c)
		}
	}
	return
}

func (p *serverPage) processes() (out []inspect.Process) {
	for _, c := range p.d.Processes {
		if p.lists[2].match(fmt.Sprintf("%d %s %s", c.PID, c.User, c.Command)) {
			out = append(out, c)
		}
	}
	return
}

// rows is the length of the open list and the identity of each row.
func (p *serverPage) rows() (int, func(int) string) {
	switch p.pane {
	case 0:
		v := p.services()
		return len(v), func(i int) string { return v[i].Unit }
	case 1:
		v := p.containers()
		return len(v), func(i int) string { return v[i].Engine + v[i].ID }
	}
	v := p.processes()
	return len(v), func(i int) string { return fmt.Sprint(v[i].PID) }
}

func (p *serverPage) update(a *App, msg tea.Msg) tea.Cmd {
	switch m := msg.(type) {
	case openedMsg:
		return p.load(a)
	case tickMsg:
		if !p.at.IsZero() && time.Since(p.at) > 20*time.Second && !a.healthOf(p.id).paused {
			return p.load(a)
		}
		return nil
	case shellMsg:
		return p.load(a)
	case doneMsg:
		if m.target == p.name || strings.HasPrefix(m.target, p.name+"/") {
			return p.load(a)
		}
		return nil
	case detailsMsg:
		if m.id != p.id {
			return nil
		}
		p.busy, p.err, p.at = false, m.err, time.Now()
		if m.err == nil {
			p.d, p.have = m.d, true
		}
		return nil
	case tea.KeyPressMsg:
		return p.key(a, m)
	}
	return nil
}

func (p *serverPage) key(a *App, k tea.KeyPressMsg) tea.Cmd {
	s, ok := a.server(p.id)
	if !ok {
		return nil
	}
	n, id := p.rows()
	if used, cmd := p.lists[p.pane].key(k, n, a.h-16, id); used {
		return cmd
	}
	switch k.String() {
	case "tab", "right":
		p.pane = (p.pane + 1) % 3
		return nil
	case "shift+tab", "left":
		p.pane = (p.pane + 2) % 3
		return nil
	case "r":
		p.err = nil
		a.wake(p.id)
		return tea.Batch(p.load(a), a.poll(time.Now()))
	case "!":
		return a.askCommand([]infra.Server{s})
	case "enter", "a":
		if n > 0 {
			return p.actions(a, s)
		}
		return nil
	case "l":
		if src, ok := p.rowLog(); ok {
			return push(newLog(s, src))
		}
	}
	return a.serverKey(k, s)
}

func (p *serverPage) rowLog() (inspect.LogSource, bool) {
	cur := p.lists[p.pane].cur
	switch p.pane {
	case 0:
		if l := p.services(); cur < len(l) {
			return inspect.LogSource{Label: l[cur].Unit, Kind: "unit", Name: l[cur].Unit}, true
		}
	case 1:
		if l := p.containers(); cur < len(l) {
			return inspect.LogSource{Label: l[cur].Name, Kind: "container", Name: l[cur].Name, Engine: l[cur].Engine, Sudo: l[cur].Sudo}, true
		}
	}
	return inspect.LogSource{}, false
}

func (p *serverPage) actions(a *App, s infra.Server) tea.Cmd {
	src, ok := p.rowLog()
	if !ok {
		return nil
	}
	m := &menu{title: clean(src.Label), choices: []choice{{"logs", false, func() tea.Cmd { return push(newLog(s, src)) }}}}
	add := func(verb, effect string, danger bool, run func(context.Context) (string, error)) {
		if a.b.Config.ReadOnly {
			return
		}
		do := a.perform(s.Name+"/"+src.Name, verb, "", 2*time.Minute, run)
		m.choices = append(m.choices, choice{verb, danger, func() tea.Cmd {
			return show(newConfirm(verb+" "+clean(src.Name)+"?", effect+"\n\n"+where(s), "", do))
		}})
	}
	cur := p.lists[p.pane].cur
	if p.pane == 0 {
		u := p.services()[cur]
		svc := func(verb, effect string, danger bool) {
			add(verb, effect, danger, func(ctx context.Context) (string, error) { return a.b.ServiceAction(ctx, s.SSH, u.Unit, verb) })
		}
		// Losing SSH would lock the user out of the server.
		ssh := u.Unit == "ssh.service" || u.Unit == "sshd.service"
		if u.Active == "active" || u.Active == "activating" {
			svc("restart", "The service is briefly unavailable.", true)
			svc("reload", "Re-reads its configuration without stopping, if the service supports it.", false)
			if !ssh {
				svc("stop", "The service stays down until it is started again.", true)
			}
		} else {
			svc("start", "Starts the service.", false)
		}
		svc("enable", "Starts automatically at boot.", false)
		if !ssh {
			svc("disable", "No longer starts at boot. It keeps running for now.", true)
		}
	} else {
		c := p.containers()[cur]
		ctr := func(verb, effect string, danger bool) {
			add(verb, effect, danger, func(ctx context.Context) (string, error) { return a.b.ContainerAction(ctx, s.SSH, c, verb) })
		}
		if c.State == "running" || c.State == "restarting" {
			ctr("restart", "The container is briefly unavailable.", true)
			ctr("stop", "The container stays down until it is started again.", true)
		} else {
			ctr("start", "Starts the container.", false)
		}
	}
	return show(m)
}

func (p *serverPage) view(a *App, w, h int) string {
	s, ok := a.server(p.id)
	if !ok {
		return "\n This server is no longer listed."
	}
	status := string(s.Status)
	if s.Status == infra.Unknown {
		status = "" // no provider API to ask
	}
	facts := []string{status, cmp.Or(s.Account, s.Kind), s.Region, s.Size, s.IP, s.SSH.String()}
	var line []string
	for _, f := range facts {
		if f != "" {
			line = append(line, clean(f))
		}
	}
	out := []string{" " + dim.Render(strings.Join(line, "  ·  "))}
	hl := a.health[p.id]
	switch {
	case s.Status == infra.Stopped:
		out = append(out, " "+yellow.Render("Powered off. Press p to power it on."))
	case hl != nil && hl.err != nil:
		out = append(out, " "+red.Render(clean(hl.err.Error()))+dim.Render("   s log in   r try again"))
	case hl == nil || !hl.have:
		out = append(out, " "+dim.Render("Checking..."))
	default:
		m, bw := hl.m, min(30, w/4)
		memp := memPercent(m.MemUsedKB, m.MemTotalKB)
		out = append(out,
			" "+dim.Render(clean(fmt.Sprintf("%s  ·  %s  ·  up %s", m.OS, m.Kernel, span(m.Uptime)))), "",
			fmt.Sprintf(" CPU   %s %s  %s  load %.2f %.2f %.2f on %s", meter(m.CPUPercent, bw, 70, 90), percent(m.CPUPercent, 70, 90),
				spark(hl.cpu, min(40, max(8, w-bw-52))), m.Load[0], m.Load[1], m.Load[2], plural(m.CPUs, "core")),
			fmt.Sprintf(" MEM   %s %s  %s of %s", meter(memp, bw, 80, 90), percent(memp, 80, 90), size(float64(m.MemUsedKB)*1024), size(float64(m.MemTotalKB)*1024)))
		if m.SwapTotalKB > 0 {
			sp := memPercent(m.SwapUsedKB, m.SwapTotalKB)
			out[len(out)-1] += fmt.Sprintf("   swap %s of %s", percent(sp, 50, 80), size(float64(m.SwapTotalKB)*1024))
		}
		for i, d := range m.Disks {
			if i == 3 {
				out = append(out, dim.Render(fmt.Sprintf("       and %s more", plural(len(m.Disks)-3, "disk"))))
				break
			}
			out = append(out, fmt.Sprintf(" DISK  %s %s  %s of %s  %s", meter(d.UsedPercent, bw, 80, 90), percent(d.UsedPercent, 80, 90),
				size(float64(d.UsedKB)*1024), size(float64(d.TotalKB)*1024), clean(d.Mount)))
		}
		out = append(out, fmt.Sprintf(" NET   in %s/s  out %s/s", size(m.RxBytesPerSec), size(m.TxBytesPerSec)))
		if len(m.FailedUnits) > 0 {
			out = append(out, " "+red.Render("Failed: "+clean(strings.Join(m.FailedUnits, ", "))))
		}
		if m.RebootRequired {
			out = append(out, " "+yellow.Render("A reboot is needed to finish updates."))
		}
	}
	counts := []int{len(p.d.Services), len(p.d.Containers), len(p.d.Processes)}
	tabs := " "
	for i, n := range panes {
		l := fmt.Sprintf(" %s %d ", n, counts[i])
		if i == p.pane {
			l = invert.Render(l)
		}
		tabs += l + " "
	}
	out = append(out, "", tabs+p.lists[p.pane].filterLine())
	if p.err != nil {
		note := ""
		if p.have {
			note = dim.Render("   showing the list from before this")
		}
		out = append(out, " "+red.Render(clean(p.err.Error()))+note)
	}
	if !p.have {
		if p.err != nil {
			return strings.Join(out, "\n")
		}
		return strings.Join(append(out, dim.Render(" Loading...")), "\n")
	}
	return strings.Join(append(out, p.table(w, h-len(out))...), "\n")
}

func (p *serverPage) table(w, h int) []string {
	l := &p.lists[p.pane]
	var out []string
	render := func(n int, head, empty string, f func(int) string) []string {
		if n == 0 {
			if l.input.Value() != "" {
				empty = "Nothing matches the filter."
			}
			return []string{dim.Render(" " + empty)}
		}
		out = append(out, dim.Render(cell(head, w)))
		_, id := p.rows()
		from, to := l.window(n, h-1, id)
		for i := from; i < to; i++ {
			out = append(out, row(w, i == l.cur, f(i)))
		}
		return out
	}
	switch p.pane {
	case 0:
		v := p.services()
		empty := "No services."
		if !p.d.Systemd {
			empty = "This server does not use systemd."
		}
		return render(len(v), "   "+cell("SERVICE", 38)+" "+cell("STATE", 18)+" DESCRIPTION", empty, func(i int) string {
			s := v[i]
			st, dot := dim, "○"
			switch s.Active {
			case "active":
				st, dot = green, "●"
			case "failed":
				st, dot = red, "●"
			case "activating", "deactivating", "reloading":
				st, dot = yellow, "●"
			}
			return " " + st.Render(dot) + " " + cell(clean(strings.TrimSuffix(s.Unit, ".service")), 38) + " " +
				cell(st.Render(clean(s.Active+" "+s.Sub)), 18) + " " + dim.Render(clean(s.Description))
		})
	case 1:
		v := p.containers()
		return render(len(v), "   "+cell("CONTAINER", 32)+" "+cell("STATUS", 28)+" IMAGE", "No Docker or Podman containers that this user can see.", func(i int) string {
			c := v[i]
			st := dim
			switch {
			case strings.Contains(c.Status, "unhealthy"), c.State == "restarting", c.State == "dead":
				st = red
			case c.State == "running":
				st = green
			case c.State == "paused":
				st = yellow
			}
			return " " + st.Render("●") + " " + cell(clean(c.Name), 32) + " " + cell(clean(c.Status), 28) + " " + dim.Render(clean(c.Image))
		})
	}
	v := p.processes()
	return render(len(v), " "+right("PID", 8)+" "+cell("USER", 12)+right("CPU%", 6)+right("MEM%", 7)+"  COMMAND", "No processes.", func(i int) string {
		c := v[i]
		return " " + right(fmt.Sprint(c.PID), 8) + " " + cell(clean(c.User), 12) + right(fmt.Sprintf("%.1f", c.CPU), 6) + right(fmt.Sprintf("%.1f", c.Mem), 7) + "  " + clean(c.Command)
	})
}
