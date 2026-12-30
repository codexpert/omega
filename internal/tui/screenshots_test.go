package tui

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/codexpert/omega/internal/github"
	"github.com/codexpert/omega/internal/infra"
	"github.com/codexpert/omega/internal/inspect"
	"github.com/codexpert/omega/internal/services"
	"github.com/codexpert/omega/internal/sshx"
	"github.com/codexpert/omega/internal/store"
)

// wave is a made-up daily rhythm of n values around mid.
func wave(n int, mid, swing, shift float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		x := float64(i)
		out[i] = mid + swing*math.Sin(x/3.8+shift) + swing/3*math.Sin(x*1.9+shift)
	}
	return out
}

func demoTraffic(day, cached, threats, errors int64, shift float64) *services.Traffic {
	t := &services.Traffic{Requests: day, Cached: cached, Bytes: day * 21_000, Threats: threats, Errors: errors}
	for i, v := range wave(24, 100, 45, shift) {
		t.Hours = append(t.Hours, int64(v/100*float64(day)/24))
		t.Bad = append(t.Bad, errors/24*int64(btoi(i > 11 && i < 17)))
	}
	return t
}

type demoZones struct{ fakeZones }

func (*demoZones) Account() string { return "acme" }
func (*demoZones) Panes(services.Item) []services.Pane {
	return []services.Pane{{ID: "traffic", Title: "Traffic", Ranges: []services.Range{services.Day, services.Week}}, {ID: "dns", Title: "DNS"},
		{ID: "security", Title: "Security", Ranges: []services.Range{services.Day, services.Week}}, {ID: "settings", Title: "Settings"}}
}

func (*demoZones) Load(_ context.Context, _ services.Item, pane string, _ services.Range) (services.Content, error) {
	if pane == "dns" {
		t := &services.Table{Columns: []services.Column{{Name: "TYPE", Width: 6}, {Name: "NAME", Width: 30}, {Name: "PROXY", Width: 8}, {Name: "TTL", Width: 7}, {Name: "CONTENT"}}}
		for _, r := range [][]string{
			{"A", "api.acme.example", "proxied", "auto", "203.0.113.10"}, {"A", "acme.example", "proxied", "auto", "203.0.113.11"},
			{"A", "db.acme.example", "-", "auto", "203.0.113.20"}, {"A", "staging.acme.example", "proxied", "auto", "198.51.100.7"},
			{"CNAME", "www.acme.example", "proxied", "auto", "acme.example"}, {"CNAME", "docs.acme.example", "-", "auto", "docs.host.example"},
			{"CNAME", "cdn.acme.example", "-", "auto", "acme.cdn.example"}, {"MX", "acme.example", "-", "3600s", "10 mx1.mail.example"},
			{"MX", "acme.example", "-", "3600s", "20 mx2.mail.example"}, {"TXT", "acme.example", "-", "3600s", "v=spf1 include:spf.mail.example ~all"},
			{"TXT", "_dmarc.acme.example", "-", "auto", "v=DMARC1; p=reject; rua=mailto:dmarc@acme.example"},
		} {
			t.Rows = append(t.Rows, services.Row{Cells: r, IP: r[4]})
		}
		return services.Content{List: t}, nil
	}
	c := services.Content{
		Stats: []services.Fact{{Label: "Requests", Value: "1,284,310"}, {Label: "Unique IPs", Value: "48,205"}, {Label: "Cached", Value: "62.4%"},
			{Label: "Data", Value: "27.0 GB"}, {Label: "5xx errors", Value: "318"}, {Label: "Threats", Value: "1,942"}},
		Tops: []services.Top{
			{Title: "Failing requests (5xx)", Rows: []services.Count{{Label: "502 POST api.acme.example/v1/checkout", N: 204}, {Label: "500 GET api.acme.example/v1/reports", N: 71}, {Label: "504 GET api.acme.example/v1/export", N: 43}}},
			{Title: "Busiest paths", Rows: []services.Count{{Label: "GET acme.example/", N: 412_000}, {Label: "GET api.acme.example/v1/session", N: 268_000}, {Label: "GET acme.example/pricing", N: 91_400}, {Label: "POST api.acme.example/v1/events", N: 77_800}}},
			{Title: "Hosts", Rows: []services.Count{{Label: "acme.example", N: 702_000}, {Label: "api.acme.example", N: 498_000}, {Label: "staging.acme.example", N: 9_300}}},
			{Title: "Countries", Rows: []services.Count{{Label: "US", N: 502_000}, {Label: "BD", N: 231_000}, {Label: "DE", N: 164_000}, {Label: "GB", N: 98_000}}},
		},
	}
	start := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	for i, v := range wave(24, 53_000, 24_000, 3.6) {
		p := services.Point{Label: start.Add(time.Duration(i) * time.Hour).Format("15:04"), Value: int64(v)}
		if i >= 13 && i <= 16 {
			p.Bad = int64(40 * (i - 11))
		}
		c.Chart = append(c.Chart, p)
	}
	return c, nil
}

