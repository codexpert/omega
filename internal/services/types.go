// Package services covers the non-server providers: DNS, CDN and email.
package services

import (
	"context"
	"time"
)

type Health string

const (
	OK   Health = "ok"
	Warn Health = "warn"
	Bad  Health = "bad"
)

type Fact struct{ Label, Value string }

// Item is one thing in an account: a DNS zone, a pull zone, a mail server.
type Item struct {
	ID      string
	Account string
	Kind    string // "cloudflare", "bunny", "postmark", "postshiba"
	Type    string // "zone", "pull zone", "mail server", "sending domain"...
	Name    string
	Health  Health
	Summary string // one short line for the list
	Facts   []Fact // shown when the item is opened
	URL     string // dashboard page
	Owner   string `json:",omitempty"` // the provider's own account, when one token covers several
	// Traffic is the last 24 hours; nil when the provider has none to show.
	Traffic *Traffic `json:",omitempty"`
}

// Traffic sums up web requests. Hours has one entry per hour, oldest first.
type Traffic struct {
	Requests, Cached, Bytes, Threats, Errors int64 // Errors are 5xx replies
	Hours                                    []int64
}

// Action is something the user can do to an item.
type Action struct {
	ID      string
	Label   string
	Confirm string // sentence describing the effect, shown before running
}

type Service interface {
	Account() string
	Kind() string
	List(ctx context.Context) ([]Item, error)
	// Open fetches extra facts for one item (DNS records, recent bounces...).
	Open(ctx context.Context, it Item) ([]Fact, error)
	Actions(it Item) []Action
	Do(ctx context.Context, it Item, action string) error
}

// Paneler is a Service whose items open as a page with several panes. Items of
// any other Service open as a plain list of facts.
type Paneler interface {
	Panes(it Item) []Pane
	Load(ctx context.Context, it Item, pane string, r Range) (Content, error)
}

type Pane struct {
	ID, Title string
	Ranged    bool // the user can choose the time range
}

type Range int

const (
	Day Range = iota
	Week
	Month
)

func (r Range) String() string { return [...]string{"24 hours", "7 days", "30 days"}[r] }

// Content is what one pane shows. List makes it a table with a cursor;
// otherwise the other parts are laid out from top to bottom.
type Content struct {
	Notes []string // problems and caveats
	Stats []Fact   // headline numbers
	Chart []Point
	Tops  []Top
	Facts []Fact
	List  *Table
}

// Point is one bar of the chart.
type Point struct {
	Label      string
	Value, Bad int64
}

// Top is a short ranking.
type Top struct {
	Title string
	Rows  []Count
}

type Count struct {
	Label string
	N     int64
}

type Table struct {
	Columns []Column
	Rows    []Row
	Empty   string // shown when there are no rows
}

// Column is Width characters wide; 0 takes the space that is left.
type Column struct {
	Name  string
	Width int
}

type Row struct {
	Cells []string
	IP    string // when it is one of the user's servers, the page links to it
	Copy  string
	Facts []Fact // everything about the row, shown when it is opened
}

// When shows a time in the user's own time zone.
func When(t time.Time) string { return t.Local().Format("2 Jan 15:04:05") }
