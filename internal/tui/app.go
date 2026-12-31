// Package tui is Omega's terminal interface.
package tui

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/codexpert/omega/internal/config"
	"github.com/codexpert/omega/internal/github"
	"github.com/codexpert/omega/internal/infra"
	"github.com/codexpert/omega/internal/inspect"
	"github.com/codexpert/omega/internal/services"
	"github.com/codexpert/omega/internal/sshx"
	"github.com/codexpert/omega/internal/store"
)

// Backend is everything the interface can do to the outside world.
type Backend struct {
	Config config.Config
	Store  *store.Store

	Servers  func(context.Context) ([]infra.Server, []error)
	Powers   func(infra.Server) []infra.Power // none: no provider API, or not allowed
	Power    func(context.Context, infra.Server, infra.Power) error
	RebootOS func(context.Context, sshx.Target) error

	Metrics         func(context.Context, sshx.Target) (inspect.Metrics, error)
	Details         func(context.Context, sshx.Target) (inspect.Details, error)
	Follow          func(context.Context, sshx.Target, inspect.LogSource) (<-chan string, func() error, error)
	ServiceAction   func(ctx context.Context, t sshx.Target, unit, verb string) (string, error)
	ContainerAction func(ctx context.Context, t sshx.Target, c inspect.Container, verb string) (string, error)
	Command         func(ctx context.Context, t sshx.Target, line string) (string, error)
	Shell           func(sshx.Target) (*exec.Cmd, error)

	GitHub   GitHub
	Services []services.Service
	// UpdateAvailable looks for a newer Omega; nil when that cannot be told.
	UpdateAvailable func(context.Context) (bool, error)
	// Warnings found while starting, such as an account with no saved token.
	Warnings []string
}

type GitHub interface {
	Viewer(context.Context) (string, error)
	PullRequests(context.Context, []string) (github.List, error)
	Issues(context.Context, []string) (github.List, error)
	Detail(context.Context, github.Item) (github.Detail, error)
	Approve(context.Context, github.Item) error
	Merge(context.Context, github.Item, string) error
	Close(context.Context, github.Item) error
	Comment(context.Context, github.Item, string) error
}

// screen is a tab, or a page opened on top of one.
type screen interface {
	title() string
	update(*App, tea.Msg) tea.Cmd
	view(a *App, w, h int) string
	hints() string
	field() *textinput.Model // the text field that has the keyboard, if any
}

// closer is a screen that must release something when it is closed.
type closer interface{ close() }

// health is the latest known state of one server.
type health struct {
	m        inspect.Metrics
	have     bool
	err      error
	inflight bool
	paused   bool // stopped retrying until the user acts
	fails    int
	next     time.Time
	cpu      []float64
}

type App struct {
	b      Backend
	ctx    context.Context
	cancel context.CancelFunc

	w, h  int
	tab   int
	tabs  []screen
	stack []screen
	modal modal

	toast    string
	toastBad bool
	toastSeq int
	running  map[int]startMsg // actions in progress
	runSeq   int
	quitting bool // the "quit now?" question is open

	servers        []infra.Server
	serversAt      time.Time
	serversTried   time.Time
	serversLoading bool
	serversAgain   bool // asked to reload while already loading
	serverErrs     []string
	health         map[string]*health

	prs, issues github.List
	ghAt        time.Time
	ghTried     time.Time
	ghLoading   bool
	ghAgain     bool
	ghErr       string
	viewer      string

	items      []services.Item
	itemsAt    time.Time
	itemsTried time.Time
	itemsBusy  bool
	itemsAgain bool
	itemErrs   []string

	load []load // the last hour, oldest first

	update      bool // a newer Omega exists
	updateTried time.Time
}

type (
	tickMsg    time.Time
	serversMsg struct {
		list []infra.Server
		errs []string
	}
	metricsMsg struct {
		id  string
		m   inspect.Metrics
		err error
	}
	githubMsg struct {
		prs, issues *github.List
		viewer      string
		err         string
	}
	itemsMsg struct {
		items  []services.Item
		failed map[string]bool // accounts whose old items are kept
		errs   []string
	}
	toastMsg struct {
		text string
		bad  bool
	}
	updateMsg bool
	toastEnd  int
	modalMsg  struct{ m modal }
	pushMsg   struct{ s screen }
	quitMsg   struct{}
	doneMsg   struct {
		id                           int
		target, action, refresh, out string
		err                          error
	}
	shellMsg struct {
		id  string
		err error
	}
)

