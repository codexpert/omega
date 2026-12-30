package selfupdate

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"regexp"
	"runtime"
	"strings"
	"time"
)

var tagRE = regexp.MustCompile(`^v[0-9]+(\.[0-9]+)*$`)

const maxDownload = 200 << 20

// latest returns the newest release's tag. The web address is used rather than
// the API, which allows few requests without a login.
func (u *Updater) latest(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u.Site+"/releases/latest", nil)
	if err != nil {
		return "", err
	}
	c := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		return "", err
	}
	res.Body.Close()
	tag := path.Base(res.Header.Get("Location"))
	if res.StatusCode/100 != 3 || !tagRE.MatchString(tag) {
		return "", fmt.Errorf("found no release at %s/releases (HTTP %d)", u.Site, res.StatusCode)
	}
	return tag, nil
}

func (u *Updater) download(ctx context.Context, tag, file string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.Site+"/releases/download/"+tag+"/"+file, nil)
	if err != nil {
		return nil, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("could not download %s (HTTP %d)", file, res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxDownload+1))
	if err == nil && len(b) > maxDownload {
		err = fmt.Errorf("%s is too big", file)
	}
	return b, err
}

func (u *Updater) fromRelease(ctx context.Context, w io.Writer) error {
	fmt.Fprintln(w, "Checking for updates")
	tag, err := u.latest(ctx)
	if err != nil {
		return err
	}
	if tag == "v"+u.Version {
		fmt.Fprintf(w, "Already up to date (%s)\n", u.Version)
		return nil
	}
	fmt.Fprintf(w, "Downloading %s\nWhat is new: %s/releases/tag/%s\n", tag, u.Site, tag)
	return u.replace(ctx, w, func(next string) error {
		file := fmt.Sprintf("omega-%s-%s.gz", runtime.GOOS, runtime.GOARCH)
		sums, err := u.download(ctx, tag, "checksums.txt")
		if err != nil {
			return err
		}
		packed, err := u.download(ctx, tag, file)
		if err != nil {
			return err
		}
		if sum := sha256.Sum256(packed); !listed(string(sums), file, hex.EncodeToString(sum[:])) {
			return errors.New("the download is damaged")
		}
		z, err := gzip.NewReader(bytes.NewReader(packed))
		if err != nil {
			return err
		}
		f, err := os.OpenFile(next, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
		if err != nil {
			return err
		}
		n, err := io.Copy(f, io.LimitReader(z, maxDownload))
		if n == maxDownload {
			err = errors.New("the new program is too big")
		}
		return errors.Join(err, f.Close())
	})
}

func listed(sums, file, sum string) bool {
	for _, l := range strings.Split(sums, "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[1] == file {
			return f[0] == sum
		}
	}
	return false
}
