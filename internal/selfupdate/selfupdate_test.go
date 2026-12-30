package selfupdate

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// world is a small stand-in for Omega on "GitHub", with a checkout of it.
type world struct {
	t           *testing.T
	author, src string // where new commits are made; the user's checkout
	u           *Updater
}

func sh(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	c := exec.Command(name, args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (w *world) commit(says, extra string) {
	w.t.Helper()
	file := filepath.Join(w.author, "cmd", "omega", "main.go")
	if err := os.WriteFile(file, []byte("package main\n\nfunc main() { println2(\""+says+"\")"+extra+" }\n"), 0o600); err != nil {
		w.t.Fatal(err)
	}
	sh(w.t, w.author, "git", "add", "-A")
	sh(w.t, w.author, "git", "commit", "-qm", "say "+says)
	sh(w.t, w.author, "git", "push", "-q", "origin", "main")
}

func (w *world) says() string { w.t.Helper(); return sh(w.t, "", w.u.Exe) }

// built records what the program was built from, as New would.
func (w *world) built() {
	w.u.Revision, w.u.Modified = sh(w.t, w.src, "git", "rev-parse", "HEAD"), false
}

func (w *world) update() (string, error) {
	var b strings.Builder
	err := w.u.Update(context.Background(), &b)
	return b.String(), err
}

func (w *world) available() bool {
	w.t.Helper()
	ok, err := w.u.Available(context.Background())
	if err != nil {
		w.t.Fatal(err)
	}
	return ok
}

func setup(t *testing.T) *world {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(d, "gitconfig"))
	for k, v := range map[string]string{"user.name": "t", "user.email": "t@example.com", "init.defaultBranch": "main"} {
		sh(t, d, "git", "config", "--global", k, v)
	}
	w := &world{t: t, author: filepath.Join(d, "author"), src: filepath.Join(d, "src")}
	hub := filepath.Join(d, "hub.git")
	sh(t, d, "git", "init", "-q", "--bare", hub)
	sh(t, d, "git", "clone", "-q", hub, w.author)
	if err := os.MkdirAll(filepath.Join(w.author, "cmd", "omega"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"go.mod": "module " + module + "\n\ngo 1.24\n", ".gitignore": "/bin/\n",
		"cmd/omega/say.go": "package main\n\nimport \"fmt\"\n\nfunc println2(s string) { fmt.Println(s) }\n",
	} {
		if err := os.WriteFile(filepath.Join(w.author, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w.commit("omega one", "")
	sh(t, d, "git", "clone", "-q", hub, w.src)
	w.u = &Updater{Exe: filepath.Join(w.src, "bin", "omega"), Source: w.src}
	sh(t, w.src, "go", "build", "-o", w.u.Exe, "./cmd/omega")
	w.built()
	return w
}

func TestUpdate(t *testing.T) {
	w := setup(t)
	if w.available() {
		t.Error("nothing is new yet")
	}
	if out, err := w.update(); err != nil || !strings.Contains(out, "Already up to date") {
		t.Fatalf("%v\n%s", err, out)
	}

	w.commit("omega two", "")
	if !w.available() {
		t.Error("the new commit was not noticed")
	}
	out, err := w.update()
	if err != nil || !strings.Contains(out, "say omega two") || !strings.Contains(out, "Updated to omega two") || w.says() != "omega two" {
		t.Fatalf("%v, program says %q\n%s", err, w.says(), out)
	}
	w.built()
	if w.available() {
		t.Error("still offers an update after updating")
	}
	if l, _ := os.ReadDir(filepath.Dir(w.u.Exe)); len(l) != 1 {
		t.Errorf("left files behind: %v", l)
	}

	// Pulled by hand but not rebuilt.
	w.commit("omega three", "")
	sh(t, w.src, "git", "pull", "-q")
	if out, err := w.update(); err != nil || w.says() != "omega three" {
		t.Errorf("%v, program says %q\n%s", err, w.says(), out)
	}
}

func TestABadVersionIsNotInstalled(t *testing.T) {
	w := setup(t)
	w.commit("omega broken", "; oops")
	if _, err := w.update(); err == nil || !strings.Contains(err.Error(), "does not build") || w.says() != "omega one" {
		t.Errorf("%v, program says %q", err, w.says())
	}
	w.commit("crash", "; panic(1)")
	if _, err := w.update(); err == nil || !strings.Contains(err.Error(), "does not start") || w.says() != "omega one" {
		t.Errorf("%v, program says %q", err, w.says())
	}
	w.commit("omega fixed", "")
	if _, err := w.update(); err != nil || w.says() != "omega fixed" {
		t.Errorf("%v, program says %q", err, w.says())
	}
}

func TestLocalWorkIsKept(t *testing.T) {
	w := setup(t)
	file := filepath.Join(w.src, "cmd", "omega", "say.go")
	mine := "package main\n\nimport \"fmt\"\n\nfunc println2(s string) { fmt.Println(s, \"mine\") }\n"
	if err := os.WriteFile(file, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	w.commit("omega two", "")
	head := sh(t, w.src, "git", "rev-parse", "HEAD")
	refused := func(why string) {
		t.Helper()
		if _, err := w.update(); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("want %q, got %v", why, err)
		}
		if b, _ := os.ReadFile(file); string(b) != mine || w.says() != "omega one" {
			t.Error("local work or the program changed")
		}
	}
	refused("not committed")
	if sh(t, w.src, "git", "rev-parse", "HEAD") != head {
		t.Error("the checkout moved")
	}
	sh(t, w.src, "git", "commit", "-qam", "mine")
	refused("not on GitHub")
	sh(t, w.src, "git", "switch", "-qc", "feature")
	refused("switch main")
}

// A program outside any checkout is downloaded from the newest release.
func TestUpdateFromRelease(t *testing.T) {
	file := fmt.Sprintf("omega-%s-%s.gz", runtime.GOOS, runtime.GOARCH)
	tag, program, sum := "v0.1.7", "#!/bin/sh\necho omega 0.1.7\n", ""
	mux := http.NewServeMux()
	mux.HandleFunc("/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		if tag == "" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/releases/tag/"+tag, http.StatusFound)
	})
	pack := func() []byte {
		var b bytes.Buffer
		z := gzip.NewWriter(&b)
		z.Write([]byte(program))
		z.Close()
		return b.Bytes()
	}
	mux.HandleFunc("/releases/download/v0.1.7/"+file, func(w http.ResponseWriter, _ *http.Request) { w.Write(pack()) })
	mux.HandleFunc("/releases/download/v0.1.7/checksums.txt", func(w http.ResponseWriter, _ *http.Request) {
		s := sha256.Sum256(pack())
		fmt.Fprintf(w, "%s  omega-other.gz\n%s  %s\n", strings.Repeat("0", 64), cmp.Or(sum, hex.EncodeToString(s[:])), file)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	exe := filepath.Join(t.TempDir(), "omega")
	old := func() {
		if err := os.WriteFile(exe, []byte("#!/bin/sh\necho omega 0.1.6\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	old()
	w := &world{t: t, u: &Updater{Exe: exe, Version: "0.1.6", Site: srv.URL}}

	sum = strings.Repeat("1", 64)
	if _, err := w.update(); err == nil || !strings.Contains(err.Error(), "damaged") || w.says() != "omega 0.1.6" {
		t.Errorf("damaged: %v, says %q", err, w.says())
	}
	sum, program = "", "#!/bin/sh\nexit 3\n"
	if _, err := w.update(); err == nil || !strings.Contains(err.Error(), "does not start") || w.says() != "omega 0.1.6" {
		t.Errorf("broken: %v, says %q", err, w.says())
	}
	program = "#!/bin/sh\necho omega 0.1.7\n"
	if !w.u.Known() || !w.available() {
		t.Error("no update offered")
	}
	if out, err := w.update(); err != nil || !strings.Contains(out, "Updated to omega 0.1.7") || w.says() != "omega 0.1.7" {
		t.Errorf("%v\n%s", err, out)
	}
	w.u.Version = "0.1.7"
	if out, err := w.update(); err != nil || !strings.Contains(out, "Already up to date") || w.available() {
		t.Errorf("%v\n%s", err, out)
	}
	if l, _ := os.ReadDir(filepath.Dir(exe)); len(l) != 1 {
		t.Errorf("left files behind: %v", l)
	}
	for _, tag = range []string{"", "../evil"} {
		if _, err := w.u.Available(context.Background()); err == nil {
			t.Errorf("tag %q accepted", tag)
		}
	}
	if (&Updater{Version: "dev"}).Known() {
		t.Error("a program built by hand has no version to compare")
	}
}

func TestCheckout(t *testing.T) {
	w := setup(t)
	if checkout(filepath.Join(w.src, "bin")) != w.src || checkout(t.TempDir()) != "" {
		t.Error("checkout found the wrong folder")
	}
}

func TestVersionAndText(t *testing.T) {
	if v := Version("1.0"); !strings.HasPrefix(v, "1.0") {
		t.Error(v)
	}
	if s := printable("a\x1b[31mb\nc\u009b"); s != "a[31mb\nc" {
		t.Errorf("%q", s)
	}
}
