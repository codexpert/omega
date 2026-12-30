package tui

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/codexpert/omega/internal/github"
	"github.com/codexpert/omega/internal/infra"
	"github.com/codexpert/omega/internal/inspect"
	"github.com/codexpert/omega/internal/services"
)

// fakeZones is a provider with a ranged pane and a table.
type fakeZones struct {
	services.Service
	err error
}

func (f *fakeZones) Account() string                         { return "cf" }
func (f *fakeZones) Kind() string                            { return "cloudflare" }
func (f *fakeZones) Actions(services.Item) []services.Action { return nil }
func (f *fakeZones) Panes(services.Item) []services.Pane {
	return []services.Pane{{ID: "traffic", Title: "Traffic", Ranges: []services.Range{services.Day, services.Week}}, {ID: "dns", Title: "DNS"}}
}

func (f *fakeZones) Load(_ context.Context, _ services.Item, pane string, r services.Range) (services.Content, error) {
	if f.err != nil {
		return services.Content{}, f.err
	}
	if pane == "traffic" {
		return services.Content{
			Stats: []services.Fact{{Label: "Requests", Value: "over " + r.String()}},
			Chart: []services.Point{{Label: "10:00", Value: 5}, {Label: "11:00", Value: 9000, Bad: 3}},
			Tops:  []services.Top{{Title: "Hosts", Rows: []services.Count{{Label: "a.com\x1b[31m", N: 9000}}}},
		}, nil
	}
	return services.Content{List: &services.Table{
		Columns: []services.Column{{Name: "TYPE", Width: 6}, {Name: "CONTENT"}},
		Rows: []services.Row{
			{Cells: []string{"A", "203.0.113.7"}, IP: "203.0.113.7", Copy: "203.0.113.7", Facts: []services.Fact{{Label: "TTL", Value: "auto"}}},
			{Cells: []string{"TXT", "hello"}},
		},
	}}, nil
}

func zoneApp(t *testing.T) (*App, *fakeZones) {
	a := testApp(t, false)
	f := &fakeZones{}
	a.b.Services = []services.Service{f}
	a.servers = []infra.Server{{ID: "s", Name: "beacon", IP: "203.0.113.7"}}
	a.items = []services.Item{
		{ID: "1", Account: "cf", Kind: "cloudflare", Type: "zone", Name: "quiet.com", Health: services.OK, Traffic: &services.Traffic{Hours: make([]int64, 24)}},
		{ID: "2", Account: "cf", Kind: "cloudflare", Type: "zone", Name: "busy.com", Health: services.OK, Traffic: &services.Traffic{Requests: 1_250_000, Errors: 20_000, Hours: []int64{1, 9}}},
	}
	return a, f
}

func see(t *testing.T, a *App, want ...string) {
	t.Helper()
	s := ansi.Strip(a.render())
	for _, w := range want {
		if !strings.Contains(s, w) {
			t.Errorf("%q is not on screen:\n%s", w, s)
		}
	}
}

// follow presses a key and runs what it starts, up to the loaded pane.
func follow(a *App, k tea.KeyPressMsg) {
	cmd := a.handle(k)
	for cmd != nil {
		msg := cmd()
		cmd = a.handle(msg)
		if _, done := msg.(paneMsg); done {
			return
		}
	}
}

func TestZonePages(t *testing.T) {
	enter, tab := tea.KeyPressMsg{Code: tea.KeyEnter}, tea.KeyPressMsg{Code: tea.KeyTab}
	a, f := zoneApp(t)
	press(a, "4", "o") // by requests
	see(t, a, "1.2M", "20.0k", "sorted by volume")
	follow(a, enter)
	see(t, a, "busy.com", "over 24 hours", "9.0k", "max 3", "a.com")
	press(a, "t")
	see(t, a, "over 7 days")

	f.err = errors.New("token needs permission X")
	press(a, "r")
	see(t, a, "token needs permission X", "over 7 days", "showing what was loaded before")
	f.err = nil

	a.handle(paneMsg{page: a.top().(*panesPage), pane: 0, seq: 1, c: services.Content{Stats: []services.Fact{{Label: "x", Value: "stale"}}}})
	if strings.Contains(a.render(), "stale") {
		t.Error("a reply for an older range was shown")
	}

	follow(a, tab)
	see(t, a, "203.0.113.7  → beacon", "TXT")
	press(a, "enter")
	see(t, a, "TTL", "auto")
	press(a, "esc", "s")
	if p, ok := a.top().(*serverPage); !ok || p.id != "s" {
		t.Errorf("s opened %T", a.top())
	}
}

func TestZonePagesFitAnyWindow(t *testing.T) {
	a, _ := zoneApp(t)
	press(a, "4", "enter")
	for _, size := range [][2]int{{60, 12}, {80, 24}, {110, 30}, {220, 60}} {
		a.w, a.h = size[0], size[1]
		for i := range 2 {
			p := a.top().(*panesPage)
			p.cur = i
			a.handle(p.load(a)())
			for _, l := range strings.Split(a.render(), "\n") {
				if n := ansi.StringWidth(l); n > a.w {
					t.Errorf("%dx%d pane %d: a line is %d wide: %q", a.w, a.h, i, n, ansi.Strip(l))
				}
			}
		}
	}
}

