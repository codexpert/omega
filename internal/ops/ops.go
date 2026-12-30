// Package ops changes things on a server: follows its logs, controls services
// and containers, and reboots it.
package ops

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/codexpert/omega/internal/inspect"
	"github.com/codexpert/omega/internal/sshx"
)

// No glob characters: systemctl expands them, so "stop '*'" stops everything.
var unitName = regexp.MustCompile(`^[A-Za-z0-9:_.@\\-]+$`)

func checkUnit(u string) error {
	if !unitName.MatchString(u) {
		return fmt.Errorf("invalid unit name %q", u)
	}
	return nil
}

func checkName(kind, s string) error {
	if s == "" || strings.ContainsRune(s, 0) {
		return fmt.Errorf("invalid %s %q", kind, s)
	}
	return nil
}

func checkEngine(e string) error {
	if e != "docker" && e != "podman" {
		return fmt.Errorf("unknown container engine %q", e)
	}
	return nil
}

// Follow streams src, starting with its last tail lines. Call the returned
// func after the channel closes to learn why it ended.
func Follow(ctx context.Context, r inspect.Runner, t sshx.Target, src inspect.LogSource, tail int) (<-chan string, func() error, error) {
	cmd, err := followCommand(src, max(tail, 0))
	if err != nil {
		return nil, nil, err
	}
	return r.Stream(ctx, t, cmd)
}

// Every command starts with exec so the process Stream kills is the follower
// itself, not a shell that would leave it orphaned.
func followCommand(src inspect.LogSource, tail int) (string, error) {
	n := strconv.Itoa(tail)
	switch src.Kind {
	case "journal", "unit":
		c := "exec journalctl -f --no-pager -o short-iso -n " + n
		if src.Name != "" || src.Kind == "unit" {
			if err := checkUnit(src.Name); err != nil {
				return "", err
			}
			c += " --unit=" + sshx.Quote(src.Name)
		}
		if src.ErrOnly {
			c += " -p err"
		}
		return c, nil
	case "container":
		if err := errors.Join(checkEngine(src.Engine), checkName("container", src.Name)); err != nil {
			return "", err
		}
		c := src.Engine + " logs -f --tail " + n + " -- " + sshx.Quote(src.Name)
		if !src.Sudo {
			// Stream prefers root, but root cannot see a rootless user's containers.
			return `if [ -n "$SUDO_USER" ]; then exec sudo -n -H -u "$SUDO_USER" env XDG_RUNTIME_DIR="/run/user/$SUDO_UID" ` + c + `; fi; exec ` + c, nil
		}
		return "exec " + c, nil
	case "file":
		if err := checkName("log path", src.Name); err != nil {
			return "", err
		}
		return "exec tail -n " + n + " -F -- " + sshx.Quote(src.Name), nil
	}
	return "", fmt.Errorf("unknown log source %q", src.Kind)
}

// Sets $S to the privilege prefix. LC_ALL keeps sudo's messages matchable.
const preamble = `export LC_ALL=C
S=
[ "$(id -u)" = 0 ] || S='sudo -n'
`

var errSudo = errors.New("sudo needs a password; log in as root or allow passwordless sudo")

func sudoRefused(out string) bool {
	for _, m := range []string{
		"sudo: a password is required",
		"sudo: a terminal is required",
		"sudo: interactive authentication is required", // sudo-rs
		"is not in the sudoers file",
		"sudo: not found",
		"sudo: command not found",
	} {
		if strings.Contains(out, m) {
			return true
		}
	}
	return false
}

const marker = "omega:done "

func serviceScript(unit, verb string) string {
	u := sshx.Quote(unit)
	s := preamble + "o=$($S systemctl " + verb + " -- " + u + " 2>&1); r=$?\nprintf '%s\\n' \"$o\"\n"
	if verb != "start" && verb != "restart" {
		return s + `echo "` + marker + `$r"` + "\n"
	}
	// The pause lets a service that dies right after starting show it.
	return s + `[ $r != 0 ] || sleep 2
a=$(systemctl show -p ActiveState --value -- ` + u + ` 2>/dev/null)
k=$(systemctl show -p Type --value -- ` + u + ` 2>/dev/null)
x=$(systemctl show -p Result --value -- ` + u + ` 2>/dev/null)
case "$r $a $k $x" in
"0 active "*|"0 reloading "*|"0 inactive oneshot success") echo "` + marker + `$r" ;;
*) echo "` + marker + `$r ${a:-unknown}"
$S journalctl --no-pager -o short-iso -n 20 --unit=` + u + ` 2>&1 ;;
esac
exit 0
`
}

