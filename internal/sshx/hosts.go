package sshx

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// ConfigHosts lists the concrete hosts in ~/.ssh/config and its includes.
func ConfigHosts(ignore []string) []Target {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	var out []Target
	for _, a := range aliases(filepath.Join(home, ".ssh", "config"), filepath.Join(home, ".ssh"), 0) {
		if slices.Contains(ignore, a) || slices.ContainsFunc(out, func(t Target) bool { return t.Alias == a }) {
			continue
		}
		out = append(out, resolve(a))
	}
	return out
}

func aliases(path, base string, depth int) []string {
	f, err := os.Open(path)
	if err != nil || depth > 8 {
		return nil
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		w := strings.Fields(strings.Replace(sc.Text(), "=", " ", 1))
		if len(w) < 2 || strings.HasPrefix(w[0], "#") {
			continue
		}
		switch strings.ToLower(w[0]) {
		case "host":
			for _, h := range w[1:] {
				if strings.HasPrefix(h, "#") {
					break
				}
				h = strings.Trim(h, `"`)
				if h != "" && !strings.ContainsAny(h, "*?!") && !strings.HasPrefix(h, "-") {
					out = append(out, h)
				}
			}
		case "include":
			for _, p := range w[1:] {
				p = expandHome(strings.Trim(p, `"`))
				if !filepath.IsAbs(p) {
					p = filepath.Join(base, p)
				}
				files, _ := filepath.Glob(p)
				for _, f := range files {
					out = append(out, aliases(f, base, depth+1)...)
				}
			}
		}
	}
	return out
}

func resolve(alias string) Target {
	t := Target{Alias: alias, Host: alias}
	b, err := exec.Command("ssh", "-G", "--", alias).Output()
	if err != nil {
		return t
	}
	for l := range strings.Lines(string(b)) {
		k, v, _ := strings.Cut(strings.TrimSpace(l), " ")
		switch k {
		case "hostname":
			t.Host = v
		case "user":
			t.User = v
		case "port":
			t.Port, _ = strconv.Atoi(v)
		case "proxyjump", "proxycommand":
			t.Proxied = t.Proxied || v != "none"
		}
	}
	return t
}
