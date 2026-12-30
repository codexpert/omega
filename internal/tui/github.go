package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/codexpert/omega/internal/github"
)

type githubTab struct {
	l      list
	issues bool
	mine   bool
}

func newGitHub() *githubTab                  { return &githubTab{l: newList()} }
func (g *githubTab) title() string           { return "GitHub" }
func (g *githubTab) field() *textinput.Model { return g.l.field() }
func (g *githubTab) hints() string {
	return "p PRs  i issues  m mine  enter open  o browser  a actions  y copy link  / filter (try: failing)"
}

func issueID(rows []github.Item) func(int) string {
	return func(i int) string { return rows[i].ID }
}

// words describes an item's state, for display and so the filter can find it.
func words(it github.Item) []string {
	var w []string
	if it.Draft {
		w = append(w, "draft")
	}
	switch it.Checks {
	case "SUCCESS":
		w = append(w, "passing")
	case "FAILURE", "ERROR":
		w = append(w, "failing")
	case "PENDING", "EXPECTED":
		w = append(w, "pending")
	}
	switch it.Review {
	case "APPROVED":
		w = append(w, "approved")
	case "CHANGES_REQUESTED":
		w = append(w, "changes")
	}
	return w
}

func (g *githubTab) rows(a *App) (out []github.Item) {
	src := a.prs.Items
	if g.issues {
		src = a.issues.Items
	}
	for _, it := range src {
		if g.mine && it.Author != a.viewer && !slices.Contains(it.Assignees, a.viewer) && !slices.Contains(it.Reviewers, a.viewer) {
			continue
		}
		if g.l.match(fmt.Sprintf("%s #%d %s %s %s %s", it.Repo, it.Number, it.Title, it.Author, strings.Join(it.Labels, " "), strings.Join(words(it), " "))) {
			out = append(out, it)
		}
	}
	return
}

func (g *githubTab) update(a *App, msg tea.Msg) tea.Cmd {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	rows := g.rows(a)
	if used, cmd := g.l.key(k, len(rows), a.h-7, issueID(rows)); used {
		return cmd
	}
	switch k.String() {
	case "p", "i":
		g.issues = k.String() == "i"
		g.l.to(0)
		return nil
	case "m":
		g.mine = !g.mine
		g.l.to(0)
		return nil
	}
	if len(rows) == 0 {
		return nil
	}
	if k.String() == "enter" {
		return push(newIssue(rows[g.l.cur]))
	}
	return a.issueKey(k, rows[g.l.cur])
}

func (a *App) issueKey(k tea.KeyPressMsg, it github.Item) tea.Cmd {
	switch k.String() {
	case "o":
		return openURL(it.URL)
	case "y":
		return copyText(it.URL)
	case "a":
		return a.issueMenu(it)
	}
	return nil
}

func (a *App) issueMenu(it github.Item) tea.Cmd {
	ref := fmt.Sprintf("%s#%d", it.Repo, it.Number)
	m := &menu{title: ref, choices: []choice{{"open in the browser", false, func() tea.Cmd { return openURL(it.URL) }}}}
	if a.b.Config.ReadOnly {
		return show(m)
	}
	do := func(action string, f func(context.Context) error) tea.Cmd {
		return a.perform(ref, action, "github", time.Minute, func(ctx context.Context) (string, error) { return "", f(ctx) })
	}
	title := clean(it.Title)
	m.choices = append(m.choices, choice{"comment", false, func() tea.Cmd {
		return show(newPrompt("Comment on "+ref, "Posted publicly to everyone who can see this repository.", "", func(s string) tea.Cmd {
			return do("comment", func(ctx context.Context) error { return a.b.GitHub.Comment(ctx, it, s) })
		}))
	}})
	if it.PR {
		if it.Author != a.viewer {
			m.choices = append(m.choices, choice{"approve", false, func() tea.Cmd {
				return show(newConfirm("Approve "+ref+"?", title, "", do("approve", func(ctx context.Context) error { return a.b.GitHub.Approve(ctx, it) })))
			}})
		}
		if it.CanWrite && !it.Draft {
			for _, how := range it.Methods {
				m.choices = append(m.choices, choice{how + " into " + clean(it.Base), true, func() tea.Cmd {
					body := title
					if failing(it) {
						body += "\n\nChecks are FAILING on this pull request."
					} else if it.Checks == "PENDING" || it.Checks == "EXPECTED" {
						body += "\n\nChecks have not finished yet."
					}
					if it.Review == "CHANGES_REQUESTED" {
						body += "\n\nA reviewer has requested changes."
					}
					return show(newConfirm(how+" "+ref+" into "+clean(it.Base)+"?", body, fmt.Sprint(it.Number),
						do(how, func(ctx context.Context) error { return a.b.GitHub.Merge(ctx, it, how) })))
				}})
			}
		}
	}
	if it.CanWrite || it.Author == a.viewer {
		m.choices = append(m.choices, choice{"close", true, func() tea.Cmd {
			return show(newConfirm("Close "+ref+"?", title, "", do("close", func(ctx context.Context) error { return a.b.GitHub.Close(ctx, it) })))
		}})
	}
	return show(m)
}