func New(b Backend) *App {
	ctx, cancel := context.WithCancel(context.Background())
	a := &App{b: b, ctx: ctx, cancel: cancel, w: 100, h: 30, health: map[string]*health{}, running: map[int]startMsg{}}
	a.tabs = []screen{newOverview(), newServers(), newGitHub(), newServices(), newActivity()}
	a.serversAt = b.Store.Load("servers", &a.servers)
	if b.GitHub != nil {
		a.ghAt = b.Store.Load("prs", &a.prs)
		b.Store.Load("issues", &a.issues)
		b.Store.Load("viewer", &a.viewer)
	}
	b.Store.Load("load", &a.load)
	a.itemsAt = b.Store.Load("services", &a.items)
	a.items = slices.DeleteFunc(a.items, func(it services.Item) bool { return a.service(it) == nil })
	return a
}

func (a *App) Init() tea.Cmd {
	return tea.Batch(a.loadServers(), a.loadGitHub(), a.loadItems(), a.checkUpdate(), tick())
}

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func say(format string, args ...any) tea.Cmd {
	return func() tea.Msg { return toastMsg{text: fmt.Sprintf(format, args...)} }
}

func warn(format string, args ...any) tea.Cmd {
	return func() tea.Msg { return toastMsg{fmt.Sprintf(format, args...), true} }
}

func show(m modal) tea.Cmd  { return func() tea.Msg { return modalMsg{m} } }
func push(s screen) tea.Cmd { return func() tea.Msg { return pushMsg{s} } }

// --- loading ---------------------------------------------------------------

func (a *App) loadServers() tea.Cmd {
	if a.serversLoading {
		a.serversAgain = true
		return nil
	}
	a.serversLoading, a.serversTried = true, time.Now()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(a.ctx, time.Minute)
		defer cancel()
		list, errs := a.b.Servers(ctx)
		m := serversMsg{list: list}
		for _, e := range errs {
			m.errs = append(m.errs, clean(e.Error()))
		}
		return m
	}
}

func (a *App) loadGitHub() tea.Cmd {
	if a.b.GitHub == nil || len(a.b.Config.GitHub.Orgs) == 0 {
		return nil
	}
	if a.ghLoading {
		a.ghAgain = true
		return nil
	}
	a.ghLoading, a.ghTried = true, time.Now()
	viewer, orgs := a.viewer, a.b.Config.GitHub.Orgs
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(a.ctx, 2*time.Minute)
		defer cancel()
		m := githubMsg{viewer: viewer}
		var wg sync.WaitGroup
		var perr, ierr, verr error
		wg.Go(func() {
			l, err := a.b.GitHub.PullRequests(ctx, orgs)
			if perr = err; err == nil || len(l.Items) > 0 { // may be partial
				m.prs = &l
			}
		})
		wg.Go(func() {
			l, err := a.b.GitHub.Issues(ctx, orgs)
			if ierr = err; err == nil || len(l.Items) > 0 { // may be partial
				m.issues = &l
			}
		})
		if viewer == "" {
			wg.Go(func() { m.viewer, verr = a.b.GitHub.Viewer(ctx) })
		}
		wg.Wait()
		for _, e := range []error{perr, ierr, verr} {
			if e != nil {
				m.err = clean(e.Error())
				break
			}
		}
		return m
	}
}

func (a *App) loadItems() tea.Cmd {
	if len(a.b.Services) == 0 {
		return nil
	}
	if a.itemsBusy {
		a.itemsAgain = true
		return nil
	}
	a.itemsBusy, a.itemsTried = true, time.Now()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(a.ctx, 90*time.Second)
		defer cancel()
		m := itemsMsg{failed: map[string]bool{}}
		var mu sync.Mutex
		var wg sync.WaitGroup
		for _, s := range a.b.Services {
			wg.Go(func() {
				l, err := s.List(ctx)
				mu.Lock()
				defer mu.Unlock()
				m.items = append(m.items, l...)
				if err != nil {
					m.failed[s.Account()] = true
					m.errs = append(m.errs, clean(s.Account()+": "+err.Error()))
				}
			})
		}
		wg.Wait()
		return m
	}
}

