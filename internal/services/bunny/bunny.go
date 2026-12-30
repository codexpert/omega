// Package bunny lists and purges bunny.net pull zones, storage zones and DNS zones.
package bunny

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/codexpert/omega/internal/httpx"
	"github.com/codexpert/omega/internal/services"
)

const (
	typePull    = "pull zone"
	typeStorage = "storage zone"
	typeDNS     = "dns zone"

	dashboard = "https://dash.bunny.net"
)

// Client is one bunny.net account.
type Client struct {
	account string
	api     *httpx.Client
}

var _ services.Service = (*Client)(nil)

// New returns a client using an account or scoped API key.
func New(account, key string) *Client {
	return &Client{account, httpx.New("https://api.bunny.net", map[string]string{"AccessKey": key})}
}

func (c *Client) Account() string { return c.account }
func (c *Client) Kind() string    { return "bunny" }

// The API also returns passwords and signing keys; they are deliberately not decoded.
type pullZone struct {
	ID                   int64 `json:"Id"`
	Name                 string
	OriginURL            string `json:"OriginUrl"`
	StorageZoneID        int64  `json:"StorageZoneId"`
	Enabled              bool
	Suspended            bool
	Hostnames            []hostname
	MonthlyBandwidthUsed int64
	MonthlyCharges       float64
}

type hostname struct {
	Value            string
	ForceSSL         bool
	IsSystemHostname bool
	HasCertificate   bool
}

type storageZone struct {
	ID                 int64 `json:"Id"`
	Name               string
	StorageUsed        int64
	FilesStored        int64
	Region             string
	ReplicationRegions []string
	PullZones          []struct{ Name string }
}

type dnsZone struct {
	ID                  int64 `json:"Id"`
	Domain              string
	Records             []dnsRecord
	NameserversDetected bool
}

type dnsRecord struct {
	Type     recordType
	TTL      int `json:"Ttl"`
	Name     string
	Value    string
	Priority int
	Weight   int
	Port     int
	Disabled bool
}

var recordTypes = []string{"A", "AAAA", "CNAME", "TXT", "MX", "Redirect", "Flatten", "PullZone", "SRV", "CAA", "PTR", "Script", "NS", "SVCB", "HTTPS"}

// recordType accepts both forms: the API reference documents an integer, the
// OpenAPI file a string.
type recordType string

func (t *recordType) UnmarshalJSON(b []byte) error {
	var n int
	if json.Unmarshal(b, &n) == nil {
		if n >= 0 && n < len(recordTypes) {
			*t = recordType(recordTypes[n])
		} else {
			*t = recordType(fmt.Sprintf("type %d", n))
		}
		return nil
	}
	return json.Unmarshal(b, (*string)(t))
}

func list[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	var all []T
	for page := 1; ; page++ {
		var res struct {
			Items        []T
			HasMoreItems bool
		}
		// page=0 (the default) returns a bare array instead.
		if err := c.api.Do(ctx, http.MethodGet, fmt.Sprintf("%s?page=%d&perPage=1000", path, page), nil, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Items...)
		if !res.HasMoreItems || len(res.Items) == 0 {
			return all, nil
		}
	}
}

func forbidden(err error) bool {
	var e *httpx.Error
	return errors.As(err, &e) && e.Status == http.StatusForbidden
}

// List returns every product the key may read. Products it has no permission
// for are left out; other failures are returned alongside what did load.
func (c *Client) List(ctx context.Context) ([]services.Item, error) {
	var (
		items [3][]services.Item
		errs  [3]error
		wg    sync.WaitGroup
	)
	wg.Go(func() {
		zones, err := list[pullZone](ctx, c, "/pullzone")
		errs[0] = err
		for _, z := range zones {
			items[0] = append(items[0], c.pullItem(z))
		}
	})
	wg.Go(func() {
		zones, err := list[storageZone](ctx, c, "/storagezone")
		errs[1] = err
		for _, z := range zones {
			items[1] = append(items[1], c.item(typeStorage, z.ID, z.Name, "/storage/", services.OK, size(z.StorageUsed)+" used"))
		}
	})
	wg.Go(func() {
		zones, err := list[dnsZone](ctx, c, "/dnszone")
		errs[2] = err
		for _, z := range zones {
			items[2] = append(items[2], c.item(typeDNS, z.ID, z.Domain, "/dns/", services.OK, fmt.Sprintf("%d records", len(z.Records))))
		}
	})
	wg.Wait()

	denied := 0
	var failed []error
	for i, product := range []string{"pull zones", "storage zones", "DNS zones"} {
		switch {
		case forbidden(errs[i]):
			denied++
		case errs[i] != nil:
			failed = append(failed, fmt.Errorf("%s: %w", product, errs[i]))
		}
	}
	if denied == len(errs) {
		return nil, errors.New("key cannot list anything; grant PullZone.Read, StorageZone.Read or DnsZone.Read on all resources, and check its allowed IPs")
	}
	// A bad key fails all three the same way; report it once.
	if len(failed) == len(errs) {
		return nil, errs[0]
	}
	return slices.Concat(items[0], items[1], items[2]), errors.Join(failed...)
}