type demoMail struct{ fakeZones }

func (*demoMail) Account() string { return "acme-mail" }
func (*demoMail) Kind() string    { return "postmark" }
func (*demoMail) Panes(services.Item) []services.Pane {
	return []services.Pane{{ID: "sending", Title: "Sending", Ranges: []services.Range{services.Week}}, {ID: "messages", Title: "Messages"},
		{ID: "bounces", Title: "Bounces"}, {ID: "suppressions", Title: "Suppressed"}, {ID: "settings", Title: "Settings"}}
}

func (*demoMail) Load(context.Context, services.Item, string, services.Range) (services.Content, error) {
	c := services.Content{BadLabel: "bounce",
		Stats: []services.Fact{{Label: "Sent", Value: "18420"}, {Label: "Bounced", Value: "203 (1.1%)"}, {Label: "Spam reports", Value: "2 (0.01%)"}, {Label: "Refused", Value: "41"}, {Label: "Opened", Value: "38.2%"}},
		Tops: []services.Top{
			{Title: "Why mail failed", Rows: []services.Count{{Label: "hard bounce", N: 96}, {Label: "soft bounce", N: 71}, {Label: "refused by Postmark", N: 41}, {Label: "transient", N: 28}}},
			{Title: "Failed, by sender", Rows: []services.Count{{Label: "orders@acme.example", N: 120}, {Label: "hello@acme.example", N: 77}, {Label: "team@widgets.example", N: 39}}},
			{Title: "Failed, by recipient's domain", Rows: []services.Count{{Label: "mail.example", N: 88}, {Label: "corp.example", N: 41}, {Label: "inbox.example", N: 30}}},
			{Title: "Sent, by stream", Rows: []services.Count{{Label: "Transactional (outbound)", N: 15_900}, {Label: "Newsletter (broadcast)", N: 2_520}}},
		}}
	for i, v := range []int64{2300, 2610, 1480, 1390, 3120, 4080, 3440} {
		c.Chart = append(c.Chart, services.Point{Label: time.Date(2026, 1, 12+i, 0, 0, 0, 0, time.UTC).Format("2 Jan"), Value: v, Bad: v / 95})
	}
	return c, nil
}

type demoShiba struct{ fakeZones }

func (*demoShiba) Account() string { return "acme-postshiba" }
func (*demoShiba) Kind() string    { return "postshiba" }
func (*demoShiba) Panes(services.Item) []services.Pane {
	return []services.Pane{{ID: "sending", Title: "Sending", Ranges: []services.Range{services.Week, services.Month, services.Day}}, {ID: "messages", Title: "Messages"},
		{ID: "failures", Title: "Failures", Ranges: []services.Range{services.Week, services.Month}}, {ID: "suppressions", Title: "Suppressed", Manual: true}, {ID: "settings", Title: "Settings"}}
}

