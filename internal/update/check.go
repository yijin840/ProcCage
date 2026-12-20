package update

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

const repo = "yijin840/ProcCage"
const maxSize = 64 << 20

var limited = errors.New("GitHub API 请求受限")
var invalid = errors.New("更新包校验失败")

type release struct {
	Tag        string `json:"tag_name"`
	Draft      bool
	Prerelease bool
	Assets     []struct {
		Name, Digest string
		Size         int64
	}
}

func get(ctx context.Context, c *http.Client, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "ProcCage-Updater")
	res, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode == 403 || res.StatusCode == 429 {
		return nil, limited
	}
	if res.StatusCode != 200 || res.ContentLength > limit {
		return nil, errors.New("无法获取更新")
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, invalid
	}
	return b, nil
}

func Check(ctx context.Context, current string, progress func(string)) (*Package, error) {
	c := &http.Client{Timeout: 90 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		h := req.URL.Hostname()
		if len(via) > 5 || req.URL.Scheme != "https" || req.URL.User != nil || !(h == "github.com" || h == "api.github.com" || strings.HasSuffix(h, ".githubusercontent.com")) {
			return invalid
		}
		return nil
	}}
	return check(ctx, c, current, progress)
}
func check(ctx context.Context, c *http.Client, current string, progress func(string)) (*Package, error) {
	meta, err := get(ctx, c, "https://api.github.com/repos/"+repo+"/releases/latest", 1<<20)
	var r release
	var fallbackSum []byte
	if errors.Is(err, limited) {
		// The public release asset remains accessible when shared networks hit
		// the anonymous API limit. Only accept a stable, canonical archive name.
		fallbackSum, err = get(ctx, c, "https://github.com/"+repo+"/releases/latest/download/SHA256SUMS.txt", 8192)
		if err != nil {
			return nil, err
		}
		fields := strings.Fields(string(fallbackSum))
		if len(fields) != 2 || len(fields[0]) != 64 {
			return nil, invalid
		}
		r.Tag = strings.TrimSuffix(strings.TrimPrefix(fields[1], "ProcCage-"), "-windows-amd64.zip")
		if fields[1] != "ProcCage-"+r.Tag+"-windows-amd64.zip" {
			return nil, invalid
		}
	} else if err != nil {
		return nil, err
	} else if json.Unmarshal(meta, &r) != nil || r.Draft || r.Prerelease {
		return nil, invalid
	}
	if !semver.IsValid("v"+current) || !semver.IsValid(r.Tag) || semver.Canonical(r.Tag) != r.Tag || semver.Prerelease(r.Tag) != "" {
		return nil, invalid
	}
	if semver.Compare(r.Tag, "v"+current) <= 0 {
		return nil, nil
	}
	name := "ProcCage-" + r.Tag + "-windows-amd64.zip"
	base := "https://github.com/" + repo + "/releases/download/" + r.Tag + "/"
	fetch := func(file string, limit int64) ([]byte, error) {
		if fallbackSum != nil {
			if file == "SHA256SUMS.txt" {
				return fallbackSum, nil
			}
			return get(ctx, c, base+file, limit)
		}
		for _, a := range r.Assets {
			if a.Name != file {
				continue
			}
			if a.Size <= 0 || a.Size > limit || len(a.Digest) != 71 {
				return nil, invalid
			}
			b, err := get(ctx, c, base+file, a.Size)
			if err != nil {
				return nil, err
			}
			if int64(len(b)) != a.Size || fmt.Sprintf("sha256:%x", sha256.Sum256(b)) != a.Digest {
				return nil, invalid
			}
			return b, nil
		}
		return nil, invalid
	}
	progress(r.Tag)
	sum, err := fetch("SHA256SUMS.txt", 8192)
	if err != nil {
		return nil, err
	}
	b, err := fetch(name, maxSize)
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(string(sum))
	if len(fields) != 2 || fields[1] != name || fields[0] != fmt.Sprintf("%x", sha256.Sum256(b)) {
		return nil, invalid
	}
	return unpack(b, r.Tag)
}

// Only these release files may replace local files. Never extract arbitrary
// archive paths, settings, logs or additional executable content.
var files = []string{"bin/ProcCageHelper.exe", "bin/ProxyBridgeCore.dll", "bin/WinDivert.dll", "bin/WinDivert64.sys", "licenses/LICENSE-ProcCage-Apache-2.0.txt", "licenses/LICENSE-ProxyBridge-MIT.txt", "licenses/LICENSE-WinDivert-LGPLv3.txt", "CHANGELOG.md", "LICENSE", "README.md", "VERSION.txt", "ProcCage.exe"}

type Package struct {
	Tag     string
	content map[string][]byte
}

func unpack(b []byte, tag string) (*Package, error) {
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil || len(z.File) != len(files) {
		return nil, invalid
	}
	p := &Package{tag, map[string][]byte{}}
	allowed := map[string]bool{}
	for _, name := range files {
		allowed[name] = true
	}
	remaining := int64(maxSize)
	for _, f := range z.File {
		if !allowed[f.Name] || !f.Mode().IsRegular() || f.UncompressedSize64 > uint64(remaining) {
			return nil, invalid
		}
		delete(allowed, f.Name)
		r, err := f.Open()
		if err != nil {
			return nil, invalid
		}
		data, err := io.ReadAll(io.LimitReader(r, remaining+1))
		r.Close()
		remaining -= int64(len(data))
		if err != nil || remaining < 0 || len(data) == 0 {
			return nil, invalid
		}
		p.content[f.Name] = data
	}
	if !strings.HasPrefix(strings.TrimPrefix(string(p.content["VERSION.txt"]), "\ufeff"), "ProcCage "+tag+" ") {
		return nil, invalid
	}
	return p, nil
}
