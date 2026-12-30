package inspect

import (
	"context"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"github.com/codexpert/omega/internal/sshx"
)

// The scripts are one function called with stdin on /dev/null: "sh -s" reads
// the script from stdin, so any command that reads stdin would otherwise eat
// the rest of it.
const prelude = `omega() {
export LC_ALL=C
PATH=$PATH:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
m() { printf '\n@@omega %s\n' "$1"; }
t() { if command -v timeout >/dev/null 2>&1; then timeout 8 "$@"; else "$@"; fi; }
`

const epilogue = `
}
omega </dev/null
exit 0
`

const collectScript = prelude + `
sample() {
	m "$1"
	cat /proc/uptime
	grep '^cpu ' /proc/stat
	cat /proc/net/dev
}
sample s1
sleep 1
sample s2
m hostname; cat /proc/sys/kernel/hostname
m kernel; uname -r
m os; cat /etc/os-release 2>/dev/null || cat /usr/lib/os-release
m cpus; grep -c '^cpu[0-9]' /proc/stat
m loadavg; cat /proc/loadavg
m meminfo; cat /proc/meminfo
m df
out=$(t df -PkT 2>/dev/null)
[ -n "$out" ] || out=$(t df -Pk 2>/dev/null)
printf '%s\n' "$out"
m mounts; cat /proc/mounts
m failed
[ -d /run/systemd/system ] && t systemctl list-units --state=failed --no-legend --plain --no-pager 2>/dev/null
m reboot
[ -f /var/run/reboot-required ] && echo yes
m end
` + epilogue

// Collect takes the cheap snapshot of one server.
func Collect(ctx context.Context, r Runner, t sshx.Target) (Metrics, error) {
	out, err := r.Script(ctx, t, collectScript)
	if err != nil {
		return Metrics{}, err
	}
	s := sections(out)
	if _, ok := s["s1"]; !ok {
		return Metrics{}, errors.New("no data from server; check that it runs Linux with /bin/sh")
	}
	m := parseMetrics(s)
	m.At = time.Now()
	return m, nil
}

// sections splits script output on marker lines. The first of a name wins.
func sections(out string) map[string][]string {
	s := map[string][]string{}
	name := ""
	for l := range strings.Lines(out) {
		l = strings.TrimRight(l, "\r\n")
		if n, ok := strings.CutPrefix(l, "@@omega "); ok {
			name = ""
			if _, dup := s[n]; !dup {
				name, s[n] = n, []string{}
			}
		} else if name != "" && l != "" {
			s[name] = append(s[name], l)
		}
	}
	return s
}

// clean makes remote text safe to show in a terminal.
func clean(s string) string {
	s = ansi.Strip(strings.ToValidUTF8(s, ""))
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\t':
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r), r == '\u2028', r == '\u2029':
			return -1
		}
		return r
	}, s)
	if len(s) > 512 {
		s = strings.ToValidUTF8(s[:512], "")
	}
	return strings.TrimSpace(s)
}

func first(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return clean(lines[0])
}

func num(s string) float64 {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || f < 0 || f > 1e18 {
		return 0
	}
	return f
}

func uinteger(s string) uint64 {
	n, _ := strconv.ParseUint(s, 10, 64)
	return n
}

func percent(part, whole float64) float64 {
	if whole <= 0 {
		return 0
	}
	return min(max(100*part/whole, 0), 100)
}

func sub(a, b uint64) uint64 {
	if b > a {
		return 0
	}
	return a - b
}

type sample struct {
	uptime             float64
	total, idle, steal uint64
	rx, tx             uint64
}

func parseSample(lines []string) (s sample) {
	for i, l := range lines {
		f := strings.Fields(l)
		switch {
		case i == 0 && len(f) > 0:
			s.uptime = num(f[0])
		case len(f) > 4 && f[0] == "cpu":
			// Fields past steal are guest time, already counted in user.
			for j, v := range f[1:min(len(f), 9)] {
				n := uinteger(v)
				s.total += n
				switch j {
				case 3, 4: // idle, iowait
					s.idle += n
				case 7:
					s.steal = n
				}
			}
		default:
			iface, rest, ok := strings.Cut(l, ":")
			if v := strings.Fields(rest); ok && len(v) >= 9 && !virtualIface(strings.TrimSpace(iface)) {
				s.rx += uinteger(v[0])
				s.tx += uinteger(v[8])
			}
		}
	}
	return s
}