func (*demoShiba) Load(_ context.Context, _ services.Item, pane string, _ services.Range) (services.Content, error) {
	if pane == "messages" {
		t := &services.Table{Columns: []services.Column{{Name: "TIME", Width: 15}, {Name: "STATUS", Width: 12}, {Name: "TO", Width: 32}, {Name: "SENDING DOMAIN", Width: 24}, {Name: "DETAILS"}}}
		for _, r := range [][]string{
			{"18 Jan 16:42:10", "delivered", "maria@mail.example", "acme.example", "Accepted by the recipient's server"},
			{"18 Jan 16:41:55", "opened", "li@corp.example", "acme.example", "The recipient opened the message"},
			{"18 Jan 16:39:02", "retrying", "omar@inbox.example", "widgets.example", "The server did not answer; it will be tried again"},
			{"18 Jan 16:36:47", "delivered", "jo@mail.example", "acme.example", "Accepted by the recipient's server"},
			{"18 Jan 16:31:20", "bounced", "old-address@corp.example", "widgets.example", "The mailbox does not exist"},
			{"18 Jan 16:30:08", "clicked", "ana@inbox.example", "acme.example", "The recipient clicked a link"},
			{"18 Jan 16:27:33", "not sent", "former@mail.example", "acme.example", "The address is on the suppression list"},
			{"18 Jan 16:25:51", "delivered", "billing@corp.example", "acme.example", "Accepted by the recipient's server"},
		} {
			t.Rows = append(t.Rows, services.Row{Cells: r})
		}
		return services.Content{List: t}, nil
	}
	c := services.Content{BadLabel: "bounce",
		Stats: []services.Fact{{Label: "Sent", Value: "7420"}, {Label: "Delivered", Value: "7318 (98.63%)"}, {Label: "Bounced", Value: "88 (1.19%)"},
			{Label: "Spam reports", Value: "1 (0.01%)"}, {Label: "Retries", Value: "264"}, {Label: "Not sent", Value: "24"}},
		Tops: []services.Top{
			{Title: "Why mail failed", Rows: []services.Count{{Label: "mailbox does not exist", N: 47}, {Label: "address is suppressed", N: 24}, {Label: "gave up after retrying", N: 22}, {Label: "mailbox is full", N: 12}, {Label: "against the server's policy", N: 7}}},
			{Title: "Why mail was retried", Rows: []services.Count{{Label: "server did not answer", N: 118}, {Label: "domain does not exist", N: 91}, {Label: "too many connections", N: 38}, {Label: "mailbox is full", N: 17}}},
			{Title: "Failed, by recipient's domain", Rows: []services.Count{{Label: "mail.example", N: 52}, {Label: "corp.example", N: 34}, {Label: "inbox.example", N: 26}}},
			{Title: "Failed, by sending domain", Rows: []services.Count{{Label: "acme.example", N: 71}, {Label: "widgets.example", N: 41}}},
			{Title: "Sent, by cluster", Rows: []services.Count{{Label: "acme-production", N: 6180}, {Label: "widgets-mail", N: 1240}}},
			{Title: "Bounced, by cluster", Rows: []services.Count{{Label: "acme-production", N: 51}, {Label: "widgets-mail", N: 37}}},
		}}
	bad := []int64{9, 14, 3, 2, 17, 31, 12}
	for i, v := range []int64{900, 1240, 310, 280, 1510, 1820, 1360} {
		c.Chart = append(c.Chart, services.Point{Label: time.Date(2026, 1, 12+i, 0, 0, 0, 0, time.UTC).Format("2 Jan"), Value: v, Bad: bad[i]})
	}
	return c, nil
}

