package inspect

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/codexpert/omega/internal/sshx"
)

// dockerRunner runs scripts the way sshx does, but in a local container.
type dockerRunner struct{ args []string }

func (d dockerRunner) Script(ctx context.Context, _ sshx.Target, script string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", d.args...)
	cmd.Stdin = strings.NewReader(script)
	var errb strings.Builder
	cmd.Stderr = &errb
	out, err := cmd.Output()
	if err != nil {
		return string(out), errors.New(err.Error() + ": " + errb.String())
	}
	if errb.Len() > 0 {
		return string(out), errors.New("unexpected stderr: " + errb.String())
	}
	return string(out), nil
}

func (dockerRunner) Command(context.Context, sshx.Target, string) (string, error) {
	return "", errors.New("unused")
}

func (dockerRunner) Stream(context.Context, sshx.Target, string) (<-chan string, func() error, error) {
	return nil, nil, errors.New("unused")
}

func check(t *testing.T, r Runner, extra []string) (Metrics, Details) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	m, err := Collect(ctx, r, sshx.Target{})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%+v", m)
	if m.Hostname == "" || m.OS == "" || m.Kernel == "" || m.Uptime == 0 || m.CPUs == 0 ||
		m.MemTotalKB == 0 || m.MemUsedKB == 0 || m.MemUsedKB > m.MemTotalKB {
		t.Error("incomplete metrics")
	}
	if len(m.Disks) == 0 || m.Disks[0].Mount != "/" || m.Disks[0].TotalKB == 0 {
		t.Errorf("disks: %+v", m.Disks)
	}
	d, err := Inspect(ctx, r, sshx.Target{}, extra)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%+v", d)
	if len(d.Processes) == 0 {
		t.Error("no processes")
	}
	return m, d
}

func hasLog(d Details, name string) bool {
	for _, l := range d.Logs {
		if l.Name == name {
			return true
		}
	}
	return false
}

func TestDocker(t *testing.T) {
	if os.Getenv("OMEGA_DOCKER") != "1" {
		t.Skip("set OMEGA_DOCKER=1")
	}
	// A busy process, a log directory and a user without sudo.
	const setup = `mkdir -p /var/log/nginx /srv/app
echo x > /var/log/nginx/access.log; echo x > /srv/app/a.log
(while :; do :; done) >/dev/null 2>&1 &
sh -s; r=$?; kill $!; exit $r`
	for _, image := range []string{"debian:12-slim", "ubuntu:24.04", "almalinux:9", "alpine"} {
		for _, user := range []string{"root", "nobody"} {
			t.Run(image+"/"+user, func(t *testing.T) {
				t.Parallel()
				args := []string{"run", "--rm", "-i", image, "sh", "-c", setup}
				if user != "root" {
					args[len(args)-1] = strings.Replace(setup, "sh -s;", "su -s /bin/sh nobody -c 'sh -s';", 1)
				}
				_, d := check(t, dockerRunner{args}, []string{"/srv/*/*.log", "/nope/*"})
				if d.Systemd || len(d.Services) != 0 {
					t.Error("expected no systemd")
				}
				if !hasLog(d, "/var/log/nginx/access.log") || !hasLog(d, "/srv/app/a.log") {
					t.Errorf("logs: %+v", d.Logs)
				}
				if p := d.Processes[0]; p.CPU < 50 {
					t.Errorf("busiest process: %+v", p)
				}
			})
		}
	}
}

// TestSystemdHost runs against a container booted with systemd, named in
// OMEGA_SYSTEMD, with a failed unit called omega-fail.service.
func TestSystemdHost(t *testing.T) {
	name := os.Getenv("OMEGA_SYSTEMD")
	if name == "" {
		t.Skip("set OMEGA_SYSTEMD=<container>")
	}
	args := []string{"exec", "-i"}
	if u := os.Getenv("OMEGA_SYSTEMD_USER"); u != "" {
		args = append(args, "-u", u)
	}
	m, d := check(t, dockerRunner{append(args, name, "sh", "-s")}, nil)
	if len(m.FailedUnits) != 1 || m.FailedUnits[0] != "omega-fail.service" {
		t.Errorf("failed units: %v", m.FailedUnits)
	}
	if !d.Systemd || len(d.Services) == 0 || d.Services[0].Unit != "omega-fail.service" {
		t.Errorf("services: %+v", d.Services)
	}
	if !hasLog(d, "omega-fail.service") || len(d.Logs) == 0 || d.Logs[0].Kind != "journal" {
		t.Errorf("logs: %+v", d.Logs)
	}
}
