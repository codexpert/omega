package tui_test

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// shot saves a screen for a person to look at when OMEGA_SHOTS is set.
func shot(x *terminal, name string) string {
	time.Sleep(150 * time.Millisecond)
	s := x.screen()
	if d := os.Getenv("OMEGA_SHOTS"); d != "" {
		_ = os.WriteFile(filepath.Join(d, name+".txt"), []byte(s), 0o600)
	}
	return s
}

// TestGitHubLive reads real issues with the user's gh login. read_only is on,
// so no key press here can change anything.
func TestGitHubLive(t *testing.T) {
	if os.Getenv("OMEGA_LIVE") != "1" {
		t.Skip("set OMEGA_LIVE=1")
	}
	h := home(t, "github: {orgs: [thrivedesk, converslabs, themexpert]}\nssh: {import_config: false}\nread_only: true\n")
	x := start(t, 150, 40, "OMEGA_HOME="+h)
	x.keys("3")
	x.wait("updated", 90*time.Second)
	shot(x, "gh-prs")
	x.keys("/failing" + enter)
	shot(x, "gh-failing")
	x.keys(enter)
	x.wait("Checks", 30*time.Second)
	shot(x, "gh-pr")
	x.keys("a")
	if s := shot(x, "gh-menu"); strings.Contains(s, "  2  ") {
		t.Error("read-only mode still offers write actions")
	}
	x.keys(esc)
	time.Sleep(200 * time.Millisecond)
	x.keys("3i")
	x.wait("AUTHOR", 3*time.Second)
	shot(x, "gh-issues")
	x.keys("1")
	x.wait("Needs attention", 3*time.Second)
	shot(x, "overview")
}