func (g *githubTab) view(a *App, w, h int) string {
	tab := func(on bool, s string) string {
		if on {
			return invert.Render(" " + s + " ")
		}
		return " " + s + " "
	}
	rows := g.rows(a)
	src := a.prs
	if g.issues {
		src = a.issues
	}
	head := " " + tab(!g.issues, fmt.Sprintf("PRs %d", a.prs.Total)) + tab(g.issues, fmt.Sprintf("Issues %d", a.issues.Total))
	if g.mine {
		head += accent.Render("  mine")
	}
	if len(rows) != src.Total {
		head += dim.Render(fmt.Sprintf("  showing %d", len(rows)))
	}
	if a.ghLoading {
		head += dim.Render("  refreshing")
	} else if !a.ghAt.IsZero() {
		head += dim.Render("  updated " + ago(a.ghAt) + " ago")
	}
	out := []string{head + "  " + g.l.filterLine()}
	if a.ghErr != "" {
		out = append(out, " "+red.Render(a.ghErr))
	}
	if len(rows) == 0 {
		msg := " Nothing matches."
		if a.ghLoading && len(src.Items) == 0 {
			msg = " Loading from GitHub..."
		}
		return strings.Join(append(out, "", msg), "\n")
	}
	repo := min(28, w/4)
	title := w - repo - 7 - 14 - 6
	if !g.issues {
		title -= 23
	}
	hd := " " + cell("REPO", repo) + " " + cell("#", 6) + " " + cell("TITLE", title) + " "
	if !g.issues {
		hd += cell("STATE", 22) + " "
	}
	out = append(out, dim.Render(cell(hd+cell("AUTHOR", 13)+" AGE", w)))
	from, to := g.l.window(len(rows), h-len(out), issueID(rows))
	for i := from; i < to; i++ {
		it := rows[i]
		l := " " + cyan.Render(cell(clean(shortRepo(it.Repo)), repo)) + " " + cell(fmt.Sprint(it.Number), 6) + " " + cell(clean(it.Title), title) + " "
		if !g.issues {
			l += cell(state(it), 22) + " "
		}
		out = append(out, row(w, i == g.l.cur, l+dim.Render(cell(clean(it.Author), 13)+" "+ago(it.Updated))))
	}
	return strings.Join(out, "\n")
}

func state(it github.Item) string {
	w := words(it)
	for i, s := range w {
		switch s {
		case "failing", "changes":
			w[i] = red.Render(s)
		case "passing", "approved":
			w[i] = green.Render(s)
		case "pending":
			w[i] = yellow.Render(s)
		default:
			w[i] = dim.Render(s)
		}
	}
	return strings.Join(w, " ")
}

type issueMsg struct {
	id  string
	d   github.Detail
	err error
}

// issuePage shows one issue or pull request.
type issuePage struct {
	it   github.Item
	d    github.Detail
	have bool
	err  error
	vp   viewport.Model
}

func newIssue(it github.Item) *issuePage { return &issuePage{it: it, vp: viewport.New()} }
func (p *issuePage) title() string {
	return fmt.Sprintf("%s#%d", shortRepo(p.it.Repo), p.it.Number)
}
func (p *issuePage) field() *textinput.Model { return nil }
func (p *issuePage) hints() string {
	return "up/down scroll  a actions  o browser  y copy link  esc back"
}

func (p *issuePage) load(a *App) tea.Cmd {
	it := p.it
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(a.ctx, 45*time.Second)
		defer cancel()
		d, err := a.b.GitHub.Detail(ctx, it)
		return issueMsg{it.ID, d, err}
	}
}

