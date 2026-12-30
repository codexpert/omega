package inspect

import (
	"cmp"
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/codexpert/omega/internal/sshx"
)

const (
	maxProcesses = 30
	maxLogFiles  = 60
)

var logPaths = []string{
	"/var/log/syslog", "/var/log/messages", "/var/log/auth.log", "/var/log/secure",
	"/var/log/nginx/*.log", "/var/log/apache2/*.log", "/var/log/httpd/*log",
	"/var/log/caddy/*.log", "/var/log/mysql/*.log", "/var/log/mysql.log",
	"/var/log/php*-fpm.log", "/var/log/php-fpm/*.log", "/var/log/letsencrypt/*.log",
}

// The config package enforces the same rule; it is repeated because these are
// expanded unquoted, possibly by root.
var safeGlob = regexp.MustCompile(`^/[A-Za-z0-9_./*?@:+-]+$`)

func inspectScript(extraLogs []string) string {
	globs := slices.Clone(logPaths)
	for _, g := range extraLogs {
		if safeGlob.MatchString(g) {
			globs = append(globs, g)
		}
	}
	find := `set --
for f in ` + strings.Join(globs, " ") + `; do
	case $f in *.gz|*.xz|*.bz2|*.zst|*.zip|*.[0-9]) continue ;; esac
	[ -f "$f" ] && [ -r "$f" ] && set -- "$@" "$f"
done
[ $# -gt 0 ] && ls -1td -- "$@" 2>/dev/null | head -n ` + strconv.Itoa(maxLogFiles)

	return prelude + `
procs() {
	m "$1"
	cat /proc/uptime
	cat /proc/[0-9]*/stat 2>/dev/null | grep '^[0-9][0-9]* ('
}
list() {
	t "$@" ps -a --no-trunc --format '{{.ID}}` + "\t" + `{{.Names}}` + "\t" + `{{.Image}}` + "\t" + `{{.State}}` + "\t" + `{{.Status}}' 2>/dev/null
}
engine() {
	command -v "$1" >/dev/null 2>&1 || return 0
	# The podman-docker shim would list every container twice.
	[ "$1" = docker ] && command -v podman >/dev/null 2>&1 && docker --version 2>/dev/null | grep -qi podman && return 0
	out=$(list "$1"); r=$?
	# Podman succeeds with an empty list when the containers belong to root.
	if [ "$(id -u)" != 0 ] && { [ $r != 0 ] || { [ "$1" = podman ] && [ -z "$out" ]; }; } && command -v sudo >/dev/null 2>&1; then
		s=$(list sudo -n "$1") && out=$s && m "$1-sudo"
	fi
	m "$1"
	printf '%s\n' "$out"
}
procs p1
m memtotal; grep '^MemTotal:' /proc/meminfo
m pagesize; getconf PAGESIZE 2>/dev/null
if [ -d /run/systemd/system ]; then
	m systemd; command -v journalctl >/dev/null 2>&1 && echo journal
	m services
	t systemctl list-units --type=service --all --no-legend --plain --no-pager 2>/dev/null
fi
engine docker
engine podman
m ps
out=$(ps -eo pid,user:32,args 2>/dev/null) || out=$(ps -o pid,user,args 2>/dev/null)
printf '%s\n' "$out" | cut -c1-300
m files
find=` + sshx.Quote(find) + `
if [ "$(id -u)" != 0 ] && sudo -n true 2>/dev/null; then sudo -n sh -c "$find"; else sh -c "$find"; fi
sleep 1
procs p2
m end
` + epilogue
}

// Inspect reads the fuller picture of one server.
func Inspect(ctx context.Context, r Runner, t sshx.Target, extraLogs []string) (Details, error) {
	out, err := r.Script(ctx, t, inspectScript(extraLogs))
	if err != nil {
		return Details{}, err
	}
	s := sections(out)
	if _, ok := s["p1"]; !ok {
		return Details{}, errors.New("no data from server; check that it runs Linux with /bin/sh")
	}
	return parseDetails(s), nil
}

func parseDetails(s map[string][]string) Details {
	_, systemd := s["systemd"]
	d := Details{Systemd: systemd, Services: parseServices(s["services"])}
	for _, engine := range []string{"docker", "podman"} {
		_, sudo := s[engine+"-sudo"]
		for _, c := range parseContainers(engine, s[engine]) {
			c.Sudo = sudo
			d.Containers = append(d.Containers, c)
		}
	}
	d.Processes = parseProcesses(s)

	if first(s["systemd"]) == "journal" {
		d.Logs = append(d.Logs,
			LogSource{Label: "journal", Kind: "journal"},
			LogSource{Label: "journal errors", Kind: "journal", ErrOnly: true})
	}
	for _, v := range d.Services {
		if v.Active == "failed" || v.Sub == "running" {
			d.Logs = append(d.Logs, LogSource{Label: v.Unit, Kind: "unit", Name: v.Unit})
		}
	}
	for _, c := range d.Containers {
		d.Logs = append(d.Logs, LogSource{Label: c.Engine + " " + c.Name, Kind: "container", Name: c.Name, Engine: c.Engine, Sudo: c.Sudo})
	}
	seen := map[string]bool{}
	for _, p := range s["files"] {
		if len(seen) < maxLogFiles && strings.HasPrefix(p, "/") && usable(p) && !seen[p] {
			seen[p] = true
			d.Logs = append(d.Logs, LogSource{Label: p, Kind: "file", Name: p})
		}
	}
	return d
}

