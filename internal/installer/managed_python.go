package installer

import (
	"archive/tar"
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
	"path/filepath"
	"runtime"
	"strings"

	"imference-desktop-go/internal/types"
)

// The engine environment is built on a Python the app brings itself, so Local
// mode works on a machine that has no Python (or only one the engine can't
// use). It is a python-build-standalone "install_only_stripped" build: a
// relocatable CPython that unpacks into a folder, with no system install.
//
// One pinned version on every platform means the desktop tests a single
// Python + torch + engine combination. 3.12 is also the only series AMD's
// ROCm-for-Windows torch wheels accept (rocmWindowsPythonSeries).
//
// To bump: change the version and release tag, then replace every sha256 with
// the value from that release's SHA256SUMS. A new version lands in a new
// folder; existing engine venvs keep pointing at the one they were built on.
const (
	ManagedPythonVersion = "3.12.16"
	ManagedPythonSeries  = "3.12"
	managedPythonRelease = "20261215"

	managedPythonBaseURL = "https://github.com/astral-sh/python-build-standalone/releases/download"
	// ManagedPythonBaseURLEnvVar points the download at a mirror laid out like
	// the GitHub release (<base>/<release tag>/<archive name>). The checksum is
	// still the pinned one, so a mirror cannot serve a different build.
	ManagedPythonBaseURLEnvVar = "IMFERENCE_PYTHON_BASE_URL"
)

// managedPython is one platform's build: its target triple and the sha256 of
// its archive, pinned here rather than read from the server at download time.
type managedPython struct {
	triple string
	sha256 string
}

// managedPythons is keyed by "GOOS/GOARCH". Intel Macs are absent on purpose:
// Local mode needs Apple Silicon there.
var managedPythons = map[string]managedPython{
	"windows/amd64": {"x86_64-pc-windows-msvc", "51ce1061f62891598a63d3adefd55d4e6381ac82f2d2dbc7fe352511789831da"},
	"darwin/arm64":  {"aarch64-apple-darwin", "608715a9847420a9928bdf8d2fb8138b85fdd688880a5f957c25513160597255"},
	"linux/amd64":   {"x86_64-unknown-linux-gnu", "482ab7e324d42b0701f9ae88a8a86e9591b84a9a89d69e91d760796474609aad"},
}

// managedPythonFor returns the build for a platform, if there is one.
func managedPythonFor(goos, goarch string) (managedPython, bool) {
	m, ok := managedPythons[goos+"/"+goarch]
	return m, ok
}

func (m managedPython) archiveName() string {
	return "cpython-" + ManagedPythonVersion + "+" + managedPythonRelease + "-" + m.triple + "-install_only_stripped.tar.gz"
}

func (m managedPython) url() string {
	base := strings.TrimRight(os.Getenv(ManagedPythonBaseURLEnvVar), "/")
	if base == "" {
		base = managedPythonBaseURL
	}
	// "+" is escaped: a literal plus in a URL path is read as a space by some
	// servers and proxies.
	return base + "/" + managedPythonRelease + "/" + strings.ReplaceAll(m.archiveName(), "+", "%2B")
}

// managedPythonHome is where this version is unpacked under root. The folder
// name carries version and release, so a bump never overwrites a Python that
// an existing venv still points at.
func managedPythonHome(root string) string {
	return filepath.Join(root, "cpython-"+ManagedPythonVersion+"-"+managedPythonRelease)
}

// managedPythonExe is the interpreter inside an unpacked build.
func managedPythonExe(home, goos string) string {
	if goos == "windows" {
		return filepath.Join(home, "python.exe")
	}
	return filepath.Join(home, "bin", "python3")
}

// PythonForInstall reports the interpreter an install started now would build
// the venv from, for the engine panel to show before the user clicks Install.
// It never downloads anything:
//
//   - the app's own Python when it is already on disk;
//   - its version with an EMPTY Path when it will be downloaded during the
//     install (the panel says so instead of asking for a system Python);
//   - otherwise (no build for this platform, or pythonDir is "") a Python
//     already on the machine, with DetectPython's error when there is none.
func PythonForInstall(ctx context.Context, pythonDir string) (types.PythonInfo, error) {
	if _, ok := managedPythonFor(runtime.GOOS, runtime.GOARCH); !ok || pythonDir == "" {
		return DetectPython(ctx)
	}
	exe := managedPythonExe(managedPythonHome(pythonDir), runtime.GOOS)
	if p, version, ok := probePython(ctx, exe, nil); ok {
		return types.PythonInfo{Path: p, Version: version}, nil
	}
	return types.PythonInfo{Version: ManagedPythonVersion}, nil
}

// probePython is probe, swappable in tests (a fake archive has no real
// interpreter to run).
var probePython = probe

