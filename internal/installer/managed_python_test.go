package installer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"imference-desktop-go/internal/logbus"
	"imference-desktop-go/internal/types"
)

// tarEntry is one member of a test archive.
type tarEntry struct {
	name, body, link string
	typeflag         byte
	mode             int64
}

func tarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typeflag, Mode: e.mode, Linkname: e.link, Size: int64(len(e.body))}
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeArchive(t *testing.T, entries []tarEntry) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "a.tar.gz")
	if err := os.WriteFile(p, tarGz(t, entries), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestManagedPythonTable(t *testing.T) {
	hexRE := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for key, m := range managedPythons {
		if !hexRE.MatchString(m.sha256) {
			t.Errorf("%s: sha256 %q is not 64 hex chars", key, m.sha256)
		}
		name := m.archiveName()
		if !strings.HasPrefix(name, "cpython-"+ManagedPythonVersion+"+"+managedPythonRelease+"-") ||
			!strings.HasSuffix(name, "-install_only_stripped.tar.gz") {
			t.Errorf("%s: unexpected archive name %s", key, name)
		}
	}
	if !strings.HasPrefix(ManagedPythonVersion, ManagedPythonSeries+".") {
		t.Fatalf("version %s is not of series %s", ManagedPythonVersion, ManagedPythonSeries)
	}
	// The AMD-on-Windows path requires this exact series: the bundled Python
	// must satisfy it, or those machines fall back to a system Python.
	if ManagedPythonSeries != rocmWindowsPythonSeries {
		t.Fatalf("bundled series %s != ROCm-for-Windows series %s", ManagedPythonSeries, rocmWindowsPythonSeries)
	}
	for _, key := range []string{"windows/amd64", "darwin/arm64"} {
		if _, ok := managedPythons[key]; !ok {
			t.Errorf("no bundled Python for %s, a platform with release binaries", key)
		}
	}
	if _, ok := managedPythonFor("darwin", "amd64"); ok {
		t.Error("Intel Macs have no Local mode and must not get a bundled Python")
	}
}

func TestManagedPythonURL(t *testing.T) {
	m := managedPythons["windows/amd64"]
	t.Setenv(ManagedPythonBaseURLEnvVar, "")
	if got := m.url(); !strings.HasPrefix(got, managedPythonBaseURL+"/"+managedPythonRelease+"/cpython-") ||
		strings.Contains(got, "+") || !strings.Contains(got, "%2B") {
		t.Fatalf("default url = %s", got)
	}
	t.Setenv(ManagedPythonBaseURLEnvVar, "https://mirror.example/py/")
	if got := m.url(); !strings.HasPrefix(got, "https://mirror.example/py/"+managedPythonRelease+"/cpython-") {
		t.Fatalf("mirror url = %s", got)
	}
}

func TestExtractTarGzTree(t *testing.T) {
	entries := []tarEntry{
		{name: "python/", typeflag: tar.TypeDir, mode: 0o755},
		{name: "python/python.exe", body: "exe"},
		{name: "python/bin/python3.12", body: "bin", mode: 0o555},
		{name: "python/Lib/os.py", body: "import sys"},
	}
	if runtime.GOOS != "windows" {
		entries = append(entries, tarEntry{name: "python/bin/python3", typeflag: tar.TypeSymlink, link: "python3.12"})
	}
	dest := filepath.Join(t.TempDir(), "out")
	if err := extractTarGzTree(writeArchive(t, entries), "python", dest); err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]string{"python.exe": "exe", "bin/python3.12": "bin", "Lib/os.py": "import sys"} {
		got, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(rel)))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", rel, got, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(dest, "python")); err == nil {
		t.Error("the top-level folder must be stripped")
	}
	if runtime.GOOS != "windows" {
		if got, err := os.ReadFile(filepath.Join(dest, "bin", "python3")); err != nil || string(got) != "bin" {
			t.Errorf("symlink bin/python3 = %q, %v", got, err)
		}
		fi, err := os.Stat(filepath.Join(dest, "bin", "python3.12"))
		if err != nil || fi.Mode().Perm()&0o100 == 0 || fi.Mode().Perm()&0o200 == 0 {
			t.Errorf("bin/python3.12 must stay executable and become owner-writable, got %v %v", fi.Mode(), err)
		}
	}
}

