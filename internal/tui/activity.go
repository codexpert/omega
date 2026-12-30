package tui

import (
	"slices"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/codexpert/omega/internal/store"
)

// activity lists what was done from Omega.
type activity struct {
	l      list
	events []store.Event
}

func newActivity() *activity                { return &activity{l: newList()} }
func (v *activity) title() string           { return "Activity" }
func (v *activity) field() *textinput.Model { return v.l.field() }
func (v *activity) hints() string           { return "/ filter  every action taken from Omega on this computer" }

func eventID(rows []store.Event) func(int) string {
	return func(i int) string { return rows[i].At.String() + rows[i].Target }
}

func (v *activity) rows() []store.Event {
	return slices.DeleteFunc(slices.Clone(v.events), func(e store.Event) bool {
		return !v.l.match(e.Target + " " + e.Action + " " + e.Error)
	})
}

func (v *activity) update(a *App, msg tea.Msg) tea.Cmd {
	switch m := msg.(type) {
	case tickMsg, openedMsg:
		v.events = a.b.Store.Events(500)
	case tea.KeyPressMsg:
		rows := v.rows()
		_, cmd := v.l.key(m, len(rows), a.h-6, eventID(rows))
		return cmd
	}
	return nil
}

func (v *activity) view(_ *App, w, h int) string {
	rows := v.rows()
	out := []string{dim.Render(" "+plural(len(rows), "action")) + "  " + v.l.filterLine()}
	if len(rows) == 0 {
		return out[0] + "\n\n Nothing done from Omega yet."
	}
	from, to := v.l.window(len(rows), h-1, eventID(rows))
	for i := from; i < to; i++ {
		e := rows[i]
		mark, tail := green.Render("✓"), ""
		if e.Error != "" {
			mark, tail = red.Render("✗"), "  "+red.Render(clean(e.Error))
		}
		out = append(out, row(w, i == v.l.cur, " "+mark+" "+dim.Render(e.At.Local().Format("Jan 02 15:04:05"))+"  "+
			bold.Render(cell(clean(e.Target), 32))+" "+clean(e.Action)+tail))
	}
	return strings.Join(out, "\n")
}
