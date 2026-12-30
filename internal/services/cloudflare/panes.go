package cloudflare

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/codexpert/omega/internal/services"
)

var _ services.Paneler = (*Client)(nil)

func (c *Client) Panes(services.Item) []services.Pane {
	ranges := []services.Range{services.Day, services.Week, services.Month}
	return []services.Pane{
		{ID: "traffic", Title: "Traffic", Ranges: ranges},
		{ID: "dns", Title: "DNS"},
		{ID: "security", Title: "Security", Ranges: ranges},
		{ID: "settings", Title: "Settings"},
	}
}

func (c *Client) Load(ctx context.Context, it services.Item, pane string, r services.Range) (services.Content, error) {
	switch pane {
	case "traffic":
		return c.trafficPane(ctx, it, r)
	case "dns":
		return c.dnsPane(ctx, it)
	case "security":
		return c.securityPane(ctx, it, r)
	case "settings":
		facts, err := c.Open(ctx, it)
		return services.Content{Facts: append(slices.Clone(it.Facts), facts...)}, err
	}
	return services.Content{}, fmt.Errorf("unknown pane %q", pane)
}

// query runs one GraphQL query. It is a read despite being a POST.
func query[T any](ctx context.Context, c *Client, q string, vars map[string]any) (T, error) {
	var out struct {
		Data   T            `json:"data"`
		Errors []apiMessage `json:"errors"`
	}
	err := c.http.Do(ctx, http.MethodPost, "/graphql", map[string]any{"query": q, "variables": vars}, &out)
	switch {
	case err != nil:
		return out.Data, denied(explain(err), permAnalytics)
	case len(out.Errors) > 0:
		return out.Data, denied(&apiError{msg: out.Errors[0].Message}, permAnalytics)
	}
	return out.Data, nil
}

// group is one hour or day of requests, or the total of all of them.
type group struct {
	Dimensions struct {
		Datetime time.Time `json:"datetime"`
		Date     string    `json:"date"`
	} `json:"dimensions"`
	Sum struct {
		Requests int64 `json:"requests"`
		Cached   int64 `json:"cachedRequests"`
		Bytes    int64 `json:"bytes"`
		Threats  int64 `json:"threats"`
		Status   []struct {
			Code     int   `json:"edgeResponseStatus"`
			Requests int64 `json:"requests"`
		} `json:"responseStatusMap"`
	} `json:"sum"`
	Uniq struct {
		Uniques int64 `json:"uniques"`
	} `json:"uniq"`
}

func (g group) failed() (n int64) {
	for _, s := range g.Sum.Status {
		if s.Code >= 500 && s.Code < 600 {
			n += s.Requests
		}
	}
	return
}

const sums = `sum { requests cachedRequests bytes threats responseStatusMap { edgeResponseStatus requests } }`

const listQuery = `query ($account: string, $zones: [string!], $since: Time, $until: Time) {
  viewer { accounts(filter: {accountTag: $account}) { zones(filter: {zoneTag_in: $zones}) {
    zoneTag
    httpRequests1hGroups(limit: 1000, filter: {datetime_geq: $since, datetime_lt: $until}) {
      dimensions { datetime } ` + sums + `
    }
  } } }
}`

