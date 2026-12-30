package sshx

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestQuoteSurvivesTheShell(t *testing.T) {
	for _, s := range []string{"a b", "it's", `$(id) "x" \ ; rm -rf`, "-n", ""} {
		out, err := exec.Command("sh", "-c", "printf %s "+Quote(s)).Output()
		if err != nil || string(out) != s {
			t.Errorf("%q became %q (%v)", s, out, err)
		}
	}
}

func TestArgs(t *testing.T) {
	c := &Client{socketDir: "/tmp/x"}
	a, err := c.args(Target{Host: "10.0.0.1", User: "root", Port: 2222}, true, "sh -s")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(a, "BatchMode=yes") || !strings.HasSuffix(strings.Join(a, " "), "-l root -p 2222 -- 10.0.0.1 sh -s") {
		t.Errorf("args: %v", a)
	}
	if a, _ := c.args(Target{Alias: "web", Host: "10.0.0.1", User: "x", Port: 1}, true); !strings.HasSuffix(strings.Join(a, " "), "-- web") || slices.Contains(a, "-l") {
		t.Errorf("an alias must leave the settings to ssh: %v", a)
	}
	for _, bad := range []Target{{}, {Host: "-oProxyCommand=id"}, {Host: "h", User: "-x"}} {
		if _, err := c.args(bad, true); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestAliases(t *testing.T) {
	d := t.TempDir()
	write := func(n, s string) {
		if err := os.WriteFile(filepath.Join(d, n), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("config", "Include more\nInclude config\nHost web *.internal !old db # note\n  HostName 1.2.3.4\nHost=eq\n# Host nope\n")
	write("more", "Host extra\n")
	got := aliases(filepath.Join(d, "config"), d, 0)
	slices.Sort(got)
	if got = slices.Compact(got); !slices.Equal(got, []string{"db", "eq", "extra", "web"}) {
		t.Errorf("got %v", got)
	}
}