func TestExtractTarGzTreeRejectsEscapes(t *testing.T) {
	cases := map[string][]tarEntry{
		"dotdot":            {{name: "python/../evil.txt", body: "x"}},
		"deep dotdot":       {{name: "python/a/../../evil.txt", body: "x"}},
		"absolute":          {{name: "/evil.txt", body: "x"}},
		"other top folder":  {{name: "elsewhere/evil.txt", body: "x"}},
		"backslash":         {{name: `python\..\evil.txt`, body: "x"}},
		"symlink out":       {{name: "python/link", typeflag: tar.TypeSymlink, link: "../../evil"}},
		"symlink absolute":  {{name: "python/link", typeflag: tar.TypeSymlink, link: "/etc/passwd"}},
		"hard link out":     {{name: "python/link", typeflag: tar.TypeLink, link: "evil.txt"}},
		"device":            {{name: "python/dev", typeflag: tar.TypeChar}},
		"prefix lookalike":  {{name: "pythonX/evil.txt", body: "x"}},
		"windows drive":     {{name: "python/C:/evil.txt", body: "x"}},
		"reserved dot name": {{name: "python/./../evil.txt", body: "x"}},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			if name == "windows drive" && runtime.GOOS != "windows" {
				t.Skip("a colon is an ordinary character off Windows")
			}
			parent := t.TempDir()
			dest := filepath.Join(parent, "out")
			if err := extractTarGzTree(writeArchive(t, entries), "python", dest); err == nil {
				t.Fatal("extraction succeeded, want an error")
			}
			left, _ := os.ReadDir(parent)
			for _, e := range left {
				if e.Name() != "out" {
					t.Errorf("wrote %s outside the destination", e.Name())
				}
			}
		})
	}
}

// fakePython serves a stand-in archive for this platform and makes the pinned
// table and the interpreter probe accept it.
func fakePython(t *testing.T) (root string, hits *atomic.Int32) {
	t.Helper()
	key := runtime.GOOS + "/" + runtime.GOARCH
	orig, ok := managedPythons[key]
	if !ok {
		t.Skipf("no bundled Python for %s", key)
	}
	exeInArchive := "python/bin/python3"
	if runtime.GOOS == "windows" {
		exeInArchive = "python/python.exe"
	}
	archive := tarGz(t, []tarEntry{{name: exeInArchive, body: "fake interpreter", mode: 0o755}})
	sum := sha256.Sum256(archive)

	hits = new(atomic.Int32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if !strings.HasSuffix(r.URL.Path, "/"+managedPythonRelease+"/"+orig.archiveName()) {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(archive)
	}))
	t.Cleanup(srv.Close)
	t.Setenv(ManagedPythonBaseURLEnvVar, srv.URL)

	managedPythons[key] = managedPython{triple: orig.triple, sha256: hex.EncodeToString(sum[:])}
	origProbe := probePython
	probePython = func(_ context.Context, cmd string, _ []string) (string, string, bool) {
		if _, err := os.Stat(cmd); err != nil {
			return "", "", false
		}
		return cmd, ManagedPythonVersion, true
	}
	t.Cleanup(func() {
		managedPythons[key] = orig
		probePython = origProbe
	})
	return t.TempDir(), hits
}

func TestEnsureManagedPythonInstallsThenReuses(t *testing.T) {
	root, hits := fakePython(t)
	var last int
	py, err := ensureManagedPython(context.Background(), nil, root, func(p int) { last = p })
	if err != nil {
		t.Fatal(err)
	}
	want := managedPythonExe(managedPythonHome(root), runtime.GOOS)
	if py.Path != want || py.Version != ManagedPythonVersion {
		t.Fatalf("got %+v, want path %s", py, want)
	}
	if last != 100 {
		t.Errorf("last reported percent = %d, want 100", last)
	}
	left, _ := os.ReadDir(root)
	if len(left) != 1 {
		t.Errorf("root should hold only the Python folder, got %v", left)
	}

	if _, err := ensureManagedPython(context.Background(), nil, root, nil); err != nil {
		t.Fatal(err)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("%d downloads, want 1: a working Python must be reused", n)
	}
}