// usable reports whether a name can be handed back to a command unchanged.
// One that cleaning would alter no longer refers to the same thing.
func usable(name string) bool {
	return name != "" && !strings.HasPrefix(name, "-") && clean(name) == name
}

func parseServices(lines []string) []Service {
	var out []Service
	for _, l := range lines {
		f := strings.Fields(clean(l))
		if len(f) > 0 && f[0] == "●" {
			f = f[1:]
		}
		// UNIT LOAD ACTIVE SUB DESCRIPTION
		if len(f) < 4 || !strings.HasSuffix(f[0], ".service") || !usable(f[0]) {
			continue
		}
		// Units that are only referenced by others, never installed.
		if f[1] == "not-found" && f[2] == "inactive" {
			continue
		}
		out = append(out, Service{Unit: f[0], Active: f[2], Sub: f[3], Description: strings.Join(f[4:], " ")})
	}
	rank := func(s Service) int {
		switch {
		case s.Active == "failed":
			return 0
		case s.Sub == "running":
			return 1
		}
		return 2
	}
	slices.SortFunc(out, func(a, b Service) int {
		return cmp.Or(rank(a)-rank(b), strings.Compare(a.Unit, b.Unit))
	})
	return out
}

func parseContainers(engine string, lines []string) []Container {
	var out []Container
	for _, l := range lines {
		f := strings.Split(l, "\t")
		if len(f) != 5 {
			continue
		}
		name, _, _ := strings.Cut(strings.Trim(f[1], "[]"), ",")
		c := Container{
			ID: clean(f[0]), Name: name, Image: clean(f[2]),
			State: strings.ToLower(clean(f[3])), Status: clean(f[4]), Engine: engine,
		}
		if len(c.ID) > 12 {
			c.ID = strings.ToValidUTF8(c.ID[:12], "")
		}
		if c.ID != "" && usable(c.Name) {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b Container) int { return strings.Compare(a.Name, b.Name) })
	return out
}

type procStat struct {
	comm              string
	ticks, start, rss uint64
}

// parseStats reads /proc/uptime followed by /proc/[pid]/stat lines.
func parseStats(lines []string) (uptime float64, procs map[int]procStat) {
	procs = map[int]procStat{}
	for i, l := range lines {
		if i == 0 {
			if f := strings.Fields(l); len(f) > 0 {
				uptime = num(f[0])
			}
			continue
		}
		// The command name is in parentheses and may itself contain them.
		open, end := strings.IndexByte(l, '('), strings.LastIndexByte(l, ')')
		if open < 0 || end < open {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(l[:open]))
		f := strings.Fields(l[end+1:]) // f[0] is field 3, the state
		if err != nil || pid <= 0 || len(f) < 22 {
			continue
		}
		procs[pid] = procStat{
			comm:  l[open+1 : end],
			ticks: uinteger(f[11]) + uinteger(f[12]),
			start: uinteger(f[19]),
			rss:   uinteger(f[21]),
		}
	}
	return uptime, procs
}

// parseProcesses measures CPU over the sampling window, since busybox ps has no
// CPU column and procps reports a lifetime average.
func parseProcesses(s map[string][]string) []Process {
	t1, before := parseStats(s["p1"])
	t2, after := parseStats(s["p2"])
	memKB := float64(meminfo(s["memtotal"])["MemTotal"])
	page := num(first(s["pagesize"]))
	if page == 0 {
		page = 4096
	}

	type info struct{ user, args string }
	infos := map[int]info{}
	for _, l := range s["ps"] {
		f := strings.Fields(clean(l))
		if len(f) < 3 {
			continue
		}
		if pid, err := strconv.Atoi(f[0]); err == nil {
			infos[pid] = info{f[1], strings.Join(f[2:], " ")}
		}
	}

	var out []Process
	for pid, b := range after {
		// Processes that started during the window are mostly our own.
		a, ok := before[pid]
		if !ok || a.start != b.start {
			continue
		}
		p := Process{PID: pid, User: infos[pid].user, Command: infos[pid].args}
		if p.Command == "" {
			p.Command = clean(b.comm)
		}
		if dt := t2 - t1; dt > 0 {
			// /proc counts in USER_HZ, which is 100 on Linux; 100% is one core.
			p.CPU = float64(sub(b.ticks, a.ticks)) / dt
		}
		p.Mem = percent(float64(b.rss)*page/1024, memKB)
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b Process) int {
		return cmp.Or(cmp.Compare(b.CPU, a.CPU), cmp.Compare(b.Mem, a.Mem), a.PID-b.PID)
	})
	return out[:min(len(out), maxProcesses)]
}
