package inspect

import (
	"context"
	"errors"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/codexpert/omega/internal/sshx"
)

type fake struct {
	dockerRunner
	out string
	err error
}

func (f fake) Script(context.Context, sshx.Target, string) (string, error) { return f.out, f.err }

const metricsOut = `motd noise
@@omega s1
100.00 1.0
cpu  100 0 100 700 100 0 0 0 50 0
Inter-|   Receive
 face |bytes packets
    lo: 999 1 0 0 0 0 0 0 999 1 0 0 0 0 0 0
  eth0:1000 1 0 0 0 0 0 0 2000 1 0 0 0 0 0 0
veth12: 1 1 0 0 0 0 0 0 1 1 0 0 0 0 0 0
@@omega s2
102.00 1.0
cpu  130 0 110 740 100 0 0 20 50 0
  eth0: 5000 1 0 0 0 0 0 0 3000 1 0 0 0 0 0 0
@@omega hostname
web` + "\x1b]0;pwned\x07\x1b[31m-1" + `
@@omega os
NAME=x
PRETTY_NAME="Ubuntu 24.04.1 LTS"
@@omega loadavg
0.50 0.25 nan 1/100 5
@@omega meminfo
MemTotal:  1000 kB
MemFree:    100 kB
Buffers:     50 kB
Cached:     250 kB
SwapTotal:  500 kB
SwapFree:   400 kB
@@omega df
Filesystem     Type     1024-blocks   Used Available Capacity Mounted on
udev           devtmpfs        1000      0      1000       0% /dev
/dev/sda1      ext4            1000    600       200      75% /
/dev/sdb1      ext4            2000    100      1900       5% /srv/my data
/dev/sdb1      ext4            2000    100      1900       5% /var/lib/kubelet/bind
overlay        overlay         1000    600       200      75% /var/lib/docker/overlay2/x/merged
//nas/My Share cifs            3000      1      2999       1% /mnt/nas
/dev/loop0     squashfs          60     60         0     100% /snap/core/1
@@omega failed
● nginx.service loaded failed failed A web server
@@omega reboot
yes
@@omega end
`

func TestCollect(t *testing.T) {
	m, err := Collect(context.Background(), fake{out: metricsOut}, sshx.Target{})
	if err != nil {
		t.Fatal(err)
	}
	// 80 busy + idle ticks: 100 total, 40 idle, 20 steal.
	if m.CPUPercent != 60 || m.StealPercent != 20 {
		t.Errorf("cpu %v steal %v", m.CPUPercent, m.StealPercent)
	}
	if m.RxBytesPerSec != 2000 || m.TxBytesPerSec != 500 {
		t.Errorf("net %v %v", m.RxBytesPerSec, m.TxBytesPerSec)
	}
	if m.MemUsedKB != 600 || m.SwapUsedKB != 100 { // no MemAvailable
		t.Errorf("mem %v swap %v", m.MemUsedKB, m.SwapUsedKB)
	}
	if m.Hostname != "web-1" || m.OS != "Ubuntu 24.04.1 LTS" || m.Load != [3]float64{0.5, 0.25, 0} || !m.RebootRequired {
		t.Errorf("%+v", m)
	}
	want := []Disk{
		{"/", 600, 1000, 75},
		{"/mnt/nas", 1, 3000, 100.0 / 3000},
		{"/srv/my data", 100, 2000, 5},
	}
	if !reflect.DeepEqual(m.Disks, want) {
		t.Errorf("disks %+v", m.Disks)
	}
	if !reflect.DeepEqual(m.FailedUnits, []string{"nginx.service"}) {
		t.Errorf("failed %v", m.FailedUnits)
	}
}

func TestDisksWithoutTypes(t *testing.T) {
	got := parseDisks(strings.Split(`Filesystem 1024-blocks Used Available Capacity Mounted on
overlay 100 10 90 10% /
tmpfs 100 0 100 0% /run
/dev/vda1 100 50 50 50% /data`, "\n"), []string{"overlay / overlay rw 0 0", "tmpfs /run tmpfs rw 0 0", "/dev/vda1 /data ext4 rw 0 0"})
	if len(got) != 2 || got[0].Mount != "/" || got[1].Mount != "/data" {
		t.Errorf("%+v", got)
	}
}

func TestErrors(t *testing.T) {
	want := errors.New("boom")
	if _, err := Collect(context.Background(), fake{err: want}, sshx.Target{}); err != want {
		t.Error(err)
	}
	if _, err := Inspect(context.Background(), fake{err: want}, sshx.Target{}, nil); err != want {
		t.Error(err)
	}
	if _, err := Collect(context.Background(), fake{out: "This account is not available."}, sshx.Target{}); err == nil {
		t.Error("garbage accepted")
	}
}

