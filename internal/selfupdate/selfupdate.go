// Package selfupdate replaces the running program with the newest version. A
// program inside a git checkout is rebuilt from the newest commit on main; any
// other one is downloaded from the newest GitHub release.
package selfupdate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
)

const (
	module = "github.com/codexpert/omega"
	site   = "https://" + module
	branch = "main"
)

// Updater knows the running program and where its source is.
type Updater struct {
	Exe      string // the program to replace
	Version  string // of a release, or "dev"
	Source   string // the git checkout Exe is in, "" if none
	Revision string // the commit Exe was built from, "" if unknown
	Modified bool   // Exe was built with changes that were not committed
	Site     string // the repository's web address
}

// New describes the running program.
func New(version string) (*Updater, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return nil, err
	}
	u := &Updater{Exe: exe, Version: version, Source: checkout(filepath.Dir(exe)), Site: site}
	u.Revision, u.Modified = stamp()
	return u, nil
}

// Known reports whether an update can be recognised without asking the user: a
// program built by hand outside a checkout has no version to compare.
func (u *Updater) Known() bool {
	return u.Source != "" && u.Revision != "" || u.Source == "" && u.Version != "dev"
}

// checkout finds Omega's git checkout at dir or above it.
func checkout(dir string) string {
	for {
		b, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil && strings.HasPrefix(string(b), "module "+module+"\n") {
			if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
				return dir
			}
		}
		up := filepath.Dir(dir)
		if up == dir {
			return ""
		}
		dir = up
	}
}

// stamp reads the commit that "go build" recorded in the program.
func stamp() (rev string, modified bool) {
	i, ok := debug.ReadBuildInfo()
	if !ok {
		return "", false
	}
	for _, s := range i.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			modified = s.Value == "true"
		}
	}
	return rev, modified
}

// Version adds the commit to a version number: "0.1.0 (22b9b3b)".
func Version(v string) string {
	rev, modified := stamp()
	if rev == "" {
		return v
	}
	if modified {
		return fmt.Sprintf("%s (%s, with local changes)", v, short(rev))
	}
	return fmt.Sprintf("%s (%s)", v, short(rev))
}

func short(rev string) string { return rev[:min(7, len(rev))] }

func (u *Updater) run(ctx context.Context, dir, name string, args ...string) (string, error) {
	c := exec.CommandContext(ctx, name, args...)
	c.Dir = dir
	// Never stop to ask for a password: the app may own the screen.
	c.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if os.Getenv("GIT_SSH_COMMAND") == "" {
		c.Env = append(c.Env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	}
	var out, errs bytes.Buffer
	c.Stdout, c.Stderr = &out, &errs
	if err := c.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if msg := strings.TrimSpace(errs.String()); msg != "" {
			return "", fmt.Errorf("%s %s: %s", name, args[0], msg)
		}
		return "", fmt.Errorf("%s %s: %w", name, args[0], err)
	}
	return strings.TrimSpace(out.String()), nil
}

func (u *Updater) git(ctx context.Context, args ...string) (string, error) {
	return u.run(ctx, u.Source, "git", args...)
}

func (u *Updater) contains(ctx context.Context, rev, commit string) bool {
	_, err := u.git(ctx, "merge-base", "--is-ancestor", commit, rev)
	return err == nil
}

// Available reports whether there is a newer version. It changes nothing.
func (u *Updater) Available(ctx context.Context) (bool, error) {
	if u.Source == "" {
		tag, err := u.latest(ctx)
		return err == nil && tag != "v"+u.Version, err
	}
	out, err := u.git(ctx, "ls-remote", "origin", "refs/heads/"+branch)
	if err != nil {
		return false, access(err)
	}
	newest, _, _ := strings.Cut(out, "\t")
	if newest == "" {
		return false, fmt.Errorf("the repository has no %s branch", branch)
	}
	return newest != u.Revision && (u.Revision == "" || !u.contains(ctx, u.Revision, newest)), nil
}

func access(err error) error {
	for _, s := range []string{"could not read Username", "Repository not found", "Authentication failed", "Permission denied"} {
		if strings.Contains(err.Error(), s) {
			return fmt.Errorf("no access to the repository; run: gh auth login && gh auth setup-git (%w)", err)
		}
	}
	return err
}

