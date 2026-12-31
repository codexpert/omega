package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/codexpert/omega/internal/config"
	"github.com/codexpert/omega/internal/infra"
	"github.com/codexpert/omega/internal/inspect"
	"github.com/codexpert/omega/internal/sshx"
	"github.com/codexpert/omega/internal/store"
)

func testApp(t *testing.T, readOnly bool) *App {
	t.Helper()
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c, _ := config.Parse(nil)
	c.ReadOnly = readOnly
	return New(Backend{Config: c, Store: st, Powers: func(infra.Server) []infra.Power { return infra.Powers }})
}

func press(a *App, keys ...string) {
	for _, k := range keys {
		m := tea.KeyPressMsg{Code: []rune(k)[0], Text: k}
		switch k {
		case "enter":
			m = tea.KeyPressMsg{Code: tea.KeyEnter}
		case "esc":
			m = tea.KeyPressMsg{Code: tea.KeyEscape}
		}
		if cmd := a.handle(m); cmd != nil {
			if msg := cmd(); msg != nil {
				a.handle(msg)
			}
		}
	}
}

func TestRefusedLoginsAreNotRetried(t *testing.T) {
	a := testApp(t, false)
	a.servers = []infra.Server{{ID: "x", Name: "x"}}
	a.gotMetrics(metricsMsg{"x", inspect.Metrics{}, &sshx.Error{Kind: sshx.Auth, Msg: "no"}})
	if !a.health["x"].paused {
		t.Fatal("a refused login must stop polling")
	}
	if a.poll(time.Now().Add(time.Hour)); a.health["x"].inflight {
		t.Error("polled a paused server")
	}
	a.wake("x")
	a.gotMetrics(metricsMsg{"x", inspect.Metrics{}, errors.New("down")})
	first := time.Until(a.health["x"].next)
	a.gotMetrics(metricsMsg{"x", inspect.Metrics{}, errors.New("down")})
	if h := a.health["x"]; h.paused || time.Until(h.next) <= first {
		t.Error("an unreachable server should be retried, less and less often")
	}
}

func TestDangerNeedsTheServerName(t *testing.T) {
	a := testApp(t, false)
	ran := 0
	a.b.Power = func(context.Context, infra.Server, infra.Power) error { ran++; return nil }
	a.servers = []infra.Server{{ID: "x", Name: "web", Status: infra.Running}}
	press(a, "2", "p", "enter", "y", "enter")
	if _, ok := a.modal.(*confirm); !ok || ran != 0 {
		t.Fatalf("modal %T, ran %d", a.modal, ran)
	}
	press(a, "esc", "p", "enter", "w", "e", "b")
	msg := a.modal.(*confirm)
	open, cmd := msg.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if open || cmd == nil {
		t.Fatal("the right name was refused")
	}
	st := cmd().(startMsg)
	if d := st.run().(doneMsg); d.err != nil || ran != 1 {
		t.Fatalf("%v, ran %d", d.err, ran)
	}
	if e := a.b.Store.Events(5); len(e) != 1 || e[0].Target != "web" || e[0].Action != "reboot" {
		t.Errorf("audit log: %+v", e)
	}
}

func TestReadOnlyBlocksActions(t *testing.T) {
	a := testApp(t, true)
	msg := a.perform("web", "reboot", "", time.Second, func(context.Context) (string, error) {
		t.Error("ran in read-only mode")
		return "", nil
	})()
	if m, ok := msg.(toastMsg); !ok || !m.bad {
		t.Errorf("got %#v", msg)
	}
}

func TestLogPage(t *testing.T) {
	p := newLog(infra.Server{}, inspect.LogSource{})
	p.state = "following"
	p.add([]string{"all good", "\x1b[31mERROR\x1b[0m db\x07 down", "0 errored"})
	if v := p.view(nil, 80, 10); !strings.Contains(v, "ERROR db down") || !strings.Contains(v, "all good") {
		t.Errorf("view:\n%s", v)
	}
	p.errs = true
	if v := p.view(nil, 80, 10); strings.Contains(v, "all good") {
		t.Error("errors-only shows plain lines")
	}
	p.errs, p.hold = false, true
	before := p.view(nil, 80, 3)
	p.add([]string{"newer"})
	if after := p.view(nil, 80, 3); strings.Contains(after, "newer") || !strings.Contains(before, "0 errored") || !strings.Contains(after, "0 errored") {
		t.Errorf("pausing did not hold the view:\n%s", after)
	}
	for range 3 {
		p.add(make([]string, maxLines))
	}
	if len(p.lines) != maxLines {
		t.Errorf("kept %d lines", len(p.lines))
	}
}

