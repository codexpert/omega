// Package github reads issues and pull requests across several organisations.
package github

import "time"

type Item struct {
	ID        string
	PR        bool
	Number    int
	Title     string
	Repo      string // owner/name
	URL       string
	Author    string
	Labels    []string
	Assignees []string
	Created   time.Time
	Updated   time.Time
	Comments  int

	// Pull requests only.
	Draft     bool
	Review    string   // "", APPROVED, CHANGES_REQUESTED, REVIEW_REQUIRED
	Checks    string   // "", SUCCESS, FAILURE, ERROR, PENDING, EXPECTED
	Reviewers []string // logins asked to review
	HeadSHA   string
	Head      string // branch
	Base      string
	Additions int
	Deletions int
	Methods   []string // merge methods the repo allows: squash, merge, rebase
	CanWrite  bool     // viewer has write, maintain or admin
}

type Comment struct {
	Author string
	At     time.Time
	Body   string
	Review string // review state, "" for a plain comment
}

type Check struct {
	Name  string
	State string // SUCCESS, FAILURE, PENDING, SKIPPED, NEUTRAL...
	URL   string
}

type Detail struct {
	Body      string
	Comments  []Comment // oldest first, last 20
	Checks    []Check   // failing first
	Mergeable string    // MERGEABLE, CONFLICTING, UNKNOWN
}

// List is the result of one search.
type List struct {
	Items []Item
	Total int // matches on GitHub, which may exceed len(Items)
}