// ensureManagedPython returns the app's own Python under root, downloading and
// unpacking it when it is missing or broken. onPercent may be nil.
//
// The archive is verified against the pinned sha256 before anything is
// unpacked, and unpacked into a temporary folder that is renamed into place,
// so an interrupted run never leaves a half-installed interpreter behind.
func ensureManagedPython(
	ctx context.Context, client *http.Client, root string, onPercent func(int),
) (types.PythonInfo, error) {
	m, ok := managedPythonFor(runtime.GOOS, runtime.GOARCH)
	if !ok {
		return types.PythonInfo{}, fmt.Errorf("no bundled Python for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	home := managedPythonHome(root)
	exe := managedPythonExe(home, runtime.GOOS)
	if p, version, ok := probePython(ctx, exe, nil); ok {
		return types.PythonInfo{Path: p, Version: version}, nil
	}

	if err := os.MkdirAll(root, 0o755); err != nil {
		return types.PythonInfo{}, fmt.Errorf("create %s: %w", root, err)
	}
	archive := filepath.Join(root, m.archiveName()+".part")
	defer os.Remove(archive)
	if err := downloadVerified(ctx, client, m.url(), archive, m.sha256, onPercent); err != nil {
		return types.PythonInfo{}, err
	}

	tmp := home + ".tmp"
	_ = os.RemoveAll(tmp)
	defer os.RemoveAll(tmp)
	if err := extractTarGzTree(archive, "python", tmp); err != nil {
		return types.PythonInfo{}, fmt.Errorf("unpack Python: %w", err)
	}
	// A leftover home here failed the probe above: replace it.
	if err := os.RemoveAll(home); err != nil {
		return types.PythonInfo{}, fmt.Errorf("remove broken Python at %s: %w", home, err)
	}
	if err := os.Rename(tmp, home); err != nil {
		return types.PythonInfo{}, fmt.Errorf("install Python at %s: %w", home, err)
	}

	p, version, ok := probePython(ctx, exe, nil)
	if !ok {
		return types.PythonInfo{}, fmt.Errorf("the downloaded Python at %s does not run", exe)
	}
	return types.PythonInfo{Path: p, Version: version}, nil
}

// downloadVerified streams url to dest and checks its sha256. dest is removed
// when the download fails or the checksum differs.
func downloadVerified(
	ctx context.Context, client *http.Client, url, dest, wantSHA256 string, onPercent func(int),
) (err error) {
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download Python: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download Python: HTTP %d from %s", resp.StatusCode, url)
	}

	f, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer func() {
		f.Close()
		if err != nil {
			os.Remove(dest)
		}
	}()

	h := sha256.New()
	var w io.Writer = io.MultiWriter(f, h)
	if onPercent != nil && resp.ContentLength > 0 {
		w = &percentWriter{w: w, total: resp.ContentLength, report: onPercent, last: -1}
	}
	if _, err = io.Copy(w, resp.Body); err != nil {
		return fmt.Errorf("download Python: %w", err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != wantSHA256 {
		return fmt.Errorf("download Python: checksum mismatch (got %s, want %s)", got, wantSHA256)
	}
	return f.Close()
}

// percentWriter reports whole-percent changes of a download.
type percentWriter struct {
	w      io.Writer
	total  int64
	done   int64
	last   int
	report func(int)
}

func (p *percentWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.done += int64(n)
	if pct := int(p.done * 100 / p.total); pct != p.last {
		p.last = pct
		p.report(pct)
	}
	return n, err
}

// extractTarGzTree unpacks everything under the archive's top-level folder
// `strip` into dest. Entries that would land outside dest (absolute names,
// "..", links pointing out) fail the whole extraction.
func extractTarGzTree(archive, strip, dest string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()

	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		rel, ok := stripTop(h.Name, strip)
		if !ok {
			return fmt.Errorf("unexpected entry %q outside %s/", h.Name, strip)
		}
		if rel == "" { // the top-level folder itself
			continue
		}
		target := filepath.Join(dest, filepath.FromSlash(rel))

		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			// Owner-writable whatever the archive says, so the folder can be
			// removed later.
			mode := os.FileMode(h.Mode)&0o777 | 0o600
			out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
		case tar.TypeSymlink:
			// A symlink target is relative to the link's own folder.
			if path.IsAbs(h.Linkname) || !filepath.IsLocal(filepath.FromSlash(path.Join(path.Dir(rel), h.Linkname))) {
				return fmt.Errorf("symlink %q points outside the archive (%q)", h.Name, h.Linkname)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(filepath.FromSlash(h.Linkname), target); err != nil {
				return err
			}
		case tar.TypeLink:
			// A hard link target is relative to the archive root.
			linkRel, ok := stripTop(h.Linkname, strip)
			if !ok || linkRel == "" {
				return fmt.Errorf("hard link %q points outside the archive (%q)", h.Name, h.Linkname)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Link(filepath.Join(dest, filepath.FromSlash(linkRel)), target); err != nil {
				return err
			}
		default:
			// Devices, FIFOs and the like have no place in a Python build.
			return fmt.Errorf("unsupported entry %q (type %q)", h.Name, string(h.Typeflag))
		}
	}
}

// stripTop removes the leading "<strip>/" from an archive name and reports
// whether what is left is a clean path that stays inside the destination.
// The top-level folder itself comes back as "".
func stripTop(name, strip string) (string, bool) {
	if path.IsAbs(name) || strings.Contains(name, `\`) {
		return "", false
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return "", false
		}
	}
	clean := path.Clean(name)
	if clean == strip {
		return "", true
	}
	rel, ok := strings.CutPrefix(clean, strip+"/")
	if !ok || !filepath.IsLocal(filepath.FromSlash(rel)) {
		return "", false
	}
	return rel, true
}