func TestServices(t *testing.T) {
	b, err := os.ReadFile("testdata/systemctl-services.txt") // AlmaLinux 9
	if err != nil {
		t.Fatal(err)
	}
	got := parseServices(strings.Split(string(b), "\n"))
	if len(got) < 20 {
		t.Fatalf("%d services", len(got))
	}
	if got[0] != (Service{"omega-fail.service", "failed", "failed", "Always fails"}) ||
		got[1] != (Service{"systemd-journald.service", "active", "running", "Journal Service"}) {
		t.Errorf("order: %+v", got[:2])
	}
	for _, s := range got {
		if s.Unit == "syslog.service" {
			t.Error("kept a not-found unit")
		}
	}
}

func stat(pid, comm, ticks, start, rss string) string {
	return pid + " (" + comm + ") S 1 1 1 0 -1 0 0 0 0 0 " + ticks + " 0 0 0 20 0 1 0 " + start + " 1000 " + rss + " 0"
}

func TestDetails(t *testing.T) {
	out := strings.Join([]string{
		"@@omega p1", "10.0 1", stat("1", "init", "0", "1", "1"), stat("7", "a) b", "100", "5", "25"), stat("8", "old", "0", "5", "1"),
		"@@omega memtotal", "MemTotal: 1000 kB",
		"@@omega systemd", "journal",
		"@@omega services", "web.service loaded active running Web",
		"-x.service loaded failed failed bad",
		"@@omega docker", "0123456789abcdef\tweb\tnginx:1\trunning\tUp 3 days (healthy)", "bad line", "ff\tev\x1b[1mil\ti\trunning\tUp",
		"@@omega podman", "abc\t[db]\tpg\texited\tExited (0)",
		"@@omega ps", "  PID USER COMMAND", "    7 www-data nginx: \x1b[2Jworker  process",
		"@@omega files", "/var/log/syslog", "/var/log/syslog", "relative", "/tmp/a\x1bb",
		"@@omega p2", "12.0 1", stat("1", "init", "0", "1", "1"), stat("7", "a) b", "300", "5", "25"), stat("8", "new", "900", "11", "1"),
		"@@omega end",
	}, "\n")
	d, err := Inspect(context.Background(), fake{out: out}, sshx.Target{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantProcs := []Process{{7, "www-data", 100, 10, "nginx: worker process"}, {1, "", 0, 0.4, "init"}}
	if !reflect.DeepEqual(d.Processes, wantProcs) {
		t.Errorf("processes %+v", d.Processes)
	}
	wantContainers := []Container{
		{"0123456789ab", "web", "nginx:1", "running", "Up 3 days (healthy)", "docker", false},
		{"abc", "db", "pg", "exited", "Exited (0)", "podman", false},
	}
	if !reflect.DeepEqual(d.Containers, wantContainers) {
		t.Errorf("containers %+v", d.Containers)
	}
	wantLogs := []LogSource{
		{Label: "journal", Kind: "journal"},
		{Label: "journal errors", Kind: "journal", ErrOnly: true},
		{Label: "web.service", Kind: "unit", Name: "web.service"},
		{Label: "docker web", Kind: "container", Name: "web", Engine: "docker"},
		{Label: "podman db", Kind: "container", Name: "db", Engine: "podman"},
		{Label: "/var/log/syslog", Kind: "file", Name: "/var/log/syslog"},
	}
	if !d.Systemd || !reflect.DeepEqual(d.Logs, wantLogs) {
		t.Errorf("logs %+v", d.Logs)
	}
}

func TestUnsafeGlobsAreDropped(t *testing.T) {
	s := inspectScript([]string{"/ok/*.log", "/x;rm -rf /", "/$(id)", "relative"})
	if !strings.Contains(s, "/ok/*.log") || strings.Contains(s, "rm -rf") || strings.Contains(s, "$(id)") || strings.Contains(s, " relative") {
		t.Error("glob filtering")
	}
}

func FuzzParse(f *testing.F) {
	f.Add(metricsOut)
	f.Add("@@omega p1\n1\n1 ) (\n@@omega p2\n2\n1 () S\n@@omega df\n1 2 3 4% /\n@@omega docker\n\t\t\t\t")
	f.Fuzz(func(t *testing.T, out string) {
		s := sections(out)
		m := parseMetrics(s)
		for _, v := range []float64{m.CPUPercent, m.StealPercent, m.RxBytesPerSec, m.TxBytesPerSec, m.Load[0]} {
			if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
				t.Fatalf("bad number %v", v)
			}
		}
		d := parseDetails(s)
		// Reach the parsers whatever the section names were.
		all := strings.Split(out, "\n")
		parseDisks(all, all)
		parseServices(all)
		parseContainers("docker", all)
		parseStats(all)
		parseSample(all)
		for _, l := range d.Logs {
			if strings.ContainsAny(l.Name+l.Label, "\x1b\n\r\x00") {
				t.Fatalf("control characters in %q", l.Label)
			}
		}
	})
}