// checkUpdate looks for a newer Omega. Failures are left alone: being offline
// is not worth a message here, and "omega update" explains them.
func (a *App) checkUpdate() tea.Cmd {
	a.updateTried = time.Now()
	if a.b.UpdateAvailable == nil {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
		defer cancel()
		if found, err := a.b.UpdateAvailable(ctx); err == nil {
			return updateMsg(found)
		}
		return nil
	}
}

const maxPolls = 10

// poll starts metric checks that are due.
func (a *App) poll(now time.Time) tea.Cmd {
	busy := 0
	for _, h := range a.health {
		if h.inflight {
			busy++
		}
	}
	var cmds []tea.Cmd
	for _, s := range a.servers {
		h := a.healthOf(s.ID)
		if busy >= maxPolls {
			break
		}
		if h.inflight || h.paused || now.Before(h.next) || s.Status == infra.Stopped {
			continue
		}
		h.inflight = true
		busy++
		cmds = append(cmds, func() tea.Msg {
			ctx, cancel := context.WithTimeout(a.ctx, 25*time.Second)
			defer cancel()
			m, err := a.b.Metrics(ctx, s.SSH)
			return metricsMsg{s.ID, m, err}
		})
	}
	return tea.Batch(cmds...)
}

func (a *App) healthOf(id string) *health {
	h := a.health[id]
	if h == nil {
		h = &health{}
		a.health[id] = h
	}
	return h
}

func (a *App) gotMetrics(m metricsMsg) {
	h := a.healthOf(m.id)
	h.inflight = false
	h.err = m.err
	every := a.b.Config.Refresh.Metrics
	if m.err == nil {
		h.m, h.have, h.fails, h.paused = m.m, true, 0, false
		h.cpu = append(h.cpu, m.m.CPUPercent)
		if len(h.cpu) > 240 {
			h.cpu = h.cpu[1:]
		}
		h.next = time.Now().Add(every)
		return
	}
	var e *sshx.Error
	if errors.As(m.err, &e) && (e.Kind == sshx.Auth || e.Kind == sshx.HostKey) {
		h.paused = true // repeated bad logins could get this address banned
		return
	}
	h.fails++
	h.next = time.Now().Add(min(10*time.Minute, max(every, 30*time.Second)<<min(h.fails-1, 5)))
}

func (a *App) wake(id string) {
	h := a.healthOf(id)
	h.paused, h.fails, h.next = false, 0, time.Time{}
}

func (a *App) server(id string) (infra.Server, bool) {
	for _, s := range a.servers {
		if s.ID == id {
			return s, true
		}
	}
	return infra.Server{}, false
}

// --- actions ---------------------------------------------------------------

// perform runs something that changes the outside world, and records it.
// refresh names what to reload afterwards: "servers", "github", "services" or "".
func (a *App) perform(target, action, refresh string, limit time.Duration, f func(context.Context) (string, error)) tea.Cmd {
	if a.b.Config.ReadOnly {
		return warn("read_only is on in the config, so nothing was changed")
	}
	return func() tea.Msg {
		return startMsg{0, target, action, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), limit)
			defer cancel()
			out, err := f(ctx)
			if err != nil && ctx.Err() != nil {
				err = errors.New("no answer in time; it may still be running, so check before trying again")
			}
			e := store.Event{At: time.Now(), Target: target, Action: action}
			if err != nil {
				e.Error = clean(err.Error())
			}
			if aerr := a.b.Store.Audit(e); aerr != nil && err == nil {
				err = fmt.Errorf("done, but the audit log could not be written: %w", aerr)
			}
			return doneMsg{0, target, action, refresh, out, err}
		}}
	}
}

type startMsg struct {
	id             int
	target, action string
	run            tea.Cmd
}

func (a *App) shell(s infra.Server) tea.Cmd {
	c, err := a.b.Shell(s.SSH)
	if err != nil {
		return warn("%v", err)
	}
	// Keep a failed login on screen until it has been read.
	w := exec.Command("sh", append([]string{"-c",
		`"$@"; r=$?; if [ $r -eq 255 ]; then printf '\nCould not connect. Press Enter to return to Omega. '; read -r _; fi; exit $r`,
		"omega"}, c.Args...)...)
	return tea.ExecProcess(w, func(err error) tea.Msg { return shellMsg{s.ID, err} })
}

func openURL(u string) tea.Cmd {
	if !strings.HasPrefix(u, "https://") {
		return warn("no web page for this")
	}
	return func() tea.Msg {
		name := "xdg-open"
		if runtime.GOOS == "darwin" {
			name = "open"
		}
		if err := exec.Command(name, u).Run(); err != nil {
			return toastMsg{"could not open the browser: " + err.Error(), true}
		}
		return toastMsg{text: "opened " + u}
	}
}