func (p *issuePage) update(a *App, msg tea.Msg) tea.Cmd {
	switch m := msg.(type) {
	case openedMsg:
		return p.load(a)
	case doneMsg:
		if m.refresh == "github" && m.err == nil {
			return p.load(a)
		}
	case githubMsg: // actions must see current checks and commits
		for _, it := range append(slices.Clone(a.prs.Items), a.issues.Items...) {
			if it.ID == p.it.ID {
				changed := !it.Updated.Equal(p.it.Updated) || it.Checks != p.it.Checks
				p.it = it
				if changed {
					return p.load(a)
				}
				break
			}
		}
	case issueMsg:
		if m.id == p.it.ID {
			p.d, p.err = m.d, m.err
			p.have = m.err == nil || m.d.Mergeable != "" || m.d.Body != "" || len(m.d.Comments) > 0
		}
	case tea.KeyPressMsg:
		if m.String() == "r" {
			return tea.Batch(p.load(a), a.loadGitHub())
		}
		if cmd := a.issueKey(m, p.it); cmd != nil {
			return cmd
		}
		var cmd tea.Cmd
		p.vp, cmd = p.vp.Update(m)
		return cmd
	}
	return nil
}

func (p *issuePage) view(_ *App, w, h int) string {
	p.vp.SetWidth(w)
	p.vp.SetHeight(h)
	p.vp.SetContent(p.text(w - 2))
	return p.vp.View()
}

func (p *issuePage) text(w int) string {
	it := p.it
	w = min(w, 110)
	var b strings.Builder
	line := func(s string) { b.WriteString(" " + strings.ReplaceAll(s, "\n", "\n ") + "\n") }
	line(bold.Render(ansi.Wrap(clean(it.Title), w, "")))
	meta := clean(fmt.Sprintf("%s  ·  by %s  ·  opened %s ago  ·  updated %s ago", it.Repo, it.Author, ago(it.Created), ago(it.Updated)))
	line(dim.Render(meta))
	if it.PR {
		s := fmt.Sprintf("%s → %s  +%d −%d  ", clean(it.Head), clean(it.Base), it.Additions, it.Deletions) + state(it)
		if p.d.Mergeable == "CONFLICTING" {
			s += " " + red.Render("has conflicts")
		}
		line(s)
	}
	if len(it.Labels) > 0 {
		line(cyan.Render(clean(strings.Join(it.Labels, "  "))))
	}
	if len(it.Assignees) > 0 {
		line(dim.Render("assigned to " + clean(strings.Join(it.Assignees, ", "))))
	}
	line("")
	if p.err != nil {
		line(red.Render(clean(p.err.Error())) + dim.Render("   r try again"))
		line("")
	}
	if !p.have && p.err != nil {
		return b.String()
	}
	if !p.have {
		line(dim.Render("Loading..."))
		return b.String()
	}
	if n := len(p.d.Checks); n > 0 {
		line(accent.Render("Checks"))
		pass := 0
		for _, c := range p.d.Checks {
			switch c.State {
			case "SUCCESS", "SKIPPED", "NEUTRAL":
				pass++
			case "FAILURE", "ERROR", "TIMED_OUT", "CANCELLED", "ACTION_REQUIRED", "STARTUP_FAILURE":
				line(red.Render("✗ ") + clean(c.Name) + dim.Render("  "+strings.ToLower(clean(c.State))))
			default:
				line(yellow.Render("… ") + clean(c.Name) + dim.Render("  "+strings.ToLower(clean(c.State))))
			}
		}
		if pass > 0 {
			line(green.Render("✓ ") + fmt.Sprintf("%d of %d passed or skipped", pass, n))
		}
		line("")
	}
	body := strings.TrimSpace(cleanBlock(p.d.Body))
	if body == "" {
		body = dim.Render("No description.")
	}
	line(ansi.Wrap(body, w, ""))
	for _, c := range p.d.Comments {
		line("")
		head := accent.Render(clean(c.Author)) + dim.Render("  "+ago(c.At)+" ago")
		if c.Review != "" {
			head += "  " + yellow.Render(strings.ToLower(strings.ReplaceAll(c.Review, "_", " ")))
		}
		line(head)
		if t := strings.TrimSpace(cleanBlock(c.Body)); t != "" {
			line(ansi.Wrap(t, w, ""))
		}
	}
	return b.String()
}
