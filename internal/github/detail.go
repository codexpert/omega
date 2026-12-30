package github

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"
)

const commentFields = `comments(last:20){nodes{author{login} createdAt body}}`

const contextFields = `contexts(first:100,after:$after){pageInfo{hasNextPage endCursor} nodes{
__typename
... on CheckRun{name status conclusion detailsUrl}
... on StatusContext{context state targetUrl}}}`

const detailQuery = `query($id:ID!,$after:String){node(id:$id){
... on Issue{body ` + commentFields + `}
... on PullRequest{body mergeable ` + commentFields + `
reviews(last:20){nodes{author{login} createdAt submittedAt state body}}
commits(last:1){nodes{commit{oid statusCheckRollup{` + contextFields + `}}}}}}}`

// Later pages name the commit so a push mid-listing cannot mix two sets.
const checksQuery = `query($id:ID!,$oid:GitObjectID!,$after:String){node(id:$id){
... on PullRequest{repository{object(oid:$oid){... on Commit{statusCheckRollup{` + contextFields + `}}}}}}}`

type rawComment struct {
	Author      *actor
	CreatedAt   time.Time
	SubmittedAt time.Time
	State       string
	Body        string
}

type rollup struct {
	Contexts struct {
		PageInfo struct {
			HasNextPage bool
			EndCursor   string
		}
		Nodes []*struct {
			Typename   string `json:"__typename"`
			Name       string
			Status     string
			Conclusion string
			DetailsURL string
			Context    string
			State      string
			TargetURL  string
		}
	}
}

// Detail fetches what the list view leaves out. A non-nil error may come with
// a filled Detail when results are partial.
func (c *Client) Detail(ctx context.Context, it Item) (Detail, error) {
	var d Detail
	var out struct {
		Node *struct {
			Body      string
			Mergeable string
			Comments  struct{ Nodes []*rawComment }
			Reviews   struct{ Nodes []*rawComment }
			Commits   struct {
				Nodes []*struct {
					Commit struct {
						Oid               string
						StatusCheckRollup *rollup
					}
				}
			}
		}
	}
	var partial error
	read := func(query string, vars map[string]any, out any) error {
		err := c.read(ctx, query, vars, out)
		var pe *partialError
		if errors.As(err, &pe) {
			partial, err = pe, nil
		}
		return err
	}
	if err := read(detailQuery, map[string]any{"id": it.ID}, &out); err != nil {
		return d, err
	}
	n := out.Node
	if n == nil {
		return d, errors.Join(partial, errors.New("not found on GitHub; it may have been deleted, or you lost access"))
	}
	d.Body, d.Mergeable = block(n.Body), n.Mergeable
	for _, r := range slices.Concat(n.Comments.Nodes, n.Reviews.Nodes) {
		// PENDING is the viewer's own unsubmitted draft.
		if r == nil || r.State == "PENDING" {
			continue
		}
		at := r.SubmittedAt
		if at.IsZero() {
			at = r.CreatedAt
		}
		d.Comments = append(d.Comments, Comment{Author: r.Author.name(), At: at, Body: block(r.Body), Review: r.State})
	}
	slices.SortStableFunc(d.Comments, func(a, b Comment) int { return a.At.Compare(b.At) })
	d.Comments = d.Comments[max(len(d.Comments)-20, 0):]

	if len(n.Commits.Nodes) == 0 || n.Commits.Nodes[0] == nil {
		return d, partial
	}
	head := n.Commits.Nodes[0].Commit
	for r := head.StatusCheckRollup; r != nil; {
		for _, x := range r.Contexts.Nodes {
			if x == nil {
				continue
			}
			if x.Typename == "StatusContext" {
				d.Checks = append(d.Checks, Check{Name: line(x.Context), State: statusState(x.State), URL: line(x.TargetURL)})
			} else {
				d.Checks = append(d.Checks, Check{Name: line(x.Name), State: runState(x.Status, x.Conclusion), URL: line(x.DetailsURL)})
			}
		}
		page := r.Contexts.PageInfo
		if !page.HasNextPage {
			break
		}
		var next struct {
			Node *struct {
				Repository struct {
					Object *struct{ StatusCheckRollup *rollup }
				}
			}
		}
		err := read(checksQuery, map[string]any{"id": it.ID, "oid": head.Oid, "after": page.EndCursor}, &next)
		if err == nil && (next.Node == nil || next.Node.Repository.Object == nil) {
			err = errors.New("GitHub did not return all checks")
		}
		if err != nil {
			partial = &partialError{err}
			break
		}
		r = next.Node.Repository.Object.StatusCheckRollup
	}
	slices.SortStableFunc(d.Checks, func(a, b Check) int { return cmp.Compare(rank(a.State), rank(b.State)) })
	return d, partial
}

func runState(status, conclusion string) string {
	if status != "COMPLETED" {
		return "PENDING"
	}
	switch conclusion {
	case "SUCCESS", "NEUTRAL", "SKIPPED":
		return conclusion
	case "STALE", "":
		return "PENDING"
	}
	return "FAILURE"
}

func statusState(s string) string {
	switch s {
	case "SUCCESS":
		return s
	case "FAILURE", "ERROR":
		return "FAILURE"
	}
	return "PENDING"
}

func rank(state string) int {
	switch state {
	case "FAILURE":
		return 0
	case "PENDING":
		return 1
	}
	return 2
}