// TestCloudflareLive opens a real account, named by OMEGA_LIVE_CLOUDFLARE and
// already saved with "omega auth add". read_only is on.
func TestCloudflareLive(t *testing.T) {
	name := os.Getenv("OMEGA_LIVE_CLOUDFLARE")
	if name == "" {
		t.Skip("set OMEGA_LIVE_CLOUDFLARE to an account name")
	}
	h := home(t, "github: {orgs: []}\nssh: {import_config: false}\nread_only: true\n")
	if err := os.WriteFile(filepath.Join(h, "accounts.yaml"), []byte("- {name: "+name+", type: cloudflare}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	x := start(t, 160, 45, "OMEGA_HOME="+h)
	x.wait("% cached", 60*time.Second)
	shot(x, "cf-overview")
	x.keys("4oo")
	x.wait("sorted by failures", 3*time.Second)
	shot(x, "cf-list")
	x.keys("ooo" + enter)
	x.wait("Busiest paths", 60*time.Second)
	shot(x, "cf-traffic")
	x.keys("tt")
	x.wait("last 30 days", 3*time.Second)
	x.wait("Busiest paths", 60*time.Second)
	shot(x, "cf-month")
	x.keys("\t")
	x.wait("CONTENT", 30*time.Second)
	shot(x, "cf-dns")
	x.keys("\t")
	x.wait("REQUEST", 30*time.Second)
	shot(x, "cf-security")
	x.keys(enter)
	x.wait("User agent", 3*time.Second)
	shot(x, "cf-event")
	x.keys(esc)
	time.Sleep(200 * time.Millisecond)
	x.keys("\t")
	x.wait("Minimum TLS", 30*time.Second)
	shot(x, "cf-settings")
	x.keys("a")
	x.wait("read_only is on", 3*time.Second)
}

// TestPostmarkLive is the same for OMEGA_LIVE_POSTMARK. It opens the busiest server.
func TestPostmarkLive(t *testing.T) {
	name := os.Getenv("OMEGA_LIVE_POSTMARK")
	if name == "" {
		t.Skip("set OMEGA_LIVE_POSTMARK to an account name")
	}
	h := home(t, "github: {orgs: []}\nssh: {import_config: false}\nread_only: true\n")
	if err := os.WriteFile(filepath.Join(h, "accounts.yaml"), []byte("- {name: "+name+", type: postmark}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	x := start(t, 160, 45, "OMEGA_HOME="+h)
	x.wait("% bounced", 60*time.Second)
	shot(x, "pm-overview")
	x.keys("4o")
	x.wait("sorted by volume", 3*time.Second)
	shot(x, "pm-list")
	x.keys(enter)
	x.wait("Why mail failed", 60*time.Second)
	shot(x, "pm-sending")
	x.keys("t")
	x.wait("last 30 days", 3*time.Second)
	x.wait("Why mail failed", 60*time.Second)
	shot(x, "pm-month")
	for _, p := range []struct{ head, name string }{{"SUBJECT", "pm-messages"}, {"REASON", "pm-bounces"}, {"ADDED BY", "pm-suppressed"}, {"SMTP sending", "pm-settings"}} {
		x.keys("\t")
		x.wait(p.head, 60*time.Second)
		shot(x, p.name)
		if p.name == "pm-messages" {
			x.keys(enter)
			x.wait("Message ID", 5*time.Second)
			time.Sleep(3 * time.Second)
			shot(x, "pm-message")
			x.keys(esc)
			time.Sleep(200 * time.Millisecond)
		}
	}
}

// TestPostshibaLive is the same for OMEGA_LIVE_POSTSHIBA. It opens the team.
func TestPostshibaLive(t *testing.T) {
	name := os.Getenv("OMEGA_LIVE_POSTSHIBA")
	if name == "" {
		t.Skip("set OMEGA_LIVE_POSTSHIBA to an account name")
	}
	h := home(t, "github: {orgs: []}\nssh: {import_config: false}\nread_only: true\n")
	if err := os.WriteFile(filepath.Join(h, "accounts.yaml"), []byte("- {name: "+name+", type: postshiba}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	x := start(t, 160, 45, "OMEGA_HOME="+h)
	x.wait("% bounced", 60*time.Second)
	shot(x, "ps-overview")
	x.keys("4o")
	x.wait("sorted by volume", 3*time.Second)
	shot(x, "ps-list")
	x.keys(enter)
	x.wait("Why mail was retried", 60*time.Second)
	shot(x, "ps-sending")
	x.keys("t")
	x.wait("last 30 days", 3*time.Second)
	x.wait("Why mail was retried", 60*time.Second)
	shot(x, "ps-month")
	for _, p := range []struct{ head, name string }{{"DETAILS", "ps-messages"}, {"REASON", "ps-failures"}, {"ADDRESS", "ps-suppressed"}, {"Message storage", "ps-settings"}} {
		x.keys("\t")
		x.wait(p.head, 60*time.Second)
		shot(x, p.name)
		if p.name == "ps-failures" {
			x.keys(enter)
			x.wait("Message ID", 5*time.Second)
			shot(x, "ps-message")
			x.keys(esc)
			time.Sleep(200 * time.Millisecond)
		}
	}
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestServers drives the app against two throwaway servers over real SSH.
func TestServers(t *testing.T) {
	if os.Getenv("OMEGA_DOCKER") != "1" {
		t.Skip("set OMEGA_DOCKER=1")
	}
	const image = "omega-tui-test"
	docker(t, "build", "-q", "-t", image, "../../test/vps")
	t.Cleanup(func() { _ = exec.Command("docker", "rmi", image).Run() })
	h := home(t, "")
	key := filepath.Join(h, "key")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	pub, _ := os.ReadFile(key + ".pub")
	run := func(user string, opts ...string) (id string, port string) {
		id = docker(t, append([]string{"run", "-d", "-p", "127.0.0.1::22"}, opts...)...)
		t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", id).Run() })
		dir := "/root/.ssh"
		if user != "root" {
			dir = "/home/" + user + "/.ssh"
		}
		docker(t, "exec", id, "sh", "-c", fmt.Sprintf("mkdir -p %s && echo '%s' > %s/authorized_keys && chown -R %s %s && chmod 700 %s && chmod 600 %s/authorized_keys",
			dir, strings.TrimSpace(string(pub)), dir, user, dir, dir, dir))
		_, port, _ = net.SplitHostPort(docker(t, "port", id, "22/tcp"))
		for range 100 {
			if c, err := net.Dial("tcp", "127.0.0.1:"+port); err == nil {
				c.Close()
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		return
	}
	web, webPort := run("root", "--privileged", "--cgroupns=private", "--tmpfs", "/run", "--tmpfs", "/tmp", image, "/sbin/init")
	docker(t, "exec", web, "systemctl", "start", "omega-ok.service")
	_, dbPort := run("deploy", image)
	cfg := fmt.Sprintf(`github: {orgs: []}
ssh: {import_config: false}
refresh: {metrics: 5s}
servers:
  - {name: web-1, host: 127.0.0.1, port: %s, user: root, key: %s, provider: demo}
  - {name: db-1, host: localhost, port: %s, user: deploy, key: %s, provider: demo}
  - {name: gone-1, host: 127.0.0.2, port: 1, user: root, key: %s, provider: demo}
`, webPort, key, dbPort, key, key)
	if err := os.WriteFile(filepath.Join(h, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	// A wrapper keeps the user's own SSH config and known_hosts out of the test.
	bin := filepath.Join(h, "bin")
	_ = os.Mkdir(bin, 0o700)
	wrapper := fmt.Sprintf("#!/bin/sh\nexec /usr/bin/ssh -F /dev/null -o IdentitiesOnly=yes -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=%s/known \"$@\"\n", h)
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(wrapper), 0o700); err != nil {
		t.Fatal(err)
	}
	x := start(t, 150, 40, "OMEGA_HOME="+h, "PATH="+bin+":"+os.Getenv("PATH"))

	x.keys("2")
	x.wait("UPTIME", 5*time.Second)
	x.wait("3 servers", 5*time.Second)
	for end := time.Now().Add(20 * time.Second); strings.Count(x.screen(), "%") < 6; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no metrics:\n%s", x.screen())
		}
	}
	time.Sleep(6 * time.Second) // a second round, for the graph
	shot(x, "servers")

	// Run one command on two marked servers. db-1 sorts first, web-1 last.
	x.keys("g jj !")
	x.wait("Run a command", 3*time.Second)
	x.keys("echo hi from $(whoami)" + enter)
	x.wait("Run on 2 servers?", 3*time.Second)
	x.keys("y")
	x.wait("hi from root", 10*time.Second)
	x.wait("hi from deploy", 10*time.Second)
	shot(x, "run")

	x.keys("2G" + enter)
	x.wait("SERVICE", 15*time.Second)
	shot(x, "server")
	x.keys("/omega-ok" + enter + enter)
	x.wait("restart", 3*time.Second)
	before := docker(t, "exec", web, "systemctl", "show", "-p", "MainPID", "--value", "omega-ok.service")
	x.keys("2")
	x.wait("restart omega-ok.service?", 3*time.Second)
	shot(x, "confirm")
	x.keys("y")
	x.wait("restart done", 20*time.Second)
	if after := docker(t, "exec", web, "systemctl", "show", "-p", "MainPID", "--value", "omega-ok.service"); after == before || after == "0" {
		t.Errorf("service was not restarted: pid %s -> %s", before, after)
	}

	x.keys("l")
	x.wait("following", 10*time.Second)
	x.keys(esc)
	time.Sleep(200 * time.Millisecond)
	x.keys("L")
	x.wait("Choose a log", 5*time.Second)
	x.wait("journal", 10*time.Second)
	shot(x, "log-picker")
	x.keys(enter)
	x.wait("following", 10*time.Second)
	docker(t, "exec", web, "logger", "live line 4242")
	x.wait("live line 4242", 8*time.Second)
	docker(t, "exec", web, "logger", "ERROR something broke 777")
	x.wait("something broke 777", 8*time.Second)
	x.keys("e")
	if s := shot(x, "logs"); strings.Contains(s, "live line 4242") {
		t.Error("the errors-only filter still shows ordinary lines")
	}

	// The reboot dialog must not act until the name is typed in full.
	x.keys("2p")
	x.wait("Power:", 3*time.Second)
	x.keys(enter)
	x.wait("Type web-1", 3*time.Second)
	x.keys("y" + enter)
	time.Sleep(300 * time.Millisecond)
	if s := shot(x, "reboot"); !strings.Contains(s, "Type web-1") {
		t.Error("the reboot dialog closed without the server name")
	}
	x.keys(esc)
	time.Sleep(200 * time.Millisecond)

	x.keys("5")
	x.wait("3 actions", 3*time.Second)
	x.wait("omega-ok.service", 3*time.Second)
	if s := shot(x, "activity"); strings.Contains(s, "reboot") {
		t.Error("a reboot was recorded")
	}
	x.keys("1")
	x.wait("Needs attention", 3*time.Second)
	shot(x, "overview-servers")
	x.keys("q")
	time.Sleep(3 * time.Second)
	if out := docker(t, "exec", web, "sh", "-c", "pgrep -a journalctl || true"); out != "" {
		t.Errorf("left running on the server: %s", out)
	}
}