func TestEveryScreenAtOddSizes(t *testing.T) {
	a := testApp(t, false)
	a.servers = []infra.Server{{ID: "x", Name: "日本語サーバー\x1b[2J", Status: infra.Running}}
	for _, size := range [][2]int{{0, 0}, {60, 12}, {83, 24}, {200, 60}} {
		a.handle(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, k := range []string{"1", "2", "3", "4", "5", "G", "k", "?"} {
			press(a, k)
			v := a.render()
			if strings.Contains(v, "\x1b[2J") {
				t.Fatal("a server name reached the terminal as an escape code")
			}
			if size[0] >= 60 && strings.Count(v, "\n")+1 != size[1] {
				t.Errorf("%v tab %s: %d lines", size, k, strings.Count(v, "\n")+1)
			}
		}
		a.modal = nil
	}
}

func TestPasteCannotAnswerQuestions(t *testing.T) {
	a := testApp(t, false)
	ran := false
	a.modal = newConfirm("restart?", "", "", func() tea.Msg { ran = true; return nil })
	if cmd := a.handle(tea.PasteMsg{Content: "systemctl status y 1 q"}); cmd != nil || a.modal == nil || ran {
		t.Error("a paste answered a yes/no question")
	}
	p := newPrompt("run", "", "", nil)
	a.modal = p
	a.handle(tea.PasteMsg{Content: "uptime\nreboot"})
	if p.input.Value() != "uptime reboot" || a.modal == nil {
		t.Errorf("pasted %q", p.input.Value())
	}
	a.modal = nil
	a.handle(tea.PasteMsg{Content: "3q"})
	if a.tab != 0 {
		t.Error("a paste acted as shortcuts")
	}
}

func TestCursorFollowsTheServer(t *testing.T) {
	a := testApp(t, false)
	a.servers = []infra.Server{{ID: "a", Name: "a"}, {ID: "b", Name: "b"}, {ID: "c", Name: "c"}}
	cpu := func(id string, p float64) { a.gotMetrics(metricsMsg{id, inspect.Metrics{CPUPercent: p}, nil}) }
	cpu("a", 90)
	cpu("b", 50)
	cpu("c", 10)
	press(a, "2", "o", "k") // sort by CPU, cursor on the busiest
	v := a.tabs[1].(*serverList)
	a.render()
	if v.l.sel != "a" {
		t.Fatalf("selected %q", v.l.sel)
	}
	cpu("a", 1) // drops to the bottom
	press(a, "p")
	if m, ok := a.modal.(*menu); !ok || !strings.HasPrefix(m.title, "Power: a ") {
		t.Errorf("the power menu opened for another server: %+v", a.modal)
	}
}

func TestQuitWaitsForActions(t *testing.T) {
	a := testApp(t, false)
	a.handle(startMsg{target: "web", action: "restart", run: func() tea.Msg { return doneMsg{} }})
	if cmd := a.key(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}); cmd != nil || a.modal == nil {
		t.Fatal("quit without asking while an action was running")
	}
	if cmd := a.key(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}); cmd == nil {
		t.Fatal("a second ctrl+c should quit")
	}
	if e := a.b.Store.Events(1); len(e) != 1 || !strings.Contains(e[0].Error, "unknown") {
		t.Errorf("the interrupted action was not recorded: %+v", e)
	}
}

func TestPowerMenuOffersWhatTheProviderCan(t *testing.T) {
	some := []infra.Power{infra.PowerOn, infra.PowerOff, infra.Reset}
	for _, tt := range []struct {
		can    []infra.Power
		status infra.Status
		want   string
		via    string // how the reboot is done
	}{
		{infra.Powers, infra.Running, "reboot,shut down,power off,hard reset", "provider"},
		{infra.Powers, infra.Stopped, "power on", ""},
		{some, infra.Running, "reboot,power off,hard reset", "ssh"},
		{some, infra.Stopped, "power on", ""},
		{nil, infra.Unknown, "reboot", "ssh"},
		{nil, infra.Stopped, "", ""},
	} {
		a, via := testApp(t, false), ""
		a.b.Powers = func(infra.Server) []infra.Power { return tt.can }
		a.b.RebootOS = func(context.Context, sshx.Target) error { via = "ssh"; return nil }
		a.b.Power = func(context.Context, infra.Server, infra.Power) error { via = "provider"; return nil }
		a.servers = []infra.Server{{ID: "x", Name: "web", Status: tt.status}}
		press(a, "2", "p")
		var got []string
		if m, ok := a.modal.(*menu); ok {
			for _, c := range m.choices {
				got = append(got, c.label)
			}
		}
		if s := strings.Join(got, ","); s != tt.want {
			t.Errorf("%v, %s: %s", tt.can, tt.status, s)
		}
		if tt.via == "" {
			continue
		}
		press(a, "enter", "w", "e", "b")
		_, cmd := a.modal.(*confirm).update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if cmd == nil {
			t.Fatal("the right name was refused")
		}
		if d := cmd().(startMsg).run().(doneMsg); d.err != nil || via != tt.via {
			t.Errorf("%v: rebooted through %q, %v", tt.can, via, d.err)
		}
	}
}