func (c *Client) item(typ string, id int64, name, page string, health services.Health, summary string) services.Item {
	s := strconv.FormatInt(id, 10)
	return services.Item{
		ID: s, Account: c.account, Kind: c.Kind(), Type: typ, Name: name,
		Health: health, Summary: summary, URL: dashboard + page + s,
	}
}

func (c *Client) pullItem(z pullZone) services.Item {
	health, problem := services.OK, ""
	for _, h := range z.Hostnames {
		if !h.HasCertificate {
			health, problem = services.Warn, "no SSL on "+h.Value
			break
		}
	}
	switch {
	case z.Suspended:
		health, problem = services.Bad, "suspended"
	case !z.Enabled:
		health, problem = services.Bad, "disabled"
	}
	var parts []string
	if problem != "" {
		parts = append(parts, problem)
	}
	if h := mainHostname(z.Hostnames); h != "" {
		parts = append(parts, h)
	}
	parts = append(parts, size(z.MonthlyBandwidthUsed), fmt.Sprintf("$%.2f this month", z.MonthlyCharges))
	return c.item(typePull, z.ID, z.Name, "/cdn/", health, strings.Join(parts, " · "))
}

// mainHostname prefers a custom domain over the *.b-cdn.net one.
func mainHostname(hs []hostname) string {
	for _, h := range hs {
		if !h.IsSystemHostname {
			return h.Value
		}
	}
	if len(hs) > 0 {
		return hs[0].Value
	}
	return ""
}

func (c *Client) get(ctx context.Context, it services.Item, path string, out any) error {
	// The ID goes into the URL path, so only a number is allowed.
	if _, err := strconv.ParseUint(it.ID, 10, 63); err != nil {
		return fmt.Errorf("invalid %s ID; refresh the list", it.Type)
	}
	return c.api.Do(ctx, http.MethodGet, path+it.ID, nil, out)
}

// Open returns the details of one item.
func (c *Client) Open(ctx context.Context, it services.Item) ([]services.Fact, error) {
	switch it.Type {
	case typePull:
		return c.openPull(ctx, it)
	case typeStorage:
		return c.openStorage(ctx, it)
	case typeDNS:
		return c.openDNS(ctx, it)
	}
	return nil, fmt.Errorf("unknown bunny.net item type %q", it.Type)
}

func (c *Client) openPull(ctx context.Context, it services.Item) ([]services.Fact, error) {
	var z pullZone
	if err := c.get(ctx, it, "/pullzone/", &z); err != nil {
		return nil, err
	}
	var facts []services.Fact
	add := func(label, value string) { facts = append(facts, services.Fact{Label: label, Value: value}) }
	for _, h := range z.Hostnames {
		state := "no SSL certificate"
		if h.HasCertificate {
			state = "SSL active"
			if h.ForceSSL {
				state += ", HTTPS forced"
			}
		}
		add("Hostname", h.Value+" ("+state+")")
	}
	origin := z.OriginURL
	if z.StorageZoneID > 0 {
		origin = fmt.Sprintf("storage zone %d", z.StorageZoneID)
	}
	add("Origin", origin)
	add("Bandwidth this month", size(z.MonthlyBandwidthUsed))
	add("Charges this month", fmt.Sprintf("$%.2f", z.MonthlyCharges))

	var s struct {
		TotalBandwidthUsed  int64
		TotalRequestsServed int64
		CacheHitRate        float64
		Error4xxChart       map[string]float64
		Error5xxChart       map[string]float64
	}
	// With no dates the API covers the last 30 days.
	err := c.api.Do(ctx, http.MethodGet, "/statistics?loadErrors=true&loadRequestsServed=true&loadBandwidthUsed=true&pullZone="+it.ID, nil, &s)
	switch {
	case forbidden(err):
		add("Statistics", "not available: the key needs PullZone.Statistics")
	case err != nil:
		return nil, fmt.Errorf("statistics: %w", err)
	default:
		add("Requests (30 days)", strconv.FormatInt(s.TotalRequestsServed, 10))
		add("Bandwidth (30 days)", size(s.TotalBandwidthUsed))
		add("Cache hit rate (30 days)", fmt.Sprintf("%.1f%%", s.CacheHitRate))
		add("4xx errors (30 days)", sum(s.Error4xxChart))
		add("5xx errors (30 days)", sum(s.Error5xxChart))
	}
	return facts, nil
}