// TestScreenshots writes the README's screens, with made-up data, as terminal
// output. docs/screenshots.sh turns them into pictures.
func TestScreenshots(t *testing.T) {
	dir := os.Getenv("OMEGA_SCREENSHOTS")
	if dir == "" {
		t.Skip("run docs/screenshots.sh")
	}
	a := testApp(t, false)
	a.w = 150
	now := time.Now()
	// Freeze ignores reversed colours and draws grey too dark to read.
	colours := strings.NewReplacer("\x1b[7m", "\x1b[38;2;22;22;30;48;2;192;202;245m", "\x1b[90m", "\x1b[38;2;125;130;158m")
	save := func(name string, h int) {
		t.Helper()
		a.toast, a.h = "", h
		if err := os.WriteFile(filepath.Join(dir, name+".ansi"), []byte(colours.Replace(a.render())+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	enter, tab := tea.KeyPressMsg{Code: tea.KeyEnter}, tea.KeyPressMsg{Code: tea.KeyTab}

	for i, s := range []struct {
		name, account, region, ip string
		cpu, mem, disk            float64
		status                    infra.Status
		failed                    []string
		reboot                    bool
	}{
		{"api-1", "acme-hetzner", "fsn1", "203.0.113.10", 38, 61, 44, infra.Running, nil, false},
		{"web-1", "acme-hetzner", "fsn1", "203.0.113.11", 22, 48, 57, infra.Running, nil, false},
		{"web-2", "acme-hetzner", "hel1", "203.0.113.12", 19, 46, 55, infra.Running, nil, true},
		{"db-1", "acme-hetzner", "fsn1", "203.0.113.20", 64, 83, 91, infra.Running, nil, false},
		{"queue-1", "acme-hetzner", "hel1", "203.0.113.21", 47, 58, 33, infra.Running, []string{"horizon.service"}, false},
		{"staging", "acme-do", "nyc3", "198.51.100.7", 6, 39, 28, infra.Running, nil, false},
		{"metrics", "acme-do", "nyc3", "198.51.100.8", 12, 71, 62, infra.Running, nil, false},
		{"old-shop", "acme-do", "ams3", "198.51.100.9", 0, 0, 0, infra.Stopped, nil, false},
	} {
		a.servers = append(a.servers, infra.Server{ID: s.name, Name: s.name, Account: s.account, Region: s.region, IP: s.ip, Size: "cx33", Status: s.status, SSH: sshx.Target{Host: s.ip, User: "root"}})
		a.health[s.name] = &health{have: s.status == infra.Running, cpu: wave(40, s.cpu, s.cpu/2.5, float64(i)), m: inspect.Metrics{
			OS: "Ubuntu 24.04 LTS", Kernel: "6.8.0", Uptime: time.Duration(400+i*137) * time.Hour, CPUs: 4, CPUPercent: s.cpu, Load: [3]float64{s.cpu / 25, s.cpu / 28, s.cpu / 30},
			MemTotalKB: 8 << 20, MemUsedKB: uint64(s.mem / 100 * (8 << 20)), Disks: []inspect.Disk{{Mount: "/", UsedPercent: s.disk, UsedKB: uint64(s.disk * 800_000), TotalKB: 80_000_000}},
			RxBytesPerSec: s.cpu * 14_000, TxBytesPerSec: s.cpu * 41_000, FailedUnits: s.failed, RebootRequired: s.reboot}}
	}
	a.b.GitHub, a.viewer, a.ghAt = struct{ GitHub }{}, "sam", now.Add(-40*time.Second)
	for i, p := range []github.Item{
		{Number: 412, Title: "Retry failed checkout webhooks", Repo: "acme/api", Author: "sam", Checks: "FAILURE", Additions: 184, Deletions: 22},
		{Number: 409, Title: "Move sessions to Redis", Repo: "acme/api", Author: "alex", Checks: "SUCCESS", Review: "APPROVED", Additions: 96, Deletions: 140},
		{Number: 87, Title: "New pricing page", Repo: "acme/website", Author: "robin", Checks: "SUCCESS", Reviewers: []string{"sam"}, Review: "REVIEW_REQUIRED", Additions: 512, Deletions: 75},
		{Number: 405, Title: "Speed up the reports query", Repo: "acme/api", Author: "sam", Checks: "SUCCESS", Review: "APPROVED", Additions: 31, Deletions: 58},
		{Number: 33, Title: "Update the build image", Repo: "acme/infra", Author: "kim", Checks: "PENDING", Draft: true, Additions: 8, Deletions: 8},
	} {
		p.PR, p.ID, p.Updated = true, p.Title, now.Add(-time.Duration(i*i*50+9)*time.Minute)
		p.Created = p.Updated
		a.prs.Items = append(a.prs.Items, p)
	}
	a.prs.Total, a.issues.Total = 5, 38
	for i, n := range []int{1, 0, 3, 2, 4, 1, 0, 2, 5, 3, 2, 6, 3, 2} {
		for range n {
			a.issues.Items = append(a.issues.Items, github.Item{Created: now.AddDate(0, 0, i-13)})
		}
	}

	zones := &demoZones{}
	a.b.Services = []services.Service{zones}
	for _, z := range []struct {
		name, owner string
		t           *services.Traffic
		h           services.Health
		sum         string
	}{
		{"acme.example", "Acme", demoTraffic(1_284_310, 801_400, 1942, 318, 3.6), services.OK, "active, Pro plan"},
		{"acme-shop.example", "Acme", demoTraffic(402_800, 289_900, 377, 21, 1.2), services.OK, "active, Pro plan"},
		{"acme-docs.example", "Acme", demoTraffic(96_200, 81_700, 58, 0, 2.2), services.OK, "active, Free plan"},
		{"widgets.example", "Widgets Ltd", demoTraffic(38_450, 9_800, 112, 1614, 0.4), services.Warn, "4.2% of requests failed (5xx) in 24h, active, Free plan"},
		{"widgets-app.example", "Widgets Ltd", demoTraffic(21_730, 12_100, 9, 4, 5.1), services.OK, "active, Free plan"},
		{"old-brand.example", "Acme", demoTraffic(214, 0, 31, 0, 4.4), services.Bad, "moved, Free plan"},
	} {
		a.items = append(a.items, services.Item{ID: z.name, Account: "acme", Kind: "cloudflare", Type: "zone", Name: z.name, Owner: z.owner, Traffic: z.t, Health: z.h, Summary: z.sum})
	}
	sortItems(a.items)
	for i, e := range []store.Event{
		{Target: "api-1", Action: "run: df -h /"}, {Target: "web-1/nginx.service", Action: "reload"}, {Target: "acme/website#85", Action: "merge (squash)"},
		{Target: "acme-shop.example", Action: "Purge cache"}, {Target: "queue-1/horizon.service", Action: "restart", Error: "Job for horizon.service failed"},
		{Target: "web-2/redis", Action: "restart"}, {Target: "staging", Action: "reboot"}, {Target: "acme/api#398", Action: "approve"},
	} {
		e.At = now.Add(-time.Duration((8-i)*(8-i)*7) * time.Minute)
		if err := a.b.Store.Audit(e); err != nil {
			t.Fatal(err)
		}
	}
	a.b.Details = func(context.Context, sshx.Target) (inspect.Details, error) {
		return inspect.Details{Systemd: true, Services: []inspect.Service{
			{Unit: "horizon.service", Active: "failed", Sub: "failed", Description: "Laravel Horizon queue worker"},
			{Unit: "nginx.service", Active: "active", Sub: "running", Description: "A high performance web server"},
			{Unit: "php8.4-fpm.service", Active: "active", Sub: "running", Description: "The PHP 8.4 FastCGI Process Manager"},
			{Unit: "redis-server.service", Active: "active", Sub: "running", Description: "Advanced key-value store"},
			{Unit: "supervisor.service", Active: "active", Sub: "running", Description: "Supervisor process control system"},
			{Unit: "ssh.service", Active: "active", Sub: "running", Description: "OpenBSD Secure Shell server"},
			{Unit: "cron.service", Active: "active", Sub: "running", Description: "Regular background program processing daemon"},
		}, Containers: make([]inspect.Container, 3), Processes: make([]inspect.Process, 20)}, nil
	}

	for i, v := range wave(60, 34, 14, 1) {
		a.load = append(a.load, load{now.Add(time.Duration(i-59) * time.Minute), v, 58})
	}
	mail := services.Item{ID: "mail", Account: "acme-mail", Kind: "postmark", Type: "mail server", Name: "Acme Production", Health: services.OK,
		Mail: &services.Mail{Sent: 18_420, Bounced: 203, Spam: 2, Days: []int64{2300, 2610, 1480, 1390, 3120, 4080, 3440}}}
	zoneItems := a.items
	a.items = append(slices.Clone(a.items), mail)
	a.w = 160
	save("overview", 28)
	a.w, a.items = 150, zoneItems
	press(a, "2")
	save("servers", 16)
	a.stack = []screen{newServer("queue-1", "queue-1")}
	a.handle(a.top().update(a, openedMsg{})())
	save("server", 25)
	press(a, "3")
	save("github", 14)
	press(a, "4", "o")
	save("cloudflare", 15)
	follow(a, enter)
	save("cloudflare-traffic", 34)
	follow(a, tab)
	save("cloudflare-dns", 20)
	a.b.Services = []services.Service{&demoMail{}}
	a.items = nil
	for _, m := range []struct {
		name    string
		sent, b int64
		h       services.Health
		days    []int64
		sum     string
	}{
		{"Acme Production", 18_420, 203, services.OK, []int64{23, 26, 15, 14, 31, 41, 34}, "18420 sent in 7d, 1.1% bounced, 0.01% spam"},
		{"Acme Newsletter", 6_100, 48, services.OK, []int64{0, 0, 61, 0, 0, 0, 0}, "6100 sent in 7d, 0.8% bounced, 0.00% spam"},
		{"Widgets", 412, 49, services.Bad, []int64{5, 6, 4, 9, 8, 7, 3}, "412 sent in 7d, 11.9% bounced, 0.00% spam"},
	} {
		a.items = append(a.items, services.Item{ID: m.name, Account: "acme-mail", Kind: "postmark", Type: "mail server", Name: m.name, Health: m.h, Summary: m.sum,
			Mail: &services.Mail{Sent: m.sent, Bounced: m.b, Days: m.days}})
	}
	for _, d := range []string{"acme.example", "widgets.example"} {
		a.items = append(a.items, services.Item{ID: d, Account: "acme-mail", Kind: "postmark", Type: "sending domain", Name: d, Health: services.OK, Summary: "DKIM verified, Return-Path verified"})
	}
	a.tabs[3] = newServices()
	press(a, "4", "o")
	save("postmark", 14)
	follow(a, enter)
	save("postmark-sending", 34)
	a.b.Services = []services.Service{&demoShiba{}}
	a.items = []services.Item{{ID: "acme", Account: "acme-postshiba", Kind: "postshiba", Type: "team", Name: "Acme", Health: services.OK,
		Summary: "sending active, 7d: 7420 sent, 1.19% bounced, 0.01% complaints", Mail: &services.Mail{Sent: 7420, Bounced: 88, Spam: 1}}}
	a.tabs[3] = newServices()
	press(a, "4")
	follow(a, enter)
	save("postshiba-sending", 39)
	follow(a, tab)
	save("postshiba-messages", 18)
	press(a, "5")
	save("activity", 16)
}
