package update

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func archive(t *testing.T, first string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for i, name := range files {
		if i == 0 {
			name = first
		}
		f, e := w.Create(name)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = io.WriteString(f, "ProcCage v1.0.10 test"); e != nil {
			t.Fatal(e)
		}
	}
	if e := w.Close(); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}

func TestCheckAndInstall(t *testing.T) {
	b := archive(t, files[0])
	name := "ProcCage-v1.0.10-windows-amd64.zip"
	sum := []byte(fmt.Sprintf("%x  %s\r\n", sha256.Sum256(b), name))
	meta := []byte(fmt.Sprintf(`{"tag_name":"v1.0.10","assets":[{"name":%q,"size":%d,"digest":"sha256:%x"},{"name":"SHA256SUMS.txt","size":%d,"digest":"sha256:%x"}]}`, name, len(b), sha256.Sum256(b), len(sum), sha256.Sum256(sum)))
	limitedAPI := false
	c := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		var data []byte
		switch filepath.Base(r.URL.Path) {
		case "latest":
			if limitedAPI {
				return &http.Response{StatusCode: 403, Body: io.NopCloser(bytes.NewReader(nil))}, nil
			}
			data = meta
		case name:
			data = b
		case "SHA256SUMS.txt":
			data = sum
		default:
			t.Fatal("unexpected request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data))}, nil
	})}
	for _, version := range []string{"1.0.10", "1.1.0"} {
		if p, e := check(context.Background(), c, version, func(string) { t.Fatal("unexpected download") }); e != nil || p != nil {
			t.Fatal("unexpected upgrade")
		}
	}
	p, e := check(context.Background(), c, "1.0.9", func(string) {})
	if e != nil || p == nil {
		t.Fatal(e)
	}
	limitedAPI = true
	if _, e := check(context.Background(), c, "1.0.9", func(string) {}); e != nil {
		t.Fatal(e)
	}
	b[0] ^= 1
	if _, e = check(context.Background(), c, "1.0.9", func(string) {}); e == nil {
		t.Fatal("corruption accepted")
	}
	root := t.TempDir()
	for _, dir := range []string{"licenses", "bin", "data"} {
		if e = os.Mkdir(filepath.Join(root, dir), 0700); e != nil {
			t.Fatal(e)
		}
	}
	config := filepath.Join(root, "data", "config.json")
	for _, file := range []string{config, filepath.Join(root, "ProcCage.exe")} {
		if e = os.WriteFile(file, []byte("old"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	if e = p.Install(root, func() error { return errors.New("restart failed") }); e == nil {
		t.Fatal("expected rollback")
	}
	if data, _ := os.ReadFile(filepath.Join(root, "ProcCage.exe")); string(data) != "old" {
		t.Fatal("rollback failed")
	}
	if _, e = os.Stat(filepath.Join(root, "VERSION.txt")); !os.IsNotExist(e) {
		t.Fatal("partial installation")
	}
	if e = p.Install(root, nil); e != nil {
		t.Fatal(e)
	}
	if data, _ := os.ReadFile(config); string(data) != "old" {
		t.Fatal("config changed")
	}
}
func TestUnsafeArchive(t *testing.T) {
	for _, name := range []string{"../x", "data/config.json", files[1]} {
		if _, e := unpack(archive(t, name), "v1.0.10"); e == nil {
			t.Fatal("invalid archive accepted")
		}
	}
}
func TestLiveRelease(t *testing.T) {
	if os.Getenv("PROCCAGE_TEST_UPDATE") != "1" {
		t.Skip()
	}
	p, e := Check(context.Background(), "0.0.0", func(tag string) { t.Log(tag) })
	if e != nil || p == nil {
		t.Fatal(e)
	}
}

// A separate process replaces its own running image, then launches the
// replacement from the same path. Never touch the developer installation.
func TestRunningReplacement(t *testing.T) {
	if os.Getenv("PROCCAGE_CHILD_UPDATE") == "new" {
		return
	}
	if os.Getenv("PROCCAGE_CHILD_UPDATE") == "old" {
		exe, e := os.Executable()
		if e != nil {
			t.Fatal(e)
		}
		root := filepath.Dir(exe)
		if filepath.Base(exe) != "ProcCage.exe" || root != os.Getenv("PROCCAGE_CHILD_ROOT") {
			t.Fatal("unexpected test directory")
		}
		image, e := os.ReadFile(exe)
		if e != nil {
			t.Fatal(e)
		}
		p, e := unpack(archive(t, files[0]), "v1.0.10")
		if e != nil {
			t.Fatal(e)
		}
		p.content["ProcCage.exe"] = append(image, 0)
		e = p.Install(root, func() error {
			cmd := exec.Command(exe, "-test.run=^TestRunningReplacement$")
			cmd.Env = append(os.Environ(), "PROCCAGE_CHILD_UPDATE=new")
			return cmd.Run()
		})
		if e != nil {
			t.Fatal(e)
		}
		return
	}
	root := t.TempDir()
	for _, dir := range []string{"bin", "licenses"} {
		if e := os.Mkdir(filepath.Join(root, dir), 0700); e != nil {
			t.Fatal(e)
		}
	}
	exe, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	image, e := os.ReadFile(exe)
	if e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(root, "ProcCage.exe")
	if e = os.WriteFile(path, image, 0700); e != nil {
		t.Fatal(e)
	}
	cmd := exec.Command(path, "-test.run=^TestRunningReplacement$")
	cmd.Env = append(os.Environ(), "PROCCAGE_CHILD_UPDATE=old", "PROCCAGE_CHILD_ROOT="+root)
	if b, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("%v %s", e, b)
	}
	if info, e := os.Stat(path); e != nil || info.Size() != int64(len(image)+1) {
		t.Fatal("replacement missing")
	}
}
