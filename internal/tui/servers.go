package tui

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/codexpert/omega/internal/infra"
)

var sorts = []string{"name", "cpu", "memory", "disk"}

type serverList struct {
	l      list
	marked map[string]bool
	sort   int
}

func newServers() *serverList                 { return &serverList{l: newList(), marked: map[string]bool{}} }
func (v *serverList) title() string           { return "Servers" }
func (v *serverList) field() *textinput.Model { return v.l.field() }
func (v *serverList) hints() string {
	return "enter open  s ssh  l logs  p power  ! run  space mark  o sort: " + sorts[v.sort] + "  / filter"
}

func serverID(rows []infra.Server) func(int) string {
	return func(i int) string { return rows[i].ID }
}

func rootDisk(h *health) float64 {
	worst := 0.0
	for _, d := range h.m.Disks {
		worst = max(worst, d.UsedPercent)
	}
	return worst
}

func (v *serverList) rows(a *App) []infra.Server {
	var out []infra.Server
	for _, s := range a.servers {
		if v.l.match(strings.Join([]string{s.Name, s.Account, s.Kind, s.IP, s.Region, s.Size, string(s.Status), strings.Join(s.Tags, " ")}, " ")) {
			out = append(out, s)
		}
	}
	val := func(s infra.Server) float64 {
		h := a.health[s.ID]
		if h == nil || !h.have || h.err != nil {
			return -1
		}
		switch sorts[v.sort] {
		case "cpu":
			return h.m.CPUPercent
		case "memory":
			return memPercent(h.m.MemUsedKB, h.m.MemTotalKB)
		case "disk":
			return rootDisk(h)
		}
		return 0
	}
	slices.SortStableFunc(out, func(x, y infra.Server) int {
		if v.sort > 0 {
			if c := cmp.Compare(val(y), val(x)); c != 0 {
				return c
			}
		}
		return cmp.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name))
	})
	return out
}

func (v *serverList) update(a *App, msg tea.Msg) tea.Cmd {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	rows := v.rows(a)
	if used, cmd := v.l.key(k, len(rows), a.h-6, serverID(rows)); used {
		return cmd
	}
	if k.String() == "esc" {
		clear(v.marked)
		return nil
	}
	if k.String() == "o" {
		v.sort = (v.sort + 1) % len(sorts)
		return nil
	}
	if len(rows) == 0 {
		return nil
	}
	s := rows[v.l.cur]
	switch k.String() {
	case "enter":
		return push(newServer(s.ID, s.Name))
	case "space":
		if v.marked[s.ID] {
			delete(v.marked, s.ID)
		} else {
			v.marked[s.ID] = true
		}
		v.l.to(min(v.l.cur+1, len(rows)-1))
		return nil
	case "!":
		var to []infra.Server
		for _, x := range a.servers {
			if v.marked[x.ID] {
				to = append(to, x)
			}
		}
		if len(to) == 0 {
			to = []infra.Server{s}
		}
		return a.askCommand(to)
	}
	return a.serverKey(k, s)
}

// serverKey handles the keys shared by the list and the server page.
func (a *App) serverKey(k tea.KeyPressMsg, s infra.Server) tea.Cmd {
	switch k.String() {
	case "s":
		return a.shell(s)
	case "l", "L":
		return push(newLogPicker(s))
	case "p":
		return a.powerMenu(s)
	case "y":
		return copyText(s.IP)
	case "w":
		return openURL(s.URL)
	}
	return nil
}

// where tells apart servers that share a name.
func where(s infra.Server) string {
	return "Server: " + clean(strings.Join(slices.DeleteFunc([]string{s.Name, cmp.Or(s.Account, s.Kind), s.IP}, func(p string) bool { return p == "" }), ", "))
}

func (a *App) powerMenu(s infra.Server) tea.Cmd {
	if a.b.Config.ReadOnly {
		return warn("read_only is on in the config, so power actions are off")
	}
	ask := func(label, effect string, danger bool, run func(context.Context) error) choice {
		return choice{label, danger, func() tea.Cmd {
			do := a.perform(s.Name, label, "servers", 5*time.Minute, func(ctx context.Context) (string, error) { return "", run(ctx) })
			word := clean(s.Name)
			if !danger {
				word = ""
			}
			return show(newConfirm(label+" "+clean(s.Name)+"?", effect+"\n\n"+where(s), word, do))
		}}
	}
	var c []choice
	can := a.b.Powers(s)
	for _, o := range []struct {
		power  infra.Power
		off    bool // for a stopped server; the others are for a running one
		effect string
	}{
		{infra.PowerOn, true, "Starts the server."},
		{infra.Reboot, false, "Everything on this server goes offline until it is back up."},
		{infra.Shutdown, false, "The server stops and stays off until you power it on. Most providers keep charging for it."},
		{infra.PowerOff, false, "Cuts power without a clean shutdown. Unsaved data can be lost."},
		{infra.Reset, false, "Cuts power and starts again without a clean shutdown. Unsaved data can be lost."},
	} {
		if !slices.Contains(can, o.power) || o.off && s.Status == infra.Running || !o.off && s.Status == infra.Stopped {
			continue
		}
		c = append(c, ask(string(o.power), o.effect, !o.off, func(ctx context.Context) error { return a.b.Power(ctx, s, o.power) }))
	}
	// Without a clean reboot from the provider, the server can do it itself.
	if !slices.Contains(can, infra.Reboot) && s.Status != infra.Stopped {
		effect := "Everything on this server goes offline until it is back up. Omega asks the server itself, over SSH."
		if !slices.Contains(can, infra.PowerOn) {
			effect += " It cannot power it on if it fails to start."
		}
		c = append([]choice{ask("reboot", effect, true, func(ctx context.Context) error { return a.b.RebootOS(ctx, s.SSH) })}, c...)
	}
	if len(c) == 0 {
		return warn("no power actions for this server; its account may only allow viewing (see: omega providers)")
	}
	return show(&menu{title: "Power: " + clean(s.Name) + " (" + string(s.Status) + ")", choices: c})
}

