package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

var errChanged = errors.New("the pull request has new commits since you loaded it; refresh and review them first")

// Approve approves the commit that was displayed, and refuses if the pull
// request has moved on.
func (c *Client) Approve(ctx context.Context, it Item) error {
	if err := needPR(it); err != nil {
		return err
	}
	var out struct{ Node *struct{ HeadRefOid string } }
	if err := c.read(ctx, `query($id:ID!){node(id:$id){... on PullRequest{headRefOid}}}`, map[string]any{"id": it.ID}, &out); err != nil {
		return err
	}
	if out.Node == nil || out.Node.HeadRefOid != it.HeadSHA {
		return errChanged
	}
	return c.mutate(ctx, "addPullRequestReview", "AddPullRequestReviewInput",
		map[string]any{"pullRequestId": it.ID, "event": "APPROVE", "commitOID": it.HeadSHA})
}

// Merge merges with "squash", "merge" or "rebase". GitHub refuses it if the head
// is no longer it.HeadSHA.
func (c *Client) Merge(ctx context.Context, it Item, method string) error {
	if err := needPR(it); err != nil {
		return err
	}
	if !slices.Contains([]string{"squash", "merge", "rebase"}, method) {
		return fmt.Errorf("unknown merge method %q", method)
	}
	if len(it.Methods) > 0 && !slices.Contains(it.Methods, method) {
		return fmt.Errorf("this repository does not allow %s merges", method)
	}
	err := c.mutate(ctx, "mergePullRequest", "MergePullRequestInput",
		map[string]any{"pullRequestId": it.ID, "expectedHeadOid": it.HeadSHA, "mergeMethod": strings.ToUpper(method)})
	if err != nil {
		m := strings.ToLower(err.Error())
		if strings.Contains(m, "head branch was modified") || strings.Contains(m, "expected head") {
			return errChanged
		}
	}
	return err
}

// Close closes an issue or pull request.
func (c *Client) Close(ctx context.Context, it Item) error {
	if it.PR {
		return c.mutate(ctx, "closePullRequest", "ClosePullRequestInput", map[string]any{"pullRequestId": it.ID})
	}
	return c.mutate(ctx, "closeIssue", "CloseIssueInput", map[string]any{"issueId": it.ID})
}

// Reopen reopens a closed issue or pull request.
func (c *Client) Reopen(ctx context.Context, it Item) error {
	if it.PR {
		return c.mutate(ctx, "reopenPullRequest", "ReopenPullRequestInput", map[string]any{"pullRequestId": it.ID})
	}
	return c.mutate(ctx, "reopenIssue", "ReopenIssueInput", map[string]any{"issueId": it.ID})
}

// Comment posts body on an issue or pull request.
func (c *Client) Comment(ctx context.Context, it Item, body string) error {
	if strings.TrimSpace(body) == "" {
		return errors.New("comment is empty")
	}
	return c.mutate(ctx, "addComment", "AddCommentInput", map[string]any{"subjectId": it.ID, "body": body})
}

func needPR(it Item) error {
	if !it.PR {
		return errors.New("not a pull request")
	}
	if it.HeadSHA == "" {
		return errors.New("head commit unknown; refresh the list first")
	}
	return nil
}

// mutate sends one mutation, once.
func (c *Client) mutate(ctx context.Context, name, inputType string, input map[string]any) error {
	query := fmt.Sprintf("mutation($input:%s!){%s(input:$input){clientMutationId}}", inputType, name)
	var out map[string]json.RawMessage
	err := c.send(ctx, query, map[string]any{"input": input}, &out)
	done := len(out[name]) > 0 && string(out[name]) != "null"
	var pe *partialError
	switch {
	case done && (err == nil || errors.As(err, &pe)):
		return nil
	case errors.As(err, &pe):
		return pe.err
	case err == nil:
		return errors.New("GitHub did not confirm the change; refresh before trying again")
	case errors.Is(err, errBusy) || ctx.Err() != nil || isTransport(err):
		return fmt.Errorf("no confirmation from GitHub, the change may still have happened; refresh before trying again: %w", err)
	}
	return err
}