func copyText(s string) tea.Cmd {
	if s == "" {
		return warn("nothing to copy")
	}
	return tea.Batch(tea.SetClipboard(s), say("copied %s", s))
}

// --- update ----------------------------------------------------------------

func (a *App) top() screen {
	if n := len(a.stack); n > 0 {
		return a.stack[n-1]
	}
	return a.tabs[a.tab]
}

func (a *App) pop() {
	n := len(a.stack) - 1
	if c, ok := a.stack[n].(closer); ok {
		c.close()
	}
	a.stack = a.stack[:n]
}

// askQuit quits, but asks first while an action is running. Asking again
// (ctrl+c twice) quits anyway.
func (a *App) askQuit() tea.Cmd {
	if len(a.running) == 0 || a.quitting {
		return a.quit()
	}
	a.quitting = true
	a.modal = newConfirm("Quit now?", plural(len(a.running), "action")+" still running. Quitting may interrupt it, and you will not see its result.", "",
		func() tea.Msg { return quitMsg{} })
	return nil
}

func (a *App) quit() tea.Cmd {
	for _, r := range a.running {
		_ = a.b.Store.Audit(store.Event{At: time.Now(), Target: r.target, Action: r.action, Error: "Omega closed before this finished; result unknown"})
	}
	for len(a.stack) > 0 {
		a.pop()
	}
	a.cancel()
	return tea.Quit
}

func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) { return a, a.handle(msg) }

func (a *App) handle(msg tea.Msg) tea.Cmd {
	switch m := msg.(type) {
	case tea.WindowSizeMsg:
		a.w, a.h = m.Width, m.Height
		return nil
	case tea.KeyPressMsg:
		return a.key(m)
	case tea.PasteMsg:
		// Only a text field may receive a paste: anywhere else its characters
		// would act as shortcuts, or answer "y" to a question.
		f := a.top().field()
		if a.modal != nil {
			f = a.modal.field()
		}
		if f == nil {
			return nil
		}
		var cmd tea.Cmd
		*f, cmd = f.Update(tea.PasteMsg{Content: clean(m.Content)})
		return cmd
	case tickMsg:
		now := time.Time(m)
		a.sampleLoad(now)
		cmds := []tea.Cmd{tick(), a.poll(now), a.top().update(a, msg)}
		if now.Sub(a.serversTried) > a.b.Config.Refresh.Servers {
			cmds = append(cmds, a.loadServers())
		}
		if now.Sub(a.ghTried) > a.b.Config.Refresh.GitHub {
			cmds = append(cmds, a.loadGitHub())
		}
		if now.Sub(a.itemsTried) > 10*time.Minute {
			cmds = append(cmds, a.loadItems())
		}
		if now.Sub(a.updateTried) > time.Hour {
			cmds = append(cmds, a.checkUpdate())
		}
		return tea.Batch(cmds...)
	case updateMsg:
		a.update = bool(m)
		return nil
	case serversMsg:
		a.gotServers(m)
		if a.serversAgain {
			a.serversAgain = false
			return tea.Batch(a.loadServers(), a.poll(time.Now()))
		}
		return a.poll(time.Now())
	case metricsMsg:
		a.gotMetrics(m)
		return nil
	case githubMsg:
		a.ghLoading, a.ghErr, a.viewer = false, m.err, m.viewer
		if m.err == "" {
			a.ghAt = time.Now()
		}
		if m.prs != nil {
			a.prs = *m.prs
			_ = a.b.Store.Save("prs", a.prs)
		}
		if m.issues != nil {
			a.issues = *m.issues
			_ = a.b.Store.Save("issues", a.issues)
		}
		_ = a.b.Store.Save("viewer", a.viewer)
		cmds := []tea.Cmd{a.tell(m)}
		if a.ghAgain {
			a.ghAgain = false
			cmds = append(cmds, a.loadGitHub())
		}
		return tea.Batch(cmds...)
	case itemsMsg:
		a.gotItems(m)
		cmds := []tea.Cmd{a.tell(m)}
		if a.itemsAgain {
			a.itemsAgain = false
			cmds = append(cmds, a.loadItems())
		}
		return tea.Batch(cmds...)
	case toastMsg:
		return a.setToast(clean(m.text), m.bad)
	case toastEnd:
		if int(m) == a.toastSeq {
			a.toast = ""
		}
		return nil
	case modalMsg:
		a.modal = m.m
		return nil
	case pushMsg:
		a.stack = append(a.stack, m.s)
		return m.s.update(a, openedMsg{})
	case startMsg:
		a.runSeq++
		m.id = a.runSeq
		a.running[m.id] = m
		return tea.Batch(a.setToast(m.action+": "+m.target+"...", false), func() tea.Msg {
			switch d := m.run().(type) {
			case doneMsg:
				d.id = m.id
				return d
			case ranMsg:
				d.doneMsg.id = m.id
				return d
			}
			return nil
		})
	case ranMsg:
		return tea.Batch(a.tell(m), a.handle(m.doneMsg))
	case quitMsg:
		return a.quit()
	case doneMsg:
		delete(a.running, m.id)
		cmds := []tea.Cmd{a.tell(m)}
		switch m.refresh {
		case "servers":
			for _, s := range a.servers {
				if s.Name == m.target {
					a.wake(s.ID)
				}
			}
			cmds = append(cmds, a.loadServers())
		case "github":
			cmds = append(cmds, a.loadGitHub())
		case "services":
			cmds = append(cmds, a.loadItems())
		}
		if m.err != nil {
			cmds = append(cmds, a.setToast(clean(fmt.Sprintf("%s: %s failed: %v", m.target, m.action, m.err)), true))
			if m.out != "" && !strings.HasPrefix(m.action, "run: ") {
				cmds = append(cmds, push(&outputPage{m.target + ": " + m.action, m.err.Error() + "\n\n" + m.out, viewport.New()}))
			}
		} else {
			cmds = append(cmds, a.setToast(fmt.Sprintf("%s: %s done", m.target, m.action), false))
		}
		return tea.Batch(cmds...)
	case shellMsg:
		a.wake(m.id)
		return tea.Batch(a.tell(m), a.poll(time.Now()))
	}
	return a.tell(msg)
}