// Hundreds of unverified customer domains must not bury everything else.
func TestCrowdsAreGrouped(t *testing.T) {
	a, f := zoneApp(t)
	f.err = nil
	for i := range 60 {
		it := services.Item{ID: strconv.Itoa(i), Account: "cf", Kind: "cloudflare", Type: "sending domain", Name: fmt.Sprintf("d%d.example", i), Health: services.Warn, Summary: "DKIM not verified"}
		if i >= 40 {
			it.Health, it.Name = services.OK, fmt.Sprintf("fine%d.example", i)
		}
		a.items = append(a.items, it)
	}
	a.items = append(a.items, services.Item{ID: "x", Account: "cf", Kind: "cloudflare", Type: "zone", Name: "broken.com", Health: services.Bad})
	sortItems(a.items)
	if a.items[0].Name != "broken.com" || a.items[3].Type != "sending domain" {
		t.Errorf("order: %s, %s", a.items[0].Name, a.items[3].Name)
	}
	if l := a.alerts(); len(l) != 2 || l[1].text != "40 sending domains with a problem" || l[1].sev != 1 {
		t.Fatalf("alerts %+v", l)
	}
	a.handle(a.openCrowd(crowd{"cf", "cloudflare", "sending domain"}))
	see(t, a, "d0.example")
	if v := a.tabs[a.tab].(*servicesTab); len(v.rows(a)) != 40 {
		t.Errorf("%d rows", len(v.rows(a)))
	}
}

func TestUpdateNotice(t *testing.T) {
	a := testApp(t, false)
	if a.checkUpdate() != nil {
		t.Error("nothing to check with")
	}
	found, err := false, errors.New("offline")
	a.b.UpdateAvailable = func(context.Context) (bool, error) { return found, err }
	if msg := a.checkUpdate()(); msg != nil {
		t.Errorf("a failed check said %v", msg)
	}
	found, err = true, nil
	a.handle(a.checkUpdate()())
	see(t, a, "a new version is available")
}

func TestDashboard(t *testing.T) {
	a, _ := zoneApp(t)
	a.items[1].Traffic.Bad = []int64{0, 4}
	a.items = append(a.items, services.Item{ID: "m", Account: "pm", Kind: "postmark", Type: "mail server", Name: "Mail", Health: services.OK,
		Mail: &services.Mail{Sent: 1000, Bounced: 120, Days: []int64{1, 2, 3, 4, 5, 6, 7}}})
	a.b.GitHub, a.ghAt, a.viewer = struct{ GitHub }{}, time.Now(), "sam"
	a.prs = github.List{Total: 40, Items: []github.Item{{ID: "p", Repo: "a/b", Checks: "FAILURE", Created: time.Now()}, {ID: "old", Repo: "a/b", Created: time.Now().AddDate(0, 0, -30)}}}
	a.gotMetrics(metricsMsg{"s", inspect.Metrics{CPUPercent: 75, MemTotalKB: 100, MemUsedKB: 40}, nil})

	now := time.Now()
	a.sampleLoad(now.Add(-2 * time.Hour))
	a.sampleLoad(now.Add(-30 * time.Second))
	a.sampleLoad(now) // too soon
	if len(a.load) != 1 || a.load[0].CPU != 75 || a.load[0].Mem != 40 {
		t.Errorf("history %+v", a.load)
	}
	var saved []load
	if a.b.Store.Load("load", &saved); len(saved) != 1 {
		t.Errorf("saved %+v", saved)
	}

	for _, size := range [][2]int{{60, 12}, {80, 24}, {80, 36}, {120, 32}, {143, 40}, {150, 24}, {237, 60}, {400, 90}} {
		a.w, a.h = size[0], size[1]
		lines := strings.Split(a.render(), "\n")
		if len(lines) != a.h {
			t.Errorf("%v: %d lines", size, len(lines))
		}
		for _, l := range lines {
			if n := ansi.StringWidth(l); n > a.w {
				t.Errorf("%v: a line is %d wide: %q", size, n, ansi.Strip(l))
			}
		}
		see(t, a, "Needs attention")
	}
	a.w, a.h = 160, 40
	see(t, a, "Web traffic", "1.2M requests", "20.0k failed (1.6%)", "1.0k sent", "12.0% bounced", "40 PRs", "1 new", "1 failing", "1 up", "CPU 75%", "Busiest servers", "beacon")
	a.w, a.h = 80, 24
	see(t, a, "1 reachable", "40 open PRs")
	a.w, a.h = 160, 40
	a.items, a.servers, a.b.GitHub = nil, nil, nil
	see(t, a, "omega auth add hetzner", "omega auth add cloudflare", "omega auth add postmark", "gh auth login")
}

func TestGraph(t *testing.T) {
	plain := func(v []float64, w, rows int) string {
		return ansi.Strip(strings.Join(graph(v, w, rows, always(cyan)), "|"))
	}
	for _, c := range []struct {
		v    []float64
		w, h int
		want string
	}{
		{[]float64{0, 1, 2, -1}, 4, 2, "  █ | ██ "},
		{[]float64{1, 2}, 8, 1, "▄▄▄ ███ "},
		{[]float64{0.001, 100}, 2, 1, "▁█"},
		{[]float64{0, 0}, 2, 1, "  "},
		{nil, 3, 2, "   |   "},
	} {
		if got := plain(c.v, c.w, c.h); got != c.want {
			t.Errorf("%v: %q, want %q", c.v, got, c.want)
		}
	}
}