// traffic returns the last 24 hours of each zone it can read. It is an extra on
// the zone list, so a zone it cannot read is just left out: opening the zone
// shows the reason.
func (c *Client) traffic(ctx context.Context, zones []zone) map[string]*services.Traffic {
	// A query may name up to 10 zones, all of the same account.
	byAccount := map[string][]string{}
	for _, z := range zones {
		if z.Account.ID != "" {
			byAccount[z.Account.ID] = append(byAccount[z.Account.ID], z.ID)
		}
	}
	since, until := c.window(services.Day)
	out := map[string]*services.Traffic{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for account, ids := range byAccount {
		for batch := range slices.Chunk(ids, 10) {
			wg.Go(func() {
				type reply struct {
					Viewer struct {
						Accounts []struct {
							Zones []struct {
								ID     string  `json:"zoneTag"`
								Groups []group `json:"httpRequests1hGroups"`
							} `json:"zones"`
						} `json:"accounts"`
					} `json:"viewer"`
				}
				d, err := query[reply](ctx, c, listQuery, map[string]any{"account": account, "zones": batch,
					"since": since.Format(time.RFC3339), "until": until.Format(time.RFC3339)})
				if err != nil {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				for _, id := range batch { // a zone without requests may be left out of the reply
					out[id] = &services.Traffic{Hours: make([]int64, 24), Bad: make([]int64, 24)}
				}
				for _, a := range d.Viewer.Accounts {
					for _, z := range a.Zones {
						t := out[z.ID]
						if t == nil {
							continue
						}
						for _, g := range z.Groups {
							t.Requests += g.Sum.Requests
							t.Cached += g.Sum.Cached
							t.Bytes += g.Sum.Bytes
							t.Threats += g.Sum.Threats
							t.Errors += g.failed()
							if i := int(g.Dimensions.Datetime.Sub(since) / time.Hour); i >= 0 && i < 24 {
								t.Hours[i] += g.Sum.Requests
								t.Bad[i] += g.failed()
							}
						}
					}
				}
			})
		}
	}
	wg.Wait()
	return out
}

// window is the time a range covers: whole hours or UTC days, the last of them
// still running.
func (c *Client) window(r services.Range) (since, until time.Time) {
	until = c.now().UTC().Truncate(time.Second)
	switch r {
	case services.Week:
		return until.Truncate(24*time.Hour).AddDate(0, 0, -6), until
	case services.Month:
		return until.Truncate(24*time.Hour).AddDate(0, 0, -29), until
	}
	return until.Truncate(time.Hour).Add(-23 * time.Hour), until
}

const hourQuery = `query ($zone: string, $since: Time, $until: Time) {
  viewer { zones(filter: {zoneTag: $zone}) {
    all: httpRequests1hGroups(limit: 1, filter: {datetime_geq: $since, datetime_lt: $until}) { uniq { uniques } }
    each: httpRequests1hGroups(limit: 100, filter: {datetime_geq: $since, datetime_lt: $until}) { dimensions { datetime } ` + sums + ` }
  } }
}`

const dayQuery = `query ($zone: string, $since: Date, $until: Date) {
  viewer { zones(filter: {zoneTag: $zone}) {
    all: httpRequests1dGroups(limit: 1, filter: {date_geq: $since, date_leq: $until}) { uniq { uniques } }
    each: httpRequests1dGroups(limit: 100, filter: {date_geq: $since, date_leq: $until}) { dimensions { date } ` + sums + ` }
  } }
}`

// series fills in the headline numbers and the chart.
func (c *Client) series(ctx context.Context, zone string, r services.Range, out *services.Content) error {
	since, until := c.window(r)
	q, step, layout, label := hourQuery, time.Hour, time.RFC3339, "15:04"
	if r != services.Day {
		q, step, layout, label = dayQuery, 24*time.Hour, time.DateOnly, "2 Jan"
	}
	d, err := query[struct {
		Viewer struct {
			Zones []struct{ All, Each []group } `json:"zones"`
		} `json:"viewer"`
	}](ctx, c, q, map[string]any{"zone": zone, "since": since.Format(layout), "until": until.Format(layout)})
	if err != nil {
		return err
	}
	if len(d.Viewer.Zones) == 0 {
		return errors.New("no analytics returned for this zone")
	}
	z := d.Viewer.Zones[0]
	// Quiet hours are missing from the reply but belong in the chart.
	for t := since; t.Before(until) || t.Equal(since); t = t.Add(step) {
		l := t
		if r == services.Day {
			l = t.Local() // days are UTC days, so only hours are converted
		}
		out.Chart = append(out.Chart, services.Point{Label: l.Format(label)})
	}
	var requests, cached, size, threats, failed int64
	for _, g := range z.Each {
		at := g.Dimensions.Datetime
		if r != services.Day {
			at, _ = time.Parse(time.DateOnly, g.Dimensions.Date)
		}
		if i := int(at.Sub(since) / step); !at.Before(since) && i < len(out.Chart) {
			out.Chart[i].Value += g.Sum.Requests
			out.Chart[i].Bad += g.failed()
		}
		requests += g.Sum.Requests
		cached += g.Sum.Cached
		size += g.Sum.Bytes
		threats += g.Sum.Threats
		failed += g.failed()
	}
	var visitors int64
	if len(z.All) > 0 {
		visitors = z.All[0].Uniq.Uniques
	}
	share := func(n int64) string {
		if requests == 0 {
			return "0%"
		}
		return fmt.Sprintf("%.1f%%", 100*float64(n)/float64(requests))
	}
	out.Stats = []services.Fact{
		{Label: "Requests", Value: thousands(requests)},
		{Label: "Unique IPs", Value: thousands(visitors)},
		{Label: "Cached", Value: share(cached)},
		{Label: "Data", Value: bytes(size)},
		{Label: "5xx errors", Value: thousands(failed)},
		{Label: "Threats", Value: thousands(threats)},
	}
	return nil
}

func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func bytes(n int64) string {
	v, units := float64(n), []string{"B", "KB", "MB", "GB", "TB"}
	i := 0
	for ; v >= 1000 && i < len(units)-1; i++ {
		v /= 1000
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

// rankings are the "top" tables: title, fields and an extra filter.
var rankings = []struct{ title, fields, filter string }{
	{"Failing requests (5xx)", "edgeResponseStatus clientRequestHTTPMethodName clientRequestHTTPHost clientRequestPath", ", edgeResponseStatus_geq: 500"},
	{"Busiest paths", "clientRequestHTTPMethodName clientRequestHTTPHost clientRequestPath", ""},
	{"Hosts", "clientRequestHTTPHost", ""},
	{"Countries", "clientCountryName", ""},
	{"Status codes", "edgeResponseStatus", ""},
	{"Cache", "cacheStatus", ""},
	{"Visitor IPs", "clientIP", ""},
	{"User agents", "userAgent", ""},
}

func (c *Client) tops(ctx context.Context, zone string, r services.Range) ([]services.Top, error) {
	var q strings.Builder
	q.WriteString("query ($zone: string, $since: Time, $until: Time) { viewer { zones(filter: {zoneTag: $zone}) {\n")
	for i, k := range rankings {
		fmt.Fprintf(&q, "t%d: httpRequestsAdaptiveGroups(limit: 8, orderBy: [count_DESC], filter: {datetime_geq: $since, datetime_lt: $until, requestSource: \"eyeball\"%s}) { count dimensions { %s } }\n", i, k.filter, k.fields)
	}
	q.WriteString("} } }")
	since, until := c.window(r)
	type ranked struct {
		Count      int64 `json:"count"`
		Dimensions struct {
			Status  int    `json:"edgeResponseStatus"`
			Host    string `json:"clientRequestHTTPHost"`
			Path    string `json:"clientRequestPath"`
			Country string `json:"clientCountryName"`
			Cache   string `json:"cacheStatus"`
			Method  string `json:"clientRequestHTTPMethodName"`
			IP      string `json:"clientIP"`
			Agent   string `json:"userAgent"`
		} `json:"dimensions"`
	}
	d, err := query[struct {
		Viewer struct {
			Zones []map[string][]ranked `json:"zones"`
		} `json:"viewer"`
	}](ctx, c, q.String(), map[string]any{"zone": zone, "since": since.Format(time.RFC3339), "until": until.Format(time.RFC3339)})
	if err != nil || len(d.Viewer.Zones) == 0 {
		return nil, err
	}
	out := make([]services.Top, len(rankings))
	for i, k := range rankings {
		out[i].Title = k.title
		for _, g := range d.Viewer.Zones[0]["t"+strconv.Itoa(i)] {
			v := g.Dimensions
			label := strings.TrimSpace(v.Method + " " + v.Host + v.Path)
			if v.Status != 0 {
				label = strings.TrimSpace(strconv.Itoa(v.Status) + " " + label)
			}
			out[i].Rows = append(out[i].Rows, services.Count{Label: clean(cmp.Or(label, v.Country, v.Cache, v.IP, v.Agent, "unknown")), N: g.Count})
		}
	}
	return out, nil
}

func (c *Client) trafficPane(ctx context.Context, it services.Item, r services.Range) (services.Content, error) {
	var out services.Content
	var tops []services.Top
	var err, terr error
	var wg sync.WaitGroup
	wg.Go(func() { err = c.series(ctx, it.ID, r, &out) })
	wg.Go(func() { tops, terr = c.tops(ctx, it.ID, r) })
	wg.Wait()
	if err != nil {
		return services.Content{}, err
	}
	out.Tops = tops
	if terr != nil {
		out.Notes = append(out.Notes, "Rankings are missing: "+terr.Error())
	}
	return out, nil
}

func (c *Client) dnsPane(ctx context.Context, it services.Item) (services.Content, error) {
	type record struct {
		Type     string `json:"type"`
		Name     string `json:"name"`
		Content  string `json:"content"`
		Proxied  bool   `json:"proxied"`
		TTL      int    `json:"ttl"`
		Priority *int   `json:"priority"`
		Comment  string `json:"comment"`
	}
	recs, err := pages[record](ctx, c, "/zones/"+url.PathEscape(it.ID)+"/dns_records", 1000)
	if err != nil {
		return services.Content{}, denied(err, permDNS)
	}
	t := &services.Table{
		Columns: []services.Column{{Name: "TYPE", Width: 6}, {Name: "NAME", Width: 38}, {Name: "PROXY", Width: 8}, {Name: "TTL", Width: 7}, {Name: "CONTENT"}},
		Empty:   "No DNS records.",
	}
	for _, r := range recs {
		proxy, ttl, content := "-", "auto", clean(r.Content)
		if r.Proxied {
			proxy = "proxied"
		}
		if r.TTL != 1 { // 1 means automatic
			ttl = strconv.Itoa(r.TTL) + "s"
		}
		facts := []services.Fact{{Label: "Type", Value: r.Type}, {Label: "Name", Value: clean(r.Name)}, {Label: "Content", Value: content},
			{Label: "Proxied", Value: strconv.FormatBool(r.Proxied)}, {Label: "TTL", Value: ttl}}
		shown := content
		if r.Priority != nil {
			facts = append(facts, services.Fact{Label: "Priority", Value: strconv.Itoa(*r.Priority)})
			shown = strconv.Itoa(*r.Priority) + " " + content
		}
		if r.Comment != "" {
			facts = append(facts, services.Fact{Label: "Comment", Value: clean(r.Comment)})
		}
		row := services.Row{Cells: []string{r.Type, clean(r.Name), proxy, ttl, shown}, Copy: content, Facts: facts}
		if ip, err := netip.ParseAddr(content); err == nil {
			row.IP = ip.String()
		}
		t.Rows = append(t.Rows, row)
	}
	return services.Content{List: t}, nil
}

const maxEvents = 500

// "skip" marks requests a rule let through on purpose; they would bury the rest.
const eventsQuery = `query ($zone: string, $since: Time, $until: Time) {
  viewer { zones(filter: {zoneTag: $zone}) {
    firewallEventsAdaptive(limit: 500, orderBy: [datetime_DESC], filter: {datetime_geq: $since, datetime_lt: $until, action_neq: "skip"}) {
      datetime action source description ruleId clientIP clientCountryName clientASNDescription userAgent
      clientRequestHTTPMethodName clientRequestHTTPHost clientRequestPath edgeResponseStatus
    }
  } }
}`

func (c *Client) securityPane(ctx context.Context, it services.Item, r services.Range) (services.Content, error) {
	since, until := c.window(r)
	d, err := query[struct {
		Viewer struct {
			Zones []struct {
				Events []struct {
					At      time.Time `json:"datetime"`
					Action  string    `json:"action"`
					Source  string    `json:"source"`
					Rule    string    `json:"description"`
					RuleID  string    `json:"ruleId"`
					IP      string    `json:"clientIP"`
					Country string    `json:"clientCountryName"`
					Network string    `json:"clientASNDescription"`
					Agent   string    `json:"userAgent"`
					Method  string    `json:"clientRequestHTTPMethodName"`
					Host    string    `json:"clientRequestHTTPHost"`
					Path    string    `json:"clientRequestPath"`
					Status  int       `json:"edgeResponseStatus"`
				} `json:"firewallEventsAdaptive"`
			} `json:"zones"`
		} `json:"viewer"`
	}](ctx, c, eventsQuery, map[string]any{"zone": it.ID, "since": since.Format(time.RFC3339), "until": until.Format(time.RFC3339)})
	if err != nil {
		return services.Content{}, err
	}
	t := &services.Table{
		Columns: []services.Column{{Name: "TIME", Width: 15}, {Name: "ACTION", Width: 18}, {Name: "FROM", Width: 4}, {Name: "IP", Width: 16}, {Name: "RULE", Width: 34}, {Name: "REQUEST"}},
		Empty:   "Nothing was blocked or challenged.",
	}
	out := services.Content{List: t}
	if len(d.Viewer.Zones) == 0 {
		return out, nil
	}
	for _, e := range d.Viewer.Zones[0].Events {
		action := strings.ReplaceAll(clean(e.Action), "_", " ")
		rule := clean(cmp.Or(e.Rule, e.Source))
		req := clean(e.Method + " " + e.Host + e.Path)
		t.Rows = append(t.Rows, services.Row{
			Cells: []string{services.When(e.At), action, clean(e.Country), clean(e.IP), rule, req},
			Copy:  clean(e.IP),
			Facts: []services.Fact{
				{Label: "Time", Value: services.When(e.At)}, {Label: "Action", Value: action}, {Label: "Rule", Value: rule},
				{Label: "Rule ID", Value: clean(e.RuleID)}, {Label: "Source", Value: clean(e.Source)},
				{Label: "IP", Value: clean(e.IP)}, {Label: "Country", Value: clean(e.Country)}, {Label: "Network", Value: clean(e.Network)},
				{Label: "Request", Value: req}, {Label: "Status sent", Value: strconv.Itoa(e.Status)}, {Label: "User agent", Value: clean(e.Agent)},
			},
		})
	}
	if len(t.Rows) == maxEvents {
		out.Notes = append(out.Notes, fmt.Sprintf("Only the latest %d events are shown.", maxEvents))
	}
	return out, nil
}

// shown are the settings worth a look, in order.
var shown = []struct{ id, label string }{
	{"ssl", "SSL mode"}, {"always_use_https", "Always use HTTPS"}, {"min_tls_version", "Minimum TLS"},
	{"http3", "HTTP/3"}, {"websockets", "WebSockets"},
	{"security_level", "Security level"}, {"browser_check", "Browser check"},
	{"development_mode", "Development mode"}, {"cache_level", "Cache level"}, {"browser_cache_ttl", "Browser cache"},
	{"always_online", "Always Online"},
}

// Open reads each part independently so that a narrow token still shows what
// it can. Nameservers are already in the item's facts from List.
func (c *Client) Open(ctx context.Context, it services.Item) ([]services.Fact, error) {
	base := "/zones/" + url.PathEscape(it.ID)
	parts := []struct {
		label, perm string
		fetch       func(context.Context, string) ([]services.Fact, error)
	}{
		{"Settings", permSettings, c.settings},
		{"DNSSEC", permDNS, c.dnssec},
		{"Certificates", permSSL, c.certificates},
	}
	facts := make([][]services.Fact, len(parts))
	errs := make([]error, len(parts))
	var wg sync.WaitGroup
	for i, p := range parts {
		wg.Go(func() { facts[i], errs[i] = p.fetch(ctx, base) })
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var all []services.Fact
	for i, p := range parts {
		if err := errs[i]; err != nil {
			var ae *apiError
			if errors.As(err, &ae) && ae.status == http.StatusUnauthorized {
				return nil, err
			}
			facts[i] = []services.Fact{{Label: p.label, Value: denied(err, p.perm).Error()}}
		}
		all = append(all, facts[i]...)
	}
	return all, nil
}

func (c *Client) settings(ctx context.Context, base string) ([]services.Fact, error) {
	env, err := call[[]struct {
		ID            string          `json:"id"`
		Value         json.RawMessage `json:"value"` // a string, a number or an object
		TimeRemaining int             `json:"time_remaining"`
	}](ctx, c, http.MethodGet, base+"/settings", nil)
	if err != nil {
		return nil, err
	}
	have := map[string]string{}
	for _, s := range env.Result {
		v := strings.ReplaceAll(strings.Trim(string(s.Value), `"`), "_", " ")
		switch {
		case s.ID == "development_mode" && v == "on" && s.TimeRemaining > 0:
			v += fmt.Sprintf(" (%d min left)", (s.TimeRemaining+59)/60)
		case s.ID == "browser_cache_ttl" && v == "0":
			v = "set by the site"
		case s.ID == "browser_cache_ttl":
			if n, err := strconv.Atoi(v); err == nil {
				v = lasting(n)
			}
		}
		have[s.ID] = clean(v)
	}
	var facts []services.Fact
	for _, s := range shown {
		if v, ok := have[s.id]; ok {
			facts = append(facts, services.Fact{Label: s.label, Value: v})
		}
	}
	return facts, nil
}

func lasting(seconds int) string {
	for _, u := range []struct {
		n    int
		name string
	}{{86400, "day"}, {3600, "hour"}, {60, "minute"}} {
		if n := seconds / u.n; n > 0 && seconds%u.n == 0 {
			if n == 1 {
				return "1 " + u.name
			}
			return fmt.Sprintf("%d %ss", n, u.name)
		}
	}
	return fmt.Sprintf("%d seconds", seconds)
}

func (c *Client) dnssec(ctx context.Context, base string) ([]services.Fact, error) {
	env, err := call[struct {
		Status string `json:"status"`
	}](ctx, c, http.MethodGet, base+"/dnssec", nil)
	if err != nil {
		return nil, err
	}
	return []services.Fact{{Label: "DNSSEC", Value: clean(env.Result.Status)}}, nil
}

func (c *Client) certificates(ctx context.Context, base string) ([]services.Fact, error) {
	env, err := call[[]struct {
		Hosts   []string `json:"hosts"`
		Status  string   `json:"status"`
		Primary string   `json:"primary_certificate"`
		Certs   []struct {
			ID      string    `json:"id"`
			Issuer  string    `json:"issuer"`
			Expires time.Time `json:"expires_on"`
		} `json:"certificates"`
	}](ctx, c, http.MethodGet, base+"/ssl/certificate_packs", nil)
	if err != nil {
		return nil, err
	}
	if len(env.Result) == 0 {
		return []services.Fact{{Label: "Certificates", Value: "none"}}, nil
	}
	var facts []services.Fact
	for _, p := range env.Result {
		v := strings.Join(p.Hosts, ", ") + ": " + strings.ReplaceAll(p.Status, "_", " ")
		for _, k := range p.Certs {
			if k.ID == p.Primary && !k.Expires.IsZero() {
				v += fmt.Sprintf(", expires %s (%d days), %s", k.Expires.Local().Format("2 Jan 2006"), int(k.Expires.Sub(c.now()).Hours()/24), k.Issuer)
			}
		}
		facts = append(facts, services.Fact{Label: "Certificate", Value: clean(v)})
	}
	return facts, nil
}
