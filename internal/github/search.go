package github

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	pageSize  = 100
	minPage   = 10
	maxSearch = 1000 // GitHub returns no more than this from one search.
)

var orgName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)

const itemFields = `id number title url createdAt updatedAt
author{login} repository{nameWithOwner viewerPermission mergeCommitAllowed squashMergeAllowed rebaseMergeAllowed}
labels(first:20){nodes{name}} assignees(first:10){nodes{login}} comments{totalCount}`

const searchQuery = `query($q:String!,$n:Int!,$after:String){
search(query:$q,type:ISSUE_ADVANCED,first:$n,after:$after){
issueCount pageInfo{hasNextPage endCursor}
nodes{
... on Issue{` + itemFields + `}
... on PullRequest{` + itemFields + `
isDraft reviewDecision headRefOid headRefName baseRefName additions deletions
reviewRequests(first:20){nodes{requestedReviewer{... on User{login} ... on Bot{login} ... on Mannequin{login} ... on Team{combinedSlug}}}}
commits(last:1){nodes{commit{statusCheckRollup{state}}}}
}}}
rateLimit{cost remaining}}`

type actor struct{ Login string }

// name is the login; GitHub sends null for deleted accounts.
func (a *actor) name() string {
	if a == nil || a.Login == "" {
		return "ghost"
	}
	return line(a.Login)
}

type node struct {
	ID         string
	Number     int
	Title      string
	URL        string
	CreatedAt  time.Time
	UpdatedAt  time.Time
	Author     *actor
	Repository struct {
		NameWithOwner      string
		ViewerPermission   string
		MergeCommitAllowed bool
		SquashMergeAllowed bool
		RebaseMergeAllowed bool
	}
	Labels    struct{ Nodes []*struct{ Name string } }
	Assignees struct{ Nodes []*actor }
	Comments  struct{ TotalCount int }

	IsDraft        bool
	ReviewDecision string
	HeadRefOid     string
	HeadRefName    string
	BaseRefName    string
	Additions      int
	Deletions      int
	ReviewRequests struct {
		Nodes []*struct {
			RequestedReviewer *struct{ Login, CombinedSlug string }
		}
	}
	Commits struct {
		Nodes []*struct {
			Commit struct {
				StatusCheckRollup *struct{ State string }
			}
		}
	}
}

// PullRequests lists open pull requests in the organisations, most recently
// updated first. A non-nil error may come with items when results are partial.
func (c *Client) PullRequests(ctx context.Context, orgs []string) (List, error) {
	return c.search(ctx, orgs, true)
}

// Issues is PullRequests for issues.
func (c *Client) Issues(ctx context.Context, orgs []string) (List, error) {
	return c.search(ctx, orgs, false)
}

func searchString(orgs []string, pr bool) (string, error) {
	// With no org qualifier the search would cover all of GitHub.
	if len(orgs) == 0 {
		return "", errors.New("no GitHub organisations configured")
	}
	quals := make([]string, len(orgs))
	for i, o := range orgs {
		if !orgName.MatchString(o) {
			return "", fmt.Errorf("invalid GitHub organisation name %q", o)
		}
		quals[i] = "org:" + o
	}
	kind := "issue"
	if pr {
		kind = "pr"
	}
	// Advanced search ANDs bare qualifiers, so the OR must be explicit.
	return "(" + strings.Join(quals, " OR ") + ") is:open is:" + kind + " archived:false sort:updated-desc", nil
}

func (c *Client) search(ctx context.Context, orgs []string, pr bool) (List, error) {
	var list List
	q, err := searchString(orgs, pr)
	if err != nil {
		return list, err
	}
	var partial error
	seen := map[string]bool{}
	after := any(nil)
	for size, fetched := pageSize, 0; fetched < maxSearch; {
		var out struct {
			Search *struct {
				IssueCount int
				PageInfo   struct {
					HasNextPage bool
					EndCursor   string
				}
				Nodes []*node
			}
		}
		n := min(size, maxSearch-fetched)
		err := c.query(ctx, searchQuery, map[string]any{"q": q, "n": n, "after": after}, &out)
		if errors.Is(err, errBusy) && size/2 >= minPage {
			size /= 2
			continue
		}
		var pe *partialError
		if errors.As(err, &pe) {
			partial, err = pe, nil
		}
		if err == nil && out.Search == nil {
			err = errors.Join(partial, errors.New("GitHub returned no search results"))
		}
		if err != nil {
			return list, err
		}
		list.Total = out.Search.IssueCount
		fetched += len(out.Search.Nodes)
		for _, nd := range out.Search.Nodes {
			// An item updated mid-listing can appear on two pages.
			if nd == nil || nd.ID == "" || seen[nd.ID] {
				continue
			}
			seen[nd.ID] = true
			list.Items = append(list.Items, nd.item(pr))
		}
		if !out.Search.PageInfo.HasNextPage || len(out.Search.Nodes) == 0 {
			break
		}
		after = out.Search.PageInfo.EndCursor
	}
	return list, partial
}

func (n *node) item(pr bool) Item {
	r := n.Repository
	it := Item{
		ID: n.ID, PR: pr, Number: n.Number, Title: line(n.Title),
		Repo: line(r.NameWithOwner), URL: line(n.URL), Author: n.Author.name(),
		Created: n.CreatedAt, Updated: n.UpdatedAt, Comments: n.Comments.TotalCount,
		CanWrite: slices.Contains([]string{"ADMIN", "MAINTAIN", "WRITE"}, r.ViewerPermission),
	}
	for _, l := range n.Labels.Nodes {
		if l != nil {
			it.Labels = append(it.Labels, line(l.Name))
		}
	}
	for _, a := range n.Assignees.Nodes {
		if a != nil {
			it.Assignees = append(it.Assignees, a.name())
		}
	}
	if !pr {
		return it
	}
	it.Draft, it.Review = n.IsDraft, n.ReviewDecision
	it.HeadSHA, it.Head, it.Base = n.HeadRefOid, line(n.HeadRefName), line(n.BaseRefName)
	it.Additions, it.Deletions = n.Additions, n.Deletions
	for _, rr := range n.ReviewRequests.Nodes {
		if rr == nil || rr.RequestedReviewer == nil {
			continue
		}
		if who := rr.RequestedReviewer.Login + rr.RequestedReviewer.CombinedSlug; who != "" {
			it.Reviewers = append(it.Reviewers, line(who))
		}
	}
	if c := n.Commits.Nodes; len(c) > 0 && c[0] != nil && c[0].Commit.StatusCheckRollup != nil {
		it.Checks = c[0].Commit.StatusCheckRollup.State
	}
	for _, m := range []struct {
		name string
		ok   bool
	}{{"squash", r.SquashMergeAllowed}, {"merge", r.MergeCommitAllowed}, {"rebase", r.RebaseMergeAllowed}} {
		if m.ok {
			it.Methods = append(it.Methods, m.name)
		}
	}
	return it
}