// Update installs the newest version. The program is replaced only by one that
// starts, so a failed update changes nothing you run. Progress goes to w.
func (u *Updater) Update(ctx context.Context, w io.Writer) error {
	if strings.Contains(u.Exe, string(filepath.Separator)+"go-build") {
		return errors.New("this is a temporary program made by go run; build it with: go build -o bin/omega ./cmd/omega")
	}
	if u.Source == "" {
		return u.fromRelease(ctx, w)
	}
	return u.fromSource(ctx, w)
}

func (u *Updater) fromSource(ctx context.Context, w io.Writer) error {
	for _, tool := range []string{"git", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("%s is needed to update and was not found", tool)
		}
	}
	on, err := u.git(ctx, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return err
	}
	if on != branch {
		return fmt.Errorf("%s is on %q, not %s; run: git -C %q switch %s", u.Source, on, branch, u.Source, branch)
	}
	fmt.Fprintln(w, "Checking for updates")
	if _, err := u.git(ctx, "fetch", "--quiet", "origin", "+refs/heads/"+branch+":refs/remotes/origin/"+branch); err != nil {
		return access(err)
	}
	const newest = "refs/remotes/origin/" + branch
	behind := !u.contains(ctx, "HEAD", newest)
	head, err := u.git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	all, err := u.git(ctx, "status", "--porcelain")
	if err != nil {
		return err
	}
	if !behind && u.Revision == head && (!u.Modified || all != "") {
		fmt.Fprintf(w, "Already up to date (%s)\n", short(head))
		return nil
	}
	changed, err := u.git(ctx, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return err
	}
	if changed != "" {
		return fmt.Errorf("%s has changes that are not committed, so nothing was updated; commit or stash them first:\n%s", u.Source, changed)
	}
	if behind {
		if !u.contains(ctx, newest, "HEAD") {
			return fmt.Errorf("%s has commits that are not on GitHub, and GitHub has others; combine them with: git -C %q pull --rebase", u.Source, u.Source)
		}
		log, err := u.git(ctx, "log", "--format=%h %s", "HEAD.."+newest)
		if err != nil {
			return err
		}
		fmt.Fprintln(w, "New:\n  "+strings.ReplaceAll(printable(log), "\n", "\n  "))
		if _, err := u.git(ctx, "merge", "--quiet", "--ff-only", newest); err != nil {
			return err
		}
	}
	fmt.Fprintln(w, "Building")
	return u.replace(ctx, w, func(next string) error {
		if _, err := u.run(ctx, u.Source, "go", "build", "-o", next, "./cmd/omega"); err != nil {
			return fmt.Errorf("the new version does not build: %w", err)
		}
		return nil
	})
}

// replace has make write the new program, tries it, and puts it in place.
func (u *Updater) replace(ctx context.Context, w io.Writer, make func(path string) error) error {
	// Next to the program, so that the final rename cannot cross disks.
	dir, err := os.MkdirTemp(filepath.Dir(u.Exe), ".omega-update-")
	if err != nil {
		return fmt.Errorf("cannot write next to the program: %w", err)
	}
	defer os.RemoveAll(dir)
	next := filepath.Join(dir, "omega")
	const kept = "%w\nYou still have the old version. Run omega update again to retry"
	if err := make(next); err != nil {
		return fmt.Errorf(kept, err)
	}
	v, err := u.run(ctx, dir, next, "version")
	if err == nil && !strings.HasPrefix(v, "omega ") {
		err = errors.New("unexpected version output")
	}
	if err != nil {
		return fmt.Errorf("the new version does not start: "+kept, err)
	}
	if err := os.Rename(next, u.Exe); err != nil {
		return fmt.Errorf("could not replace the program: "+kept, err)
	}
	fmt.Fprintf(w, "Updated to %s\nIf Omega is open in another window, quit and start it again.\n", printable(v))
	return nil
}

// printable keeps commit titles from sending escape codes to the terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && (r < ' ' || r >= 0x7f && r < 0xa0) {
			return -1
		}
		return r
	}, s)
}