// tell passes a result to every open page; each ignores what is not its own.
func (a *App) tell(msg tea.Msg) tea.Cmd {
	var cmds []tea.Cmd
	for _, s := range a.stack {
		cmds = append(cmds, s.update(a, msg))
	}
	return tea.Batch(cmds...)
}

type openedMsg struct{}

func (a *App) gotServers(m serversMsg) {
	a.serversLoading, a.serverErrs = false, m.errs
	if len(m.errs) == 0 {
		a.serversAt = time.Now()
	}
	a.servers = m.list
	_ = a.b.Store.Save("servers", a.servers)
	live := map[string]bool{}
	for _, s := range a.servers {
		live[s.ID] = true
	}
	for id := range a.health {
		if !live[id] {
			delete(a.health, id)
		}
	}
}

func (a *App) gotItems(m itemsMsg) {
	a.itemsBusy, a.itemErrs = false, m.errs
	a.itemsAt = time.Now()
	have := map[string]bool{}
	for i := range m.items {
		have[itemID(m.items)(i)] = true
	}
	for i, it := range a.items {
		if m.failed[it.Account] && !have[itemID(a.items)(i)] {
			m.items = append(m.items, it)
		}
	}
	a.items = m.items
	sortItems(a.items)
	_ = a.b.Store.Save("services", a.items)
}

func (a *App) setToast(s string, bad bool) tea.Cmd {
	a.toastSeq++
	a.toast, a.toastBad = s, bad
	seq, d := a.toastSeq, 5*time.Second
	if bad {
		d = 12 * time.Second
	}
	return tea.Tick(d, func(time.Time) tea.Msg { return toastEnd(seq) })
}