func (a *App) askCommand(to []infra.Server) tea.Cmd {
	if a.b.Config.ReadOnly {
		return warn("read_only is on in the config, so commands are off")
	}
	names := make([]string, len(to))
	for i, s := range to {
		names[i] = clean(s.Name)
	}
	on := strings.Join(names, ", ")
	return show(newPrompt("Run a command", "On "+on+", as the SSH user. The command is saved in the activity log, so do not type secrets here.", "", func(line string) tea.Cmd {
		run := push(newRun(to, line))
		if len(to) == 1 {
			return run
		}
		return show(newConfirm("Run on "+plural(len(to), "server")+"?", line+"\n\n"+on, "", run))
	}))
}

func (v *serverList) view(a *App, w, h int) string {
	rows := v.rows(a)
	marks := 0
	for id := range v.marked {
		if _, ok := a.server(id); ok {
			marks++
		}
	}
	status := fmt.Sprintf(" %s", plural(len(rows), "server"))
	if a.serversLoading {
		status += ", refreshing"
	}
	if marks > 0 {
		status += fmt.Sprintf(", %d marked", marks)
	}
	out := []string{dim.Render(status) + "  " + v.l.filterLine()}
	for _, e := range a.serverErrs {
		out = append(out, " "+red.Render(e))
	}
	if len(a.servers) == 0 {
		top := strings.Join(out, "\n")
		if a.serversLoading {
			return top + "\n\n Looking for servers..."
		}
		return top + "\n\n No servers yet. Quit and run one of these:\n\n   omega auth add hetzner <name>\n   omega server add <name> <user@address>\n\n Supported companies:  omega providers"
	}
	wide, mid := w >= 130, w >= 100
	name := w - 48
	if mid {
		name -= 26
	}
	if wide {
		name -= 34
	}
	name = max(14, min(name, 40))
	head := "    " + cell("NAME", name) + " "
	if mid {
		head += cell("ACCOUNT", 14) + " " + cell("REGION", 10) + " "
	}
	head += cell("CPU", 16) + " " + cell(" MEM", 5) + " " + cell("DISK", 5) + " "
	if wide {
		head += cell("LOAD", 6) + " " + cell("NET IN/OUT", 14) + " " + cell("UPTIME", 7) + " "
	}
	out = append(out, dim.Render(cell(head+"NOTES", w)))
	from, to := v.l.window(len(rows), h-len(out), serverID(rows))
	for i := from; i < to; i++ {
		s := rows[i]
		hl := a.health[s.ID]
		dot, note := dim.Render("○"), ""
		cpu, mem, disk, load, net, up := cell(dim.Render("-"), 16), cell("", 5), cell("", 5), "", "", ""
		switch {
		case s.Status == infra.Stopped:
			dot, note = yellow.Render("■"), "powered off"
		case hl == nil:
		case hl.err != nil:
			dot, note = red.Render("●"), clean(hl.err.Error())
			if hl.paused {
				dot = yellow.Render("●")
			}
		case hl.have:
			m := hl.m
			dot = green.Render("●")
			cpu = percent(m.CPUPercent, 70, 90) + " " + spark(hl.cpu, 11)
			mem = cell(percent(memPercent(m.MemUsedKB, m.MemTotalKB), 80, 90), 5)
			disk = cell(percent(rootDisk(hl), 80, 90), 5)
			load = fmt.Sprintf("%.2f", m.Load[0])
			net = size(m.RxBytesPerSec) + "/" + size(m.TxBytesPerSec)
			up = span(m.Uptime)
			if n := len(m.FailedUnits); n > 0 {
				note = red.Render(plural(n, "failed service"))
			} else if m.RebootRequired {
				note = yellow.Render("reboot needed")
			}
		}
		if s.Status == infra.Busy {
			note = "changing state"
		}
		mark := " "
		if v.marked[s.ID] {
			mark = accent.Render("✓")
		}
		l := mark + " " + dot + " " + bold.Render(cell(clean(s.Name), name)) + " "
		if mid {
			l += cell(clean(cmp.Or(s.Account, s.Kind)), 14) + " " + cell(clean(s.Region), 10) + " "
		}
		l += cpu + " " + mem + " " + disk + " "
		if wide {
			l += cell(load, 6) + " " + cell(net, 14) + " " + cell(up, 7) + " "
		}
		out = append(out, row(w, i == v.l.cur, l+note))
	}
	return strings.Join(out, "\n")
}