// ServiceAction runs systemctl verb on unit and returns what it printed. A
// start or restart that does not stay up also returns recent journal lines.
func ServiceAction(ctx context.Context, r inspect.Runner, t sshx.Target, unit, verb string) (string, error) {
	if !slices.Contains([]string{"start", "stop", "restart", "reload", "enable", "disable"}, verb) {
		return "", fmt.Errorf("unsupported service action %q", verb)
	}
	if err := checkUnit(unit); err != nil {
		return "", err
	}
	out, err := r.Script(ctx, t, serviceScript(unit, verb))
	if err != nil {
		return out, err
	}
	before, after, ok := strings.Cut(out, marker)
	if !ok {
		return out, fmt.Errorf("%s %s: no result from server; check the unit", verb, unit)
	}
	status, logs, _ := strings.Cut(after, "\n")
	code, state, _ := strings.Cut(strings.TrimSpace(status), " ")
	before = strings.TrimSpace(before)
	text := strings.TrimSpace(before + "\n" + strings.TrimSpace(logs))
	switch {
	case code != "0" && sudoRefused(before):
		return before, errSudo
	case code != "0":
		return text, fmt.Errorf("%s %s failed: %s", verb, unit, reason(before, "exit status "+code))
	case state != "":
		return text, fmt.Errorf("%s did not stay up (%s); see its log", unit, state)
	}
	return text, nil
}

// reason is systemctl's first line: later ones only say where else to look.
// sudo's hostname warning comes before it on some VPS images.
func reason(out, fallback string) string {
	for l := range strings.Lines(out) {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "sudo: unable to resolve host") {
			return l
		}
	}
	return fallback
}

func lastLine(s, fallback string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return fallback
	}
	return s[strings.LastIndexByte(s, '\n')+1:]
}

// The retry matches only the engine's refusal to open its socket, which means
// nothing was done; any other "permission denied" must not run the verb twice.
func containerScript(engine, id, verb string, sudo bool) string {
	cmd := engine + " " + verb + " -- " + sshx.Quote(id) + " 2>&1"
	if sudo {
		return "export LC_ALL=C\nif [ \"$(id -u)\" = 0 ]; then " + cmd + "; else sudo -n " + cmd + "; fi\n"
	}
	return `export LC_ALL=C
o=$(` + cmd + `); r=$?
if [ $r != 0 ] && [ "$(id -u)" != 0 ]; then
case $o in
*"permission denied while trying to connect"*) o=$(sudo -n ` + cmd + `); r=$? ;;
esac
fi
printf '%s\n' "$o"
exit $r
`
}

// ContainerAction starts, stops or restarts c with its own engine.
func ContainerAction(ctx context.Context, r inspect.Runner, t sshx.Target, c inspect.Container, verb string) (string, error) {
	if verb != "start" && verb != "stop" && verb != "restart" {
		return "", fmt.Errorf("unsupported container action %q", verb)
	}
	id := c.ID
	if id == "" {
		id = c.Name
	}
	if err := errors.Join(checkEngine(c.Engine), checkName("container", id)); err != nil {
		return "", err
	}
	out, err := r.Script(ctx, t, containerScript(c.Engine, id, verb, c.Sudo))
	out = strings.TrimSpace(out)
	var se *sshx.Error
	if errors.As(err, &se) && se.Kind == sshx.Failed {
		if sudoRefused(out) {
			return out, errSudo
		}
		name := c.Name
		if name == "" {
			name = id
		}
		return out, fmt.Errorf("%s %s failed: %s", verb, name, lastLine(out, se.Msg))
	}
	return out, err
}

const rebooting = "omega:rebooting"

// TERM and HUP are ignored so shutdown does not kill the shell before it can
// report success.
const rebootScript = preamble + `trap '' HUP TERM
echo ` + rebooting + `
if [ -d /run/systemd/system ]; then $S systemctl reboot 2>&1; else $S reboot 2>&1; fi
`

// RebootOS reboots from inside the server, for those with no provider API.
func RebootOS(ctx context.Context, r inspect.Runner, t sshx.Target) error {
	out, err := r.Script(ctx, t, rebootScript)
	if err == nil {
		return nil
	}
	var se *sshx.Error
	if !errors.As(err, &se) || ctx.Err() != nil {
		return err
	}
	// The marker proves we got in, so losing the link now is the reboot.
	if se.Kind == sshx.Unreachable && strings.Contains(out, rebooting) {
		return nil
	}
	if se.Kind != sshx.Failed {
		return err
	}
	if sudoRefused(out) {
		return errSudo
	}
	return fmt.Errorf("reboot failed: %s", lastLine(strings.Replace(out, rebooting, "", 1), se.Msg))
}