func (a *App) key(k tea.KeyPressMsg) tea.Cmd {
	if k.String() == "ctrl+c" {
		return a.askQuit()
	}
	if m := a.modal; m != nil {
		open, cmd := m.update(k)
		if !open {
			a.modal, a.quitting = nil, false
		}
		return cmd
	}
	top := a.top()
	if top.field() != nil {
		return top.update(a, k)
	}
	switch s := k.String(); s {
	case "?":
		text := helpText
		if strings.Count(text, "\n")+3 > a.h {
			text = strings.ReplaceAll(text, "\n\n", "\n")
		}
		a.modal = helpBox{text}
		return nil
	case "1", "2", "3", "4", "5":
		for len(a.stack) > 0 {
			a.pop()
		}
		a.tab = int(s[0] - '1')
		return a.tabs[a.tab].update(a, openedMsg{})
	case "q":
		if len(a.stack) > 0 {
			a.pop()
			return nil
		}
		return a.askQuit()
	case "tab", "shift+tab":
		if len(a.stack) == 0 {
			d := 1
			if s == "shift+tab" {
				d = len(a.tabs) - 1
			}
			a.tab = (a.tab + d) % len(a.tabs)
			return a.tabs[a.tab].update(a, openedMsg{})
		}
	case "r":
		if len(a.stack) == 0 {
			for id, h := range a.health {
				if !h.paused { // refused logins wait for a deliberate retry
					a.wake(id)
				}
			}
			return tea.Batch(a.loadServers(), a.loadGitHub(), a.loadItems(), a.poll(time.Now()), say("refreshing"))
		}
	}
	// Remember the page: "esc" closes it only if it had no use for the key.
	depth := len(a.stack)
	if k.String() == "esc" && depth > 0 {
		if e, ok := top.(interface{ esc() bool }); !ok || !e.esc() {
			a.pop()
			return nil
		}
		return nil
	}
	return top.update(a, k)
}

// --- view ------------------------------------------------------------------

const helpText = `Everywhere
  1-5, tab    switch tab            ?      this help
  /           filter the list       esc    back / clear filter
  r           refresh               q      back / quit

Servers
  enter       services, containers and processes
  s           SSH into the server   l      logs
  p           power menu            !      run a command
  space       mark several servers for !   o      sort
  y           copy the IP address   w      provider console

Inside a server
  tab         switch list           enter  actions for the row
  l           logs for the row      L      choose any log

Logs
  /           filter                e      only errors and warnings
  space       pause                 w      wrap long lines

GitHub
  p / i       pull requests/issues  m      only mine
  enter       open here             o      open in the browser
  a           approve, merge, comment, close

Services
  left/right  one provider          o      sort
  enter       open                  tab    next pane
  t           24h, 7 or 30 days     a      actions
  s           go to the server a DNS record points at

Press any key to close`

func (a *App) View() tea.View {
	v := tea.NewView(a.render())
	v.AltScreen = true
	v.WindowTitle = "Omega"
	return v
}

func (a *App) render() string {
	if a.w < 60 || a.h < 12 {
		return fmt.Sprintf("Omega needs at least 60x12 (now %dx%d)", a.w, a.h)
	}
	var tabs []string
	for i, t := range a.tabs {
		l := fmt.Sprintf(" %d %s ", i+1, t.title())
		if i == a.tab {
			l = invert.Render(l)
		}
		tabs = append(tabs, l)
	}
	head := accent.Render(" Ω ") + strings.Join(tabs, "")
	if len(a.stack) > 0 {
		var path []string
		for _, s := range a.stack {
			path = append(path, clean(s.title()))
		}
		head += dim.Render(" › ") + bold.Render(strings.Join(path, " › "))
	}
	if a.b.Config.ReadOnly {
		head += yellow.Render("  read-only")
	}
	body := fill(a.top().view(a, a.w, a.h-4), a.h-4)
	foot := dim.Render(cell(" "+a.top().hints()+"  ? help", a.w))
	if a.toast != "" {
		st := green
		if a.toastBad {
			st = red
		}
		foot = st.Render(cell(" "+a.toast, a.w))
	}
	rule := dim.Render(strings.Repeat("─", a.w))
	out := cell(head, a.w) + "\n" + rule + "\n" + body + "\n" + rule + "\n" + foot
	if a.modal == nil {
		return out
	}
	b := box.Render(a.modal.view(min(70, a.w-8)))
	x, y := max(0, (a.w-lipgloss.Width(b))/2), max(0, (a.h-lipgloss.Height(b))/2)
	return overlay(out, b, x, y)
}

// overlay draws b on top of base at x, y.
func overlay(base, b string, x, y int) string {
	lines := strings.Split(base, "\n")
	for i, l := range strings.Split(b, "\n") {
		if y+i >= len(lines) {
			break
		}
		under := lines[y+i]
		w := ansi.StringWidth(l)
		lines[y+i] = cell(ansi.Truncate(under, x, ""), x) + "\x1b[m" + l + "\x1b[m" +
			ansi.TruncateLeft(under, x+w, "")
	}
	return strings.Join(lines, "\n")
}