func TestEnsureManagedPythonReplacesBrokenInstall(t *testing.T) {
	root, hits := fakePython(t)
	home := managedPythonHome(root)
	if err := os.MkdirAll(filepath.Join(home, "stale"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureManagedPython(context.Background(), nil, root, nil); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 1 {
		t.Fatal("a folder without a working interpreter must be downloaded again")
	}
	if _, err := os.Stat(filepath.Join(home, "stale")); err == nil {
		t.Error("the broken install must be replaced, not merged into")
	}
}

func TestEnsureManagedPythonChecksumMismatch(t *testing.T) {
	root, _ := fakePython(t)
	key := runtime.GOOS + "/" + runtime.GOARCH
	m := managedPythons[key]
	m.sha256 = strings.Repeat("0", 64)
	managedPythons[key] = m

	_, err := ensureManagedPython(context.Background(), nil, root, nil)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("err = %v, want a checksum mismatch", err)
	}
	left, _ := os.ReadDir(root)
	if len(left) != 0 {
		t.Errorf("nothing may be left on disk after a bad download, got %v", left)
	}
}

func TestEnsureManagedPythonHTTPError(t *testing.T) {
	root, _ := fakePython(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	t.Setenv(ManagedPythonBaseURLEnvVar, srv.URL)
	if _, err := ensureManagedPython(context.Background(), nil, root, nil); err == nil ||
		!strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("err = %v, want HTTP 404", err)
	}
}

func TestVenvReusable(t *testing.T) {
	if venvReusable(context.Background(), filepath.Join(t.TempDir(), "missing"), "") {
		t.Fatal("a missing venv is not reusable")
	}
}

// TestManagedPythonRealInstall downloads the real pinned build for this
// platform, checks it against the pinned sha256, and builds a venv from it.
// Network + ~25 MB: opt in with IMFERENCE_TEST_NETWORK=1.
func TestManagedPythonRealInstall(t *testing.T) {
	if os.Getenv("IMFERENCE_TEST_NETWORK") != "1" {
		t.Skip("set IMFERENCE_TEST_NETWORK=1 to download the real Python build")
	}
	if _, ok := managedPythonFor(runtime.GOOS, runtime.GOARCH); !ok {
		t.Skipf("no bundled Python for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	t.Setenv(ManagedPythonBaseURLEnvVar, "")
	ctx := context.Background()
	root := t.TempDir()

	py, err := ensureManagedPython(ctx, nil, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if py.Version != ManagedPythonVersion {
		t.Fatalf("installed Python reports %s, want %s", py.Version, ManagedPythonVersion)
	}
	if !strings.HasPrefix(py.Path, root) {
		t.Fatalf("interpreter %s is not under %s", py.Path, root)
	}

	venv := filepath.Join(t.TempDir(), "venv")
	if out, err := exec.CommandContext(ctx, py.Path, "-m", "venv", venv).CombinedOutput(); err != nil {
		t.Fatalf("venv: %v\n%s", err, out)
	}
	if v := VenvPythonVersion(ctx, venv); v != ManagedPythonVersion {
		t.Fatalf("venv Python = %q, want %s", v, ManagedPythonVersion)
	}
	if !venvReusable(ctx, venv, ManagedPythonSeries) {
		t.Fatal("a venv built on the bundled Python must be reusable for its series")
	}
	out, err := exec.CommandContext(ctx, venvPythonPath(venv), "-m", "pip", "--version").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "pip ") {
		t.Fatalf("pip in the venv: %v\n%s", err, out)
	}
	// ssl and sqlite3 are the usual casualties of a broken standalone build;
	// pip needs the first to download anything.
	if out, err := exec.CommandContext(ctx, venvPythonPath(venv), "-c", "import ssl, sqlite3, ctypes, venv").CombinedOutput(); err != nil {
		t.Fatalf("stdlib imports: %v\n%s", err, out)
	}
}

// keysOf collects the i18n keys an install step emitted.
func keysOf(events *[]string) func(p types.InstallProgress) {
	return func(p types.InstallProgress) {
		if n := len(*events); n == 0 || (*events)[n-1] != p.MessageKey {
			*events = append(*events, p.MessageKey)
		}
	}
}

func TestAcquirePythonPrefersBundled(t *testing.T) {
	root, _ := fakePython(t)
	var keys []string
	py, err := New(logbus.New()).acquirePython(context.Background(), root, "", keysOf(&keys))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(py.Path, root) {
		t.Fatalf("got %s, want the bundled Python under %s", py.Path, root)
	}
	if got := strings.Join(keys, ","); got != "install.gettingPython,install.pythonReady" {
		t.Fatalf("emitted %s", got)
	}
}

func TestAcquirePythonSkipsBundledWhenNotApplicable(t *testing.T) {
	root, hits := fakePython(t)
	inst := New(logbus.New())
	// No folder to keep it in, or a required series it is not: straight to the
	// Python already on the machine, without a download. Whether one is found
	// depends on the host, so only the route is asserted.
	for name, tc := range map[string]struct{ dir, series string }{
		"no python dir": {"", ""},
		"other series":  {root, "3.11"},
	} {
		var keys []string
		_, _ = inst.acquirePython(context.Background(), tc.dir, tc.series, keysOf(&keys))
		if hits.Load() != 0 {
			t.Errorf("%s: downloaded the bundled Python", name)
		}
		if len(keys) == 0 || !strings.HasPrefix(keys[0], "install.lookingPython") {
			t.Errorf("%s: emitted %v, want a system lookup first", name, keys)
		}
	}
}

func TestAcquirePythonFallsBackWhenDownloadFails(t *testing.T) {
	root, _ := fakePython(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	t.Setenv(ManagedPythonBaseURLEnvVar, srv.URL)

	var keys []string
	_, err := New(logbus.New()).acquirePython(context.Background(), root, "", keysOf(&keys))
	got := strings.Join(keys, ",")
	if !strings.HasPrefix(got, "install.gettingPython,install.pythonFallback,install.lookingPython") {
		t.Fatalf("emitted %s", got)
	}
	// With no Python on the host either, the error must lead with the download.
	if err != nil && !strings.Contains(err.Error(), "could not download Python") {
		t.Fatalf("err = %v", err)
	}
}

func TestAcquirePythonStopsOnCancel(t *testing.T) {
	root, _ := fakePython(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var keys []string
	if _, err := New(logbus.New()).acquirePython(ctx, root, "", keysOf(&keys)); err == nil {
		t.Fatal("a cancelled install must not fall back to a system Python")
	}
	for _, k := range keys {
		if k == "install.pythonFallback" {
			t.Fatal("cancel was reported as a download failure")
		}
	}
}

func TestPythonForInstall(t *testing.T) {
	root, hits := fakePython(t)
	ctx := context.Background()

	// Not on disk yet: its version, no path, and no download just to ask.
	py, err := PythonForInstall(ctx, root)
	if err != nil || py.Version != ManagedPythonVersion || py.Path != "" {
		t.Fatalf("before install: %+v, %v; want version only", py, err)
	}
	if hits.Load() != 0 {
		t.Fatal("PythonForInstall must never download")
	}

	if _, err := ensureManagedPython(ctx, nil, root, nil); err != nil {
		t.Fatal(err)
	}
	py, err = PythonForInstall(ctx, root)
	if err != nil || !strings.HasPrefix(py.Path, root) {
		t.Fatalf("after install: %+v, %v; want the bundled interpreter", py, err)
	}
}