func (c *Client) openStorage(ctx context.Context, it services.Item) ([]services.Fact, error) {
	var z storageZone
	if err := c.get(ctx, it, "/storagezone/", &z); err != nil {
		return nil, err
	}
	facts := []services.Fact{
		{Label: "Main region", Value: z.Region},
		{Label: "Replication regions", Value: orNone(strings.Join(z.ReplicationRegions, ", "))},
		{Label: "Used space", Value: size(z.StorageUsed)},
		{Label: "Files", Value: strconv.FormatInt(z.FilesStored, 10)},
	}
	var names []string
	for _, p := range z.PullZones {
		names = append(names, p.Name)
	}
	return append(facts, services.Fact{Label: "Pull zones", Value: orNone(strings.Join(names, ", "))}), nil
}

func (c *Client) openDNS(ctx context.Context, it services.Item) ([]services.Fact, error) {
	var z dnsZone
	if err := c.get(ctx, it, "/dnszone/", &z); err != nil {
		return nil, err
	}
	ns := "not detected"
	if z.NameserversDetected {
		ns = "detected"
	}
	facts := []services.Fact{{Label: "bunny.net nameservers", Value: ns}}
	for _, r := range z.Records {
		name := r.Name
		if name == "" {
			name = "@"
		}
		value := r.Value
		switch r.Type {
		case "MX":
			value = fmt.Sprintf("%d %s", r.Priority, value)
		case "SRV":
			value = fmt.Sprintf("%d %d %d %s", r.Priority, r.Weight, r.Port, value)
		}
		value += fmt.Sprintf(" (TTL %d", r.TTL)
		if r.Disabled {
			value += ", disabled"
		}
		facts = append(facts, services.Fact{Label: string(r.Type) + " " + name, Value: value + ")"})
	}
	return facts, nil
}

// Actions offers a cache purge on pull zones.
func (c *Client) Actions(it services.Item) []services.Action {
	if it.Type != typePull {
		return nil
	}
	return []services.Action{{
		ID:      "purge",
		Label:   "Purge cache",
		Confirm: "Clears the whole cache of pull zone " + it.Name + "; load on the origin rises until the cache fills again.",
	}}
}

// Do runs an action. The request is sent once.
func (c *Client) Do(ctx context.Context, it services.Item, action string) error {
	if it.Type != typePull || action != "purge" {
		return fmt.Errorf("%q is not available for a %s", action, it.Type)
	}
	if _, err := strconv.ParseUint(it.ID, 10, 63); err != nil {
		return errors.New("invalid pull zone ID; refresh the list")
	}
	// The body is required; leaving out CacheTag purges everything.
	err := c.api.Do(ctx, http.MethodPost, "/pullzone/"+it.ID+"/purgeCache", struct{}{}, nil)
	if forbidden(err) {
		return fmt.Errorf("purge needs PullZone.Purge on this zone: %w", err)
	}
	return err
}

func size(n int64) string {
	if n < 1000 {
		return fmt.Sprintf("%d B", n)
	}
	v, i := float64(n)/1000, 0
	for v >= 1000 && i < 3 {
		v, i = v/1000, i+1
	}
	return fmt.Sprintf("%.1f %s", v, []string{"KB", "MB", "GB", "TB"}[i])
}

func sum(chart map[string]float64) string {
	var n float64
	for _, v := range chart {
		n += v
	}
	return strconv.FormatFloat(n, 'f', 0, 64)
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