// virtualIface reports interfaces whose traffic is local or already counted on
// a physical one.
func virtualIface(name string) bool {
	if name == "lo" {
		return true
	}
	for _, p := range []string{"veth", "docker", "br-", "virbr", "vnet", "cni", "flannel", "cali", "kube", "tap", "tun", "wg", "tailscale", "podman"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func meminfo(lines []string) map[string]uint64 {
	m := map[string]uint64{}
	for _, l := range lines {
		if f := strings.Fields(l); len(f) >= 2 {
			m[strings.TrimSuffix(f[0], ":")] = uinteger(f[1])
		}
	}
	return m
}

func parseMetrics(s map[string][]string) Metrics {
	m := Metrics{
		Hostname: first(s["hostname"]),
		Kernel:   first(s["kernel"]),
		CPUs:     int(min(num(first(s["cpus"])), 1<<16)),
	}
	for _, l := range s["os"] {
		if v, ok := strings.CutPrefix(l, "PRETTY_NAME="); ok {
			m.OS = clean(strings.Trim(v, `"'`))
		}
	}
	if f := strings.Fields(first(s["loadavg"])); len(f) >= 3 {
		m.Load = [3]float64{num(f[0]), num(f[1]), num(f[2])}
	}

	a, b := parseSample(s["s1"]), parseSample(s["s2"])
	m.Uptime = time.Duration(min(b.uptime, 1e9) * float64(time.Second))
	if total := sub(b.total, a.total); total > 0 {
		// Busy includes steal, as in htop.
		m.CPUPercent = percent(float64(total)-float64(sub(b.idle, a.idle)), float64(total))
		m.StealPercent = percent(float64(sub(b.steal, a.steal)), float64(total))
	}
	if dt := b.uptime - a.uptime; dt > 0 {
		m.RxBytesPerSec = float64(sub(b.rx, a.rx)) / dt
		m.TxBytesPerSec = float64(sub(b.tx, a.tx)) / dt
	}

	mem := meminfo(s["meminfo"])
	avail, ok := mem["MemAvailable"]
	if !ok { // kernels before 3.14
		avail = sub(mem["MemFree"]+mem["Buffers"]+mem["Cached"]+mem["SReclaimable"], mem["Shmem"])
	}
	m.MemTotalKB = mem["MemTotal"]
	m.MemUsedKB = sub(m.MemTotalKB, avail)
	m.SwapTotalKB = mem["SwapTotal"]
	m.SwapUsedKB = sub(mem["SwapTotal"], mem["SwapFree"])

	m.Disks = parseDisks(s["df"], s["mounts"])

	for _, l := range s["failed"] {
		f := strings.Fields(clean(l))
		if len(f) > 0 && f[0] == "●" {
			f = f[1:]
		}
		if len(f) > 0 && strings.Contains(f[0], ".") {
			m.FailedUnits = append(m.FailedUnits, f[0])
		}
	}
	m.RebootRequired = first(s["reboot"]) == "yes"
	return m
}

var pseudoFS = map[string]bool{
	"tmpfs": true, "devtmpfs": true, "devfs": true, "overlay": true, "aufs": true,
	"squashfs": true, "ramfs": true, "proc": true, "sysfs": true, "cgroup": true,
	"cgroup2": true, "devpts": true, "mqueue": true, "hugetlbfs": true, "debugfs": true,
	"tracefs": true, "securityfs": true, "pstore": true, "bpf": true, "configfs": true,
	"fusectl": true, "efivarfs": true, "autofs": true, "binfmt_misc": true, "nsfs": true,
	"rpc_pipefs": true, "iso9660": true, "shm": true, "fuse.lxcfs": true, "fuse.snapfuse": true,
}

var mountUnescape = strings.NewReplacer(`\040`, " ", `\011`, " ", `\012`, " ", `\134`, `\`)

func isNumber(s string) bool {
	_, err := strconv.ParseUint(s, 10, 64)
	return err == nil
}

// parseDisks reads "df -PkT", or "df -Pk" with types taken from /proc/mounts.
func parseDisks(df, mounts []string) []Disk {
	types := map[string]string{}
	for _, l := range mounts {
		if f := strings.Fields(l); len(f) >= 3 {
			types[mountUnescape.Replace(f[1])] = f[2]
		}
	}
	typed := len(df) > 0 && strings.Contains(df[0], " Type ")

	type disk struct {
		Disk
		key string
	}
	var found []disk
	for _, l := range df {
		f := strings.Fields(l)
		// The source may contain spaces, so anchor on the three numbers
		// followed by the capacity column.
		i := 3
		for i < len(f)-1 && !((strings.HasSuffix(f[i], "%") || f[i] == "-") &&
			isNumber(f[i-3]) && isNumber(f[i-2]) && isNumber(f[i-1])) {
			i++
		}
		if i >= len(f)-1 {
			continue
		}
		total, used, avail := uinteger(f[i-3]), uinteger(f[i-2]), uinteger(f[i-1])
		end := i - 3
		mount := strings.Join(f[i+1:], " ")
		fstype := types[mount]
		if typed && end > 0 {
			end--
			fstype = f[end]
		}
		source := strings.Join(f[:end], " ")
		mount = clean(mount)
		switch {
		case total == 0 || !strings.HasPrefix(mount, "/"):
			continue
		case mount == "/":
		case pseudoFS[fstype] || pseudoFS[source]:
			continue
		case mount == "/etc/hosts" || mount == "/etc/hostname" || mount == "/etc/resolv.conf":
			continue // single files bind-mounted into containers
		}
		found = append(found, disk{
			Disk{Mount: mount, UsedKB: used, TotalKB: total, UsedPercent: percent(float64(used), float64(used)+float64(avail))},
			source + "|" + f[i-3],
		})
	}
	// "/" sorts first and shorter paths precede their bind mounts.
	slices.SortStableFunc(found, func(a, b disk) int {
		if (a.Mount == "/") != (b.Mount == "/") {
			if a.Mount == "/" {
				return -1
			}
			return 1
		}
		return len(a.Mount) - len(b.Mount)
	})
	seen := map[string]bool{}
	var disks []Disk
	for _, d := range found {
		if !seen[d.key] {
			seen[d.key] = true
			disks = append(disks, d.Disk)
		}
	}
	if len(disks) > 1 {
		rest := disks
		if rest[0].Mount == "/" {
			rest = rest[1:]
		}
		slices.SortFunc(rest, func(a, b Disk) int { return strings.Compare(a.Mount, b.Mount) })
	}
	return disks
}
