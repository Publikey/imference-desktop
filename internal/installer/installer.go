// Package installer creates a self-contained Python venv with imference-engine
// and a GPU-enabled torch installed (CUDA for NVIDIA, ROCm for AMD, MPS on
// macOS — picked from internal/gpu's detection). Used by App.InstallEngine to
// deliver the one-click Local mode setup.
//
// The package is intentionally Wails-free: callers wire the progress channel
// to runtime.EventsEmit themselves, and stdout/stderr from pip is published
// to a logbus.Bus injected at construction time. Both decisions keep the
// install logic unit-testable without spinning up a webview.
package installer

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"imference-desktop-go/internal/gpu"
	"imference-desktop-go/internal/logbus"
	"imference-desktop-go/internal/modelfetch"
	"imference-desktop-go/internal/types"
)

// EngineTarball is the default pip-installable source, pinned to a tagged
// release for reproducible installs. Bump this when adopting a newer engine
// release (and adapt the sidecar/Go to any API changes first). Using a fixed
// tag — not refs/heads/main — so the desktop never silently picks up a drifting
// main that could break the sidecar.
//
// The extras list is deliberately the eight image backends and nothing else.
// As of engine v0.4.0 every extra — [minimax-h3] included — shares one
// diffusers==0.40.0 pin, so the old venv conflict that kept H3 out is gone;
// H3 stays excluded anyway because its ~75 GB host-RAM floor makes it a poor
// local fit. It remains server-side: normalizeEngine doesn't recognise it, so
// those catalog rows are cloud-only.
//
// v0.4.1–v0.4.3 (tagged 2026-08-28) add the krea2 backend (civitai single-files
// as-is: scaled-fp8, plain fp8, and int8-ConvRot, all fp8-resident with a
// GPU-streamed dequant; v0.4.3 unifies stray fp32 params to bf16 — some
// finetune files crashed mid-inference otherwise), group offloading
// (IMAGE_OFFLOAD_MODE=group — what the offload UI setting drives), SDXL user
// LoRAs, and surrogate-safe prompts. v0.4.4 (2026-09-30) fixes those SDXL LoRAs:
// they only applied to the first generation on a loaded model, broke with img2img,
// and LoRAs of another family are now refused up front. v0.4.5 (2026-10-01) adds
// LoRAs on Z-Image, Krea 2 (fp8-resident included) and Anima, and Anima img2img.
//
// For local development, override via the IMFERENCE_ENGINE_SOURCE env var.
// See resolveEngineSource() below.
//
// v0.5.0 adds the editing tools (imference_engine.tools: upscale, remove
// background, eraser, click-to-select, restore faces, describe, utilities,
// video utilities, and the vary / inpaint / outpaint generation tools) behind
// the [tools] extra (onnxruntime + imageio-ffmpeg). The onnxruntime flavor that
// matches the GPU is swapped in by the "onnxruntime" phase (onnxRuntimePackage).
//
// v0.5.1: tools recover from GPU OOM (tiled upscale), image tools write WebP
// by default (format=png on request), interpolate is 2x / 10 s.
// v0.5.2: an interrupted range download no longer leaves zero-filled holes in
// weight files (LoRAs, Qwen-Edit lite, CDN base components fetched by the
// engine), and a flat single-colour image is an error, not a result.
//
// v0.6.0: FLUX.2 klein, ERNIE-Image, Lumina-Image 2.0, LongCat-Image(-Edit) and
// the Qwen-Image 2512 lite build, with per-card build selection
// (weights_path="auto": the catalog's model_url "auto").
//
// v0.6.1: video-concat keeps the audio of the joined clips.
//
// v0.7.0: the diffusers 0.43 stack (transformers 5.22.2, peft 0.21.2,
// accelerate 1.15.0). Needs Python >= 3.11 — see minPyMinor. Same images as
// v0.6.1 on every image backend but Lumina 2 (Gemma 2 runs with eager attention).
//
// v0.8.0: MOSS-Image (backend moss-image), with per-card build selection like
// the other engine-managed models, and int8 / fp8 single files for the rest.
//
// v0.8.1: a quantized MOSS-Image file (int8 / fp8) is held in int8 instead of
// float8. Float8 storage left a grey haze over the image on some civitai
// finetunes; int8 is the same size and as fast (6.4 s per step against 7.1 on
// an 8 GB card with group offload).
//
// Pinned to the imference-engine release v0.8.1.
const EngineTarball = "imference-engine[" + EngineExtras + "] @ https://github.com/Publikey/imference-engine/archive/refs/tags/v0.8.1.tar.gz"

// EngineExtras is the extras list installed with the engine: the eight image
// backends, the Qwen-Image-Edit GGUF lite build (gguf + bitsandbytes for its
// NF4 encoder) and the editing tools. Shared by the tarball spec and the editable
// IMFERENCE_ENGINE_SOURCE install so both resolve the same dependency set.
const EngineExtras = "sdxl,sd15,zimage,flux,chroma,qwenimage,qwenimage-edit,anima,krea2,flux2-klein,ernie-image,lumina2,longcat,moss-image,tools"

// EngineSourceEnvVar lets a developer point the installer at a local
// imference-engine checkout instead of the GitHub tarball. Set to an absolute
// path (e.g. "C:\git windows\imference-engine") and the engine phase will
// pip-install it in editable mode — code edits become visible after a sidecar
// restart, no Reinstall needed.
const EngineSourceEnvVar = "IMFERENCE_ENGINE_SOURCE"

// resolveEngineSource picks between the local override and the GitHub default.
// Returns the spec to pass to pip and whether it should be installed editable
// (-e). Local override → editable, URL → regular install.
func resolveEngineSource() (spec string, editable bool) {
	override := strings.TrimSpace(os.Getenv(EngineSourceEnvVar))
	if override == "" {
		return EngineTarball, false
	}
	// Looks like a URL? Treat as remote install, no -e.
	if strings.HasPrefix(override, "http://") || strings.HasPrefix(override, "https://") {
		return override, false
	}
	// Local path → editable install with all image-backend extras. Pip accepts
	// "path[extras]" syntax even on Windows paths with spaces. The image
	// backends share byte-identical deps (torch + diffusers 0.40 + transformers +
	// sentencepiece), so this resolves once — same extras as EngineTarball.
	return override + "[" + EngineExtras + "]", true
}

// EngineTarballURL is the download URL inside the active engine spec ("" for a
// local editable override).
func EngineTarballURL() string {
	spec, editable := resolveEngineSource()
	if editable {
		return ""
	}
	if i := strings.Index(spec, " @ "); i >= 0 {
		return strings.TrimSpace(spec[i+3:])
	}
	if strings.HasPrefix(spec, "http://") || strings.HasPrefix(spec, "https://") {
		return spec
	}
	return ""
}

// EngineTarballReachable reports whether the pinned engine archive can be
// downloaded right now. The startup auto-reinstall checks it first: forcing a
// reinstall towards a tag that is not published yet (or while offline) would
// uninstall a working engine and leave nothing in its place.
func EngineTarballReachable(ctx context.Context, client *http.Client) bool {
	url := EngineTarballURL()
	if url == "" {
		return true
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 400
}

// pinnedEngineVersionRe pulls the version out of the EngineTarball tag URL
// (".../tags/v0.3.0.tar.gz" -> "0.3.0"), PEP 440 pre-releases included
// (".../tags/v0.5.0.dev5.tar.gz" -> "0.5.0.dev5", what importlib reports).
var pinnedEngineVersionRe = regexp.MustCompile(`/tags/v?([0-9]+\.[0-9]+\.[0-9]+(?:\.?(?:dev|rc|a|b)[0-9]+)?)\.tar\.gz`)

// PinnedEngineVersion is the imference-engine version the desktop ships with,
// parsed from EngineTarball. It returns "" when a dev source override
// (IMFERENCE_ENGINE_SOURCE) is active — a local/editable checkout has no pinned
// version to enforce — or when the URL can't be parsed. The startup version
// check compares this against the installed version and force-reinstalls on a
// mismatch, so a stale venv can't silently run an old engine (e.g. diffusers
// 0.38 whose CPU offload doesn't actually cut VRAM).
func PinnedEngineVersion() string {
	if strings.TrimSpace(os.Getenv(EngineSourceEnvVar)) != "" {
		return ""
	}
	m := pinnedEngineVersionRe.FindStringSubmatch(EngineTarball)
	if len(m) != 2 {
		return ""
	}
	return m[1]
}

// TorchIndexURL is the CUDA 12.4 wheel index. We use cu124 (not cu121) because
// imference-engine's pyproject.toml pins torch>=2.6 in the image extras, and
// the cu121 index stops at torch 2.5.x. If we used cu121, pip would later
// uninstall our CUDA torch and pull the CPU torch 2.6+ from PyPI to satisfy
// the engine's constraint. cu124 ships torch 2.6+ wheels and is compatible
// with NVIDIA drivers shipped from late 2024 onwards.
const TorchIndexURL = "https://download.pytorch.org/whl/cu124"

// TorchIndexURLROCm is the AMD ROCm 6.4 wheel index for Linux. rocm6.4 ships
// torch 2.7–2.9 wheels, satisfying the engine's torch>=2.6 pin the same way
// cu124 does. ROCm torch presents the GPU as device "cuda" (HIP layer), so
// neither the engine nor the sidecar needs a different device string.
// pytorch.org publishes no ROCm wheels for Windows — see rocmWinTorchWheel.
const TorchIndexURLROCm = "https://download.pytorch.org/whl/rocm6.4"

// AMD's PyTorch-on-Windows public preview: wheels are hosted on
// repo.radeon.com (not on any pip index), are built for Python 3.12 ONLY
// (cp312), and support Radeon RX 7000/9000 series + select Ryzen AI APUs with
// a recent Adrenalin driver. Direct wheel URLs — pinned exactly like a lock
// file; bump both together when adopting a newer AMD release.
// https://rocm.docs.amd.com/projects/radeon-ryzen/en/latest/docs/install/installrad/windows/install-pytorch.html
const (
	rocmWinTorchWheel       = "https://repo.radeon.com/rocm/windows/rocm-rel-7.2.1/torch-2.9.1+rocm7.2.1-cp312-cp312-win_amd64.whl"
	rocmWinTorchvisionWheel = "https://repo.radeon.com/rocm/windows/rocm-rel-7.2.1/torchvision-0.24.1+rocm7.2.1-cp312-cp312-win_amd64.whl"
)

// rocmWindowsPythonSeries is the exact Python minor series the cp312 wheels
// above require. Drives both interpreter detection and venv reuse checks.
const rocmWindowsPythonSeries = "3.12"

// TorchSpec is the version constraint we install. Mirroring the engine's
// pyproject.toml exactly so pip is satisfied in one shot — no later "found a
// version that doesn't match, let me swap it" surprises in the engine phase.
const TorchSpec = "torch>=2.6"

// torchInstallArgs returns the `pip` arguments (and a UI message) for the torch
// phase, varying by OS and GPU vendor:
//
//   - macOS: the default PyPI wheels ship Apple's MPS (Metal) backend, so we
//     install torch straight from PyPI with NO custom index. Pinning the cu124
//     index here would fail — that index has no darwin wheels — and even a CPU
//     fallback would lose GPU acceleration on Apple Silicon.
//   - AMD on Windows: AMD's preview wheels from repo.radeon.com (cp312-only —
//     interpreter detection enforces Python 3.12 before we get here).
//     --no-cache-dir per AMD's install docs: the ~4 GB wheels would otherwise
//     double their disk cost in pip's cache.
//   - AMD on Linux: the ROCm 6.4 build from the pytorch.org index.
//   - NVIDIA / no GPU detected on Windows/Linux: the CUDA 12.4 build from the
//     pytorch.org index (cu124 wheels run CPU-only too, so "no GPU" keeps the
//     historical default rather than guessing).
//
// torchvision IS installed here (from the same source as torch, so the GPU build
// matches): the Anima / Cosmos transformer forward calls
// torchvision.transforms.functional.resize on its padding mask, and diffusers
// only imports it under is_torchvision_available() — without torchvision the
// forward raises "name 'transforms' is not defined". Pinning it to the same
// source as torch avoids pip pulling a mismatched CPU wheel from PyPI.
//
// The returned message carries its i18n key alongside the English text: the
// renderer owns the display language, so anything the user reads must travel as
// a key (see prog below).
func torchInstallArgs(g gpu.Info) (args []string, message types.InstallProgress) {
	switch {
	case runtime.GOOS == "darwin":
		return []string{"install", "--upgrade", TorchSpec, "torchvision"},
			prog("torch", "Downloading torch + torchvision (Apple Silicon / MPS) from PyPI", "install.torchMps", nil)
	case g.Vendor == gpu.VendorAMD && runtime.GOOS == "windows":
		return []string{"install", "--upgrade", "--no-cache-dir", rocmWinTorchWheel, rocmWinTorchvisionWheel},
			prog("torch", "Downloading torch + torchvision (AMD ROCm 7.2.1 Windows preview, ~4 GB) — this is the long one", "install.torchRocmWin", nil)
	case g.Vendor == gpu.VendorAMD:
		return []string{"install", "--upgrade", TorchSpec, "torchvision", "--index-url", TorchIndexURLROCm},
			prog("torch", "Downloading torch + torchvision (AMD ROCm 6.4, ~4 GB) — this is the long one", "install.torchRocm", nil)
	default:
		return []string{"install", "--upgrade", TorchSpec, "torchvision", "--index-url", TorchIndexURL},
			prog("torch", "Downloading torch + torchvision (CUDA 12.4, ~3 GB) — this is the long one", "install.torchCuda", nil)
	}
}

// prog builds a progress event that the renderer can translate: Message is the
// English text (kept for the log line and as the fallback when a build doesn't
// know the key yet), MessageKey + MessageArgs are what the UI actually renders.
// Values in args are pre-formatted — paths, versions and byte sizes read the
// same in every locale.
func prog(phase, text, key string, args map[string]string) types.InstallProgress {
	return types.InstallProgress{Phase: phase, Message: text, MessageKey: key, MessageArgs: args}
}

// describeGPU renders the detection result for the install log / progress UI.
func describeGPU(g gpu.Info) types.InstallProgress {
	switch g.Vendor {
	case gpu.VendorNVIDIA, gpu.VendorAMD:
		// The GPU name (and VRAM) is one interpolated value so translators get a
		// single sentence rather than a suffix to bolt on.
		name := g.Name
		if g.VRAMGiB > 0 {
			name += fmt.Sprintf(" (%.0f GiB VRAM)", g.VRAMGiB)
		}
		args := map[string]string{"gpu": name}
		s := "Detected GPU: " + name
		if g.Vendor == gpu.VendorAMD {
			if runtime.GOOS == "windows" {
				return prog("detect", s+" — using AMD's ROCm-for-Windows preview build (Radeon RX 7000/9000 + select Ryzen AI; needs a recent Adrenalin driver)", "install.gpuAmdWin", args)
			}
			return prog("detect", s+" — using the ROCm torch build", "install.gpuAmd", args)
		}
		return prog("detect", s, "install.gpuFound", args)
	case gpu.VendorApple:
		return prog("detect", "Detected Apple Silicon — using the MPS torch build", "install.gpuApple", nil)
	default:
		return prog("detect", "No NVIDIA/AMD GPU detected — installing the default CUDA build (runs CPU-only without one)", "install.gpuNone", nil)
	}
}

// onnxRuntimePackage picks the onnxruntime wheel for the editing tools' ONNX
// models (upscale, background removal, eraser, click-to-select, restore faces):
//
//   - NVIDIA on Windows/Linux: onnxruntime-gpu, pinned to a CUDA 12 build
//     (OnnxRuntimeGPUVersion) that matches the cu124 torch the torch phase installs;
//   - any other GPU on Windows: onnxruntime-directml (AMD / Intel via DirectX 12);
//   - everything else (macOS, Linux AMD/none): plain onnxruntime (CPU; the
//     engine's [tools] extra already installed it).
//
// The flavors all ship the same "onnxruntime" import package, so they cannot
// coexist: the phase uninstalls the plain wheel first, and puts it back when
// the accelerated one fails to install (the tools then run on CPU).
func onnxRuntimePackage(goos string, v gpu.Vendor) string {
	switch {
	case goos == "darwin":
		return "onnxruntime"
	case v == gpu.VendorNVIDIA:
		return "onnxruntime-gpu"
	case goos == "windows":
		return "onnxruntime-directml"
	default:
		return "onnxruntime"
	}
}

// OnnxRuntimeGPUVersion pins onnxruntime-gpu to a CUDA 12 build. Newer
// releases on PyPI are built for CUDA 13: next to the cu124 torch they cannot
// load cuBLAS/cuDNN and the CUDA provider silently falls back to CPU
// (validated: 1.23.2 runs on CUDA with torch's DLLs, 1.31 does not).
const OnnxRuntimeGPUVersion = "1.23.2"

// onnxRuntimeSpec is the pip requirement for an onnxRuntimePackage result.
func onnxRuntimeSpec(pkg string) string {
	if pkg == "onnxruntime-gpu" {
		return pkg + "==" + OnnxRuntimeGPUVersion
	}
	return pkg
}

// installOnnxRuntime swaps the CPU onnxruntime pulled by the [tools] extra for
// the GPU flavor. Best-effort: a failure leaves (or restores) the CPU wheel,
// the tools still work — slower — so it never fails the install.
func (i *Installer) installOnnxRuntime(ctx context.Context, venvPython string, g gpu.Info, emit func(types.InstallProgress)) {
	pkg := onnxRuntimePackage(runtime.GOOS, g.Vendor)
	if pkg == "onnxruntime" {
		return // the [tools] extra already installed it
	}
	emit(prog("onnxruntime", "Installing "+pkg+" (GPU runtime for the editing tools)", "install.onnxRuntime",
		map[string]string{"pkg": pkg}))
	i.bus.Info("installer", "onnxruntime phase start", map[string]any{"pkg": pkg})
	_ = i.runPip(ctx, venvPython, "onnxruntime", emit, "uninstall", "-y", "onnxruntime", "onnxruntime-gpu", "onnxruntime-directml")
	if err := i.runPip(ctx, venvPython, "onnxruntime", emit, "install", "--upgrade", onnxRuntimeSpec(pkg)); err != nil {
		i.bus.Warn("installer", pkg+" install failed; editing tools fall back to CPU", map[string]any{"err": err.Error()})
		_ = i.runPip(ctx, venvPython, "onnxruntime", emit, "install", "onnxruntime")
		emit(prog("onnxruntime", pkg+" install failed (non-fatal: tools run on CPU)", "install.onnxRuntimeFailed",
			map[string]string{"pkg": pkg}))
		return
	}
	emit(done100(prog("onnxruntime", pkg+" installed", "install.onnxRuntimeDone", map[string]string{"pkg": pkg})))
}

// SDEmbedTarball is the GitHub archive URL for sd_embed (weighted prompt
// embeddings + BREAK keyword). MUST be installed with --no-deps because
// sd_embed's setup.py declares unconstrained `torch` + `torchvision`
// dependencies that would clobber our CUDA torch with the CPU wheel.
// All transitive deps it actually uses (torch, transformers, ftfy) are
// already in imference-engine[sdxl,sd15,zimage,flux,chroma,qwenimage,anima].
//
// Pinned to a COMMIT, not refs/heads/main: sd_embed has no PyPI release, so a
// moving `main` would silently change prompt-encoding behaviour between installs
// (and can't be rolled back). This SHA is the current head of main (2025-04-24).
const SDEmbedTarball = "sd-embed @ https://github.com/xhinker/sd_embed/archive/4a47f71150a22942fa606fb741a1c971d95ba56f.tar.gz"

// SDXLModelURL is the default single-file SDXL checkpoint the app downloads so
// the user never has to hand-pick a .safetensors. Must point directly at a
// .safetensors file (a 200 response with the raw bytes — not an HTML page or a
// redirect to a login). The cache filename is derived from this URL's basename
// in app.sdxlModelPath, so different models cache to different files.
const SDXLModelURL = "https://gen-models.ml-cnd-gen.cc/sdxl/cyberrealisticPony_v130.safetensors"

// sdxlModelMinBytes is the cross-launch reuse floor: an existing file at the
// model path larger than this is treated as a complete prior download and
// reused. It's deliberately a loose "this is plausibly a real multi-GB
// checkpoint, not a saved error page or stub" sanity bound rather than an
// exact size — true completeness of a fresh download is enforced separately by
// modelfetch's Content-Length check. Kept model-agnostic so swapping
// SDXLModelURL doesn't require retuning it.
const sdxlModelMinBytes = 1_000_000_000

type Options struct {
	// VenvDir is where the engine venv lives. Recommended: os.UserCacheDir()/imference-desktop-go/engine-venv.
	VenvDir string
	// PythonDir is where the app keeps its own Python (see managed_python.go),
	// downloaded on the first install and used to build the venv. Empty = never
	// download one: only a Python already on the machine is used.
	PythonDir string
	// SidecarRequirementsPath points to sidecar/requirements.txt — used in the
	// "sidecar-deps" phase. Caller computes via the same resolver as the
	// sidecar script path (filepath.Join(app.GetAppPath(), "sidecar", "requirements.txt")).
	SidecarRequirementsPath string
	// ModelURL / ModelPath drive the optional "model" phase: download the SDXL
	// weights to ModelPath. When ModelPath is empty the phase is skipped (e.g.
	// the user wants to supply their own checkpoint). ModelURL defaults to
	// SDXLModelURL when empty but ModelPath is set.
	ModelURL  string
	ModelPath string
	// EngineOnly skips the detect / venv / torch / sidecar-deps phases and just
	// force-replaces the imference-engine package (uninstall + install the pinned
	// tarball) plus sd-embed. Used by the startup version check to upgrade a
	// stale engine without a 3 GB torch re-pull. Requires an existing venv.
	EngineOnly bool
}

// Installer runs the 5-phase setup. Safe to instantiate but only one Install()
// at a time per instance (callers should also serialize at the app layer).
type Installer struct {
	bus *logbus.Bus

	mu      sync.Mutex
	running bool
}

func New(bus *logbus.Bus) *Installer {
	return &Installer{bus: bus}
}

// Install runs all phases sequentially. The progress channel is closed when
// the function returns (success or failure). Caller may pass nil to skip
// progress events and just rely on logbus / final error.
func (i *Installer) Install(ctx context.Context, opts Options, progress chan<- types.InstallProgress) error {
	i.mu.Lock()
	if i.running {
		i.mu.Unlock()
		return errors.New("installer: another install is already in progress")
	}
	i.running = true
	i.mu.Unlock()

	defer func() {
		i.mu.Lock()
		i.running = false
		i.mu.Unlock()
		if progress != nil {
			close(progress)
		}
	}()

	emit := func(p types.InstallProgress) {
		if progress != nil {
			// Non-blocking: drop events if nobody's listening. Prevents
			// install from stalling if the renderer disconnects mid-run.
			select {
			case progress <- p:
			default:
			}
		}
	}

	if opts.EngineOnly {
		return i.reinstallEngineOnly(ctx, opts.VenvDir, emit)
	}

	// ----- Phase 1: detect GPU + Python -----
	// GPU first: the vendor decides the torch wheel source AND (for AMD on
	// Windows, whose preview wheels are cp312-only) which interpreter is
	// acceptable.
	emit(prog("detect", "Detecting GPU…", "install.detectingGpu", nil))
	i.bus.Info("installer", "detect phase start", nil)
	g := gpu.Detect(ctx)
	i.bus.Info("installer", "gpu detected", map[string]any{
		"vendor": string(g.Vendor), "name": g.Name, "vramGiB": g.VRAMGiB,
	})
	emit(describeGPU(g))

	amdWindows := g.Vendor == gpu.VendorAMD && runtime.GOOS == "windows"
	pySeries := "" // "" = any Python >= 3.11
	if amdWindows {
		pySeries = rocmWindowsPythonSeries
	}
	// A Python is only needed to CREATE the venv. A healthy venv is reused as
	// is, so a Reinstall never fails (or downloads anything) over a missing
	// interpreter it would not have used.
	var py types.PythonInfo
	if venvReusable(ctx, opts.VenvDir, pySeries) {
		i.bus.Info("installer", "venv is reusable, skipping Python lookup", map[string]any{"dir": opts.VenvDir})
	} else {
		var err error
		py, err = i.acquirePython(ctx, opts.PythonDir, pySeries, emit)
		if err != nil {
			i.bus.Error("installer", "detect failed", map[string]any{"err": err.Error()})
			emit(types.InstallProgress{Phase: "error", Error: err.Error(), Done: true})
			return err
		}
		i.bus.Info("installer", "detect ok", map[string]any{"path": py.Path, "version": py.Version})
	}

	// ----- Phase 2: ensure venv (create if missing, reuse if healthy) -----
	emit(prog("venv", "Checking venv at "+opts.VenvDir, "install.checkingVenv", map[string]string{"dir": opts.VenvDir}))
	i.bus.Info("installer", "venv phase start", map[string]any{"dir": opts.VenvDir})
	reused, err := i.ensureVenv(ctx, py.Path, opts.VenvDir, pySeries)
	if err != nil {
		i.bus.Error("installer", "venv failed", map[string]any{"err": err.Error()})
		emit(types.InstallProgress{Phase: "error", Error: err.Error(), Done: true})
		return err
	}
	venvPython := venvPythonPath(opts.VenvDir)
	venvMsg := prog("venv", "Venv created", "install.venvCreated", nil)
	if reused {
		venvMsg = prog("venv", "Venv already present, reusing", "install.venvReused", nil)
	}
	i.bus.Info("installer", "venv ok", map[string]any{"python": venvPython, "reused": reused})
	emit(venvMsg)

	// ----- Phase 3: pip install torch (CUDA/ROCm on Win/Linux, MPS on macOS) -----
	torchArgs, torchMsg := torchInstallArgs(g)
	emit(torchMsg)
	i.bus.Info("installer", "torch phase start", map[string]any{
		"os": runtime.GOOS, "gpu": string(g.Vendor), "args": torchArgs,
	})
	if err := i.runPip(ctx, venvPython, "torch", emit, torchArgs...); err != nil {
		emit(types.InstallProgress{Phase: "error", Error: err.Error(), Done: true})
		return err
	}
	emit(done100(prog("torch", "torch installed", "install.torchInstalled", nil)))

	// ----- Phase 4: pip install sidecar deps (runqy-python) -----
	emit(prog("sidecar-deps", "Installing runqy-python (stdio protocol)", "install.sidecarDeps", nil))
	i.bus.Info("installer", "sidecar-deps phase start", map[string]any{"reqs": opts.SidecarRequirementsPath})
	if err := i.runPip(ctx, venvPython, "sidecar-deps", emit,
		"install", "-r", opts.SidecarRequirementsPath,
	); err != nil {
		emit(types.InstallProgress{Phase: "error", Error: err.Error(), Done: true})
		return err
	}
	emit(done100(prog("sidecar-deps", "Sidecar deps installed", "install.sidecarDepsDone", nil)))

	// ----- Phase 5: pip install imference-engine -----
	engineSpec, editable := resolveEngineSource()
	engineMsg := prog("engine", "Downloading imference-engine from GitHub", "install.engineDownload", nil)
	if editable {
		engineMsg = prog("engine", "Installing imference-engine from local source (editable)", "install.engineEditable", nil)
	}
	emit(engineMsg)
	i.bus.Info("installer", "engine phase start", map[string]any{
		"spec":     engineSpec,
		"editable": editable,
	})
	pipArgs := []string{"install"}
	if editable {
		pipArgs = append(pipArgs, "-e")
	}
	pipArgs = append(pipArgs, engineSpec)
	if err := i.runPip(ctx, venvPython, "engine", emit, pipArgs...); err != nil {
		emit(types.InstallProgress{Phase: "error", Error: err.Error(), Done: true})
		return err
	}
	emit(done100(prog("engine", "imference-engine installed", "install.engineInstalled", nil)))

	// ----- Phase 5b: onnxruntime flavor for the editing tools -----
	i.installOnnxRuntime(ctx, venvPython, g, emit)

	// ----- Phase 6: pip install sd-embed (weighted prompts + BREAK keyword) -----
	// Separate phase BECAUSE sd_embed's setup.py declares unconstrained torch +
	// torchvision deps. Without --no-deps, pip would tear down our CUDA torch
	// and install the CPU wheel as a "satisfying" alternative. With --no-deps,
	// we just pull the sd_embed module bytes into site-packages and rely on
	// the engine's existing torch/transformers/ftfy install.
	emit(types.InstallProgress{
		Phase:      "extras",
		Message:    "Installing sd-embed (weighted prompts) with --no-deps",
		MessageKey: "install.sdEmbed",
	})
	i.bus.Info("installer", "extras phase start", map[string]any{"tarball": SDEmbedTarball})
	if err := i.runPip(ctx, venvPython, "extras", emit,
		"install", "--no-deps", SDEmbedTarball,
	); err != nil {
		// Non-fatal: the engine works without sd_embed, just falls back to raw
		// prompts (with a runtime warning). Log + continue.
		i.bus.Warn("installer", "sd-embed install failed; engine will use raw prompts", map[string]any{
			"err": err.Error(),
		})
		emit(prog("extras", "sd-embed install failed (non-fatal)", "install.sdEmbedFailed", nil))
	} else {
		emit(done100(prog("extras", "sd-embed installed", "install.sdEmbedDone", nil)))
	}

	// ----- Phase 7: download SDXL weights (optional) -----
	// Skipped when the caller supplies no ModelPath (e.g. user brings their own
	// checkpoint). The download is atomic + reuse-aware, so a Reinstall with the
	// model already present is a fast no-op rather than a 7 GB re-pull.
	if opts.ModelPath != "" {
		modelURL := opts.ModelURL
		if modelURL == "" {
			modelURL = SDXLModelURL
		}
		emit(prog("model", "Downloading SDXL weights (~6.9 GB)", "install.sdxlWeights", nil))
		i.bus.Info("installer", "model phase start", map[string]any{"url": modelURL, "dest": opts.ModelPath})
		reused, derr := modelfetch.New(i.bus).Fetch(ctx, modelURL, opts.ModelPath, sdxlModelMinBytes,
			func(p modelfetch.Progress) {
				ev := prog("model", fmt.Sprintf("Downloading SDXL weights — %s / %s", humanBytes(p.Downloaded), humanBytes(p.Total)),
					"install.sdxlWeightsProgress", map[string]string{"done": humanBytes(p.Downloaded), "total": humanBytes(p.Total)})
				ev.PercentEstimate = p.Percent
				emit(ev)
			},
		)
		if derr != nil {
			i.bus.Error("installer", "model download failed", map[string]any{"err": derr.Error()})
			emit(types.InstallProgress{Phase: "error", Error: derr.Error(), Done: true})
			return derr
		}
		msg := prog("model", "SDXL weights downloaded", "install.sdxlWeightsDone", nil)
		if reused {
			msg = prog("model", "SDXL weights already present, reusing", "install.sdxlWeightsReused", nil)
		}
		i.bus.Info("installer", "model ok", map[string]any{"reused": reused, "path": opts.ModelPath})
		emit(done100(msg))
	}

	// ----- Done -----
	i.bus.Info("installer", "install complete", map[string]any{"python": venvPython})
	emit(types.InstallProgress{
		Phase:           "done",
		Message:         "Engine ready at " + venvPython,
		MessageKey:      "install.engineReady",
		MessageArgs:     map[string]string{"path": venvPython},
		PercentEstimate: 100,
		Done:            true,
	})
	return nil
}

// reinstallEngineOnly force-replaces just the imference-engine package (+ the
// best-effort sd-embed extra) in an existing venv, skipping the expensive
// torch / venv phases. The uninstall makes the pinned tarball authoritative (a
// direct-URL pip install can otherwise treat a same-named install as already
// satisfied), and the tarball's own pins pull any upgraded transitive deps
// (e.g. diffusers 0.38 -> 0.39). Shares the "engine"/"extras" phase labels with
// Install so the frontend's progress UI renders identically.
func (i *Installer) reinstallEngineOnly(
	ctx context.Context, venvDir string, emit func(types.InstallProgress),
) error {
	venvPython := venvPythonPath(venvDir)
	if _, err := os.Stat(venvPython); err != nil {
		e := fmt.Errorf("engine-only reinstall: venv python missing at %s", venvPython)
		emit(types.InstallProgress{Phase: "error", Error: e.Error(), Done: true})
		return e
	}

	// The pinned engine needs Python >= 3.11: on an older venv the install
	// below would fail AFTER the uninstall, leaving no engine at all. Refuse
	// before touching anything — a full install rebuilds the venv.
	if v := VenvPythonVersion(ctx, venvDir); v != "" && !PythonMeetsFloor(v) {
		e := fmt.Errorf("engine-only reinstall: the engine environment runs Python %s, the engine needs %d.%d or newer — reinstall the local engine to rebuild it",
			v, minPyMajor, minPyMinor)
		emit(types.InstallProgress{Phase: "error", Error: e.Error(), Done: true})
		return e
	}

	// Force-uninstall first (best-effort: a missing package is not an error).
	emit(prog("engine", "Removing outdated imference-engine", "install.engineRemoving", nil))
	i.bus.Info("installer", "engine-only: uninstall", nil)
	_ = i.runPip(ctx, venvPython, "engine", emit, "uninstall", "-y", "imference-engine")

	engineSpec, editable := resolveEngineSource()
	emit(prog("engine", "Installing pinned imference-engine", "install.enginePinned", nil))
	i.bus.Info("installer", "engine-only: install", map[string]any{"spec": engineSpec, "editable": editable})
	pipArgs := []string{"install"}
	if editable {
		pipArgs = append(pipArgs, "-e")
	}
	pipArgs = append(pipArgs, engineSpec)
	if err := i.runPip(ctx, venvPython, "engine", emit, pipArgs...); err != nil {
		emit(types.InstallProgress{Phase: "error", Error: err.Error(), Done: true})
		return err
	}
	emit(done100(prog("engine", "imference-engine installed", "install.engineInstalled", nil)))

	// The reinstall pulls the plain CPU onnxruntime back in via [tools]: swap
	// the GPU flavor in again.
	i.installOnnxRuntime(ctx, venvPython, gpu.Detect(ctx), emit)

	// sd-embed (weighted prompts) — same best-effort --no-deps as the full install.
	emit(prog("extras", "Installing sd-embed (weighted prompts) with --no-deps", "install.sdEmbed", nil))
	if err := i.runPip(ctx, venvPython, "extras", emit, "install", "--no-deps", SDEmbedTarball); err != nil {
		i.bus.Warn("installer", "sd-embed install failed; engine will use raw prompts", map[string]any{"err": err.Error()})
		emit(prog("extras", "sd-embed install failed (non-fatal)", "install.sdEmbedFailed", nil))
	} else {
		emit(done100(prog("extras", "sd-embed installed", "install.sdEmbedDone", nil)))
	}

	i.bus.Info("installer", "engine-only reinstall complete", map[string]any{"python": venvPython})
	emit(types.InstallProgress{
		Phase: "done", Message: "Engine updated at " + venvPython,
		MessageKey: "install.engineUpdated", MessageArgs: map[string]string{"path": venvPython},
		PercentEstimate: 100, Done: true,
	})
	return nil
}

// venvReusable reports whether ensureVenv would keep the venv at dir: its
// Python runs, is recent enough for the engine, and is of the required series
// when one is required ("" = any).
func venvReusable(ctx context.Context, dir, requireSeries string) bool {
	v := VenvPythonVersion(ctx, dir)
	return v != "" && PythonMeetsFloor(v) &&
		(requireSeries == "" || strings.HasPrefix(v, requireSeries+"."))
}

// acquirePython returns the interpreter the venv is built from. The app's own
// Python comes first (pythonDir, see managed_python.go): one known version on
// every machine. When it can't be downloaded, a Python already installed on
// the machine is the fallback, as before.
func (i *Installer) acquirePython(
	ctx context.Context, pythonDir, pySeries string, emit func(types.InstallProgress),
) (types.PythonInfo, error) {
	var downloadErr error
	_, supported := managedPythonFor(runtime.GOOS, runtime.GOARCH)
	if pythonDir != "" && supported && (pySeries == "" || pySeries == ManagedPythonSeries) {
		args := map[string]string{"version": ManagedPythonVersion}
		msg := prog("detect", "Getting Python "+ManagedPythonVersion+" for the local engine…", "install.gettingPython", args)
		emit(msg)
		py, err := ensureManagedPython(ctx, nil, pythonDir, func(pct int) {
			p := msg
			p.PercentEstimate = pct
			emit(p)
		})
		if err == nil {
			emit(prog("detect", "Python "+py.Version+" ready", "install.pythonReady", map[string]string{"version": py.Version}))
			return py, nil
		}
		if ctx.Err() != nil {
			return types.PythonInfo{}, ctx.Err()
		}
		downloadErr = err
		i.bus.Warn("installer", "bundled Python unavailable, falling back to one on this machine", map[string]any{"err": err.Error()})
		emit(prog("detect", "Couldn't download Python, looking for one on this computer…", "install.pythonFallback", nil))
	}

	pyMsg := prog("detect", "Looking for Python 3.11+ on PATH…", "install.lookingPython", nil)
	if pySeries != "" {
		pyMsg = prog("detect",
			"Looking for Python "+pySeries+" on PATH (required by AMD's ROCm-for-Windows torch wheels)…",
			"install.lookingPythonAmd", map[string]string{"series": pySeries})
	}
	emit(pyMsg)
	py, err := detectPythonSeries(ctx, pySeries)
	if err != nil {
		if downloadErr != nil {
			// Both routes failed: the download is the one the user can fix
			// without installing anything, so it leads.
			return types.PythonInfo{}, fmt.Errorf(
				"installer: could not download Python for the engine (%v). Check your connection and click Install again. "+
					"No usable Python was found on this computer either: %w", downloadErr, err)
		}
		return types.PythonInfo{}, err
	}
	emit(prog("detect", fmt.Sprintf("Found Python %s at %s", py.Version, py.Path),
		"install.foundPython", map[string]string{"version": py.Version, "path": py.Path}))
	return py, nil
}

// ensureVenv returns (reused, error). When the venv at `dir` already has a
// working python.exe (of the required series, when one is required), it's
// reused — pip in the subsequent phases will say "already satisfied" for
// cached deps, turning a Reinstall click into a ~30s no-op instead of a 9 min
// rebuild. When the venv is missing, its python can't even report --version,
// or it's the wrong Python series (e.g. a 3.11 venv from a pre-AMD install on
// a machine that now needs the cp312-only ROCm wheels), we wipe + recreate
// from scratch.
//
// requireSeries is a "major.minor" string ("3.12") or "" for "any".
//
// To force a true fresh install (e.g. to refresh the engine code from main
// when the version number hasn't bumped), delete the venv folder manually:
//
//	Remove-Item -Recurse "$env:LOCALAPPDATA\imference-desktop-go\engine-venv"
//
// then click Reinstall.
func (i *Installer) ensureVenv(ctx context.Context, pythonPath, dir, requireSeries string) (bool, error) {
	venvPython := venvPythonPath(dir)
	if _, err := os.Stat(venvPython); err == nil {
		checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		probe := exec.CommandContext(checkCtx, venvPython, "--version")
		probe.SysProcAttr = hideWindowAttr() // no console flash under the GUI build
		out, probeErr := probe.Output()
		if probeErr == nil {
			// "--version" prints "Python X.Y.Z".
			version := strings.TrimPrefix(strings.TrimSpace(string(out)), "Python ")
			switch {
			case !PythonMeetsFloor(version):
				// A venv built on a Python the pinned engine no longer installs
				// on (3.10): rebuild it on the interpreter just detected.
				i.bus.Warn("installer", "existing venv Python is too old for the engine, wiping", map[string]any{
					"dir": dir, "have": version, "need": fmt.Sprintf("%d.%d+", minPyMajor, minPyMinor),
				})
			case requireSeries == "" || strings.HasPrefix(version, requireSeries+"."):
				i.bus.Info("installer", "reusing existing venv", map[string]any{"dir": dir, "version": version})
				return true, nil
			default:
				i.bus.Warn("installer", "existing venv is the wrong Python series, wiping", map[string]any{
					"dir": dir, "have": version, "need": requireSeries,
				})
			}
		} else {
			i.bus.Warn("installer", "existing venv python is broken, wiping", map[string]any{"dir": dir})
		}
	}

	if _, err := os.Stat(dir); err == nil {
		i.bus.Info("installer", "wiping existing venv", map[string]any{"dir": dir})
		if err := os.RemoveAll(dir); err != nil {
			return false, fmt.Errorf("installer: wipe existing venv %s: %w", dir, err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return false, fmt.Errorf("installer: mkdir %s: %w", filepath.Dir(dir), err)
	}

	cmd := exec.CommandContext(ctx, pythonPath, "-m", "venv", dir)
	cmd.SysProcAttr = hideWindowAttr()
	out, err := cmd.CombinedOutput()
	if err != nil {
		i.bus.Error("installer", "venv create failed", map[string]any{
			"err":    err.Error(),
			"output": string(out),
		})
		return false, fmt.Errorf("installer: create venv: %w (output: %s)", err, string(out))
	}
	return false, nil
}

// pipProgressRE matches lines like:
//
//	"Downloading torch-2.6.0+cu121-cp311-cp311-win_amd64.whl (2.7 GB)"
//
// and the live-progress lines pip prints during big downloads:
//
//	"  ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━ 1.2/2.7 GB 1.5 MB/s eta 0:14"
//
// We don't reliably get a percent from pip, so we estimate from the human-readable
// fraction. Best-effort — when it fails we just emit Percent=0 and the UI shows
// an indeterminate bar.
var pipFractionRE = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*/\s*(\d+(?:\.\d+)?)\s*([KMGT]?B)`)

// runPip executes `<venvPython> -m pip <args...>`, streams stdout/stderr line
// by line to the logbus (trace level), and tries to parse progress percentages
// out of pip's output to publish via emit().
func (i *Installer) runPip(
	ctx context.Context,
	venvPython, phase string,
	emit func(types.InstallProgress),
	args ...string,
) error {
	allArgs := append([]string{"-m", "pip"}, args...)
	cmd := exec.CommandContext(ctx, venvPython, allArgs...)
	cmd.SysProcAttr = hideWindowAttr()
	// Disable pip's animations so we get parseable per-line output.
	cmd.Env = append(os.Environ(),
		"PIP_PROGRESS_BAR=on", // keep progress, but on a new line each tick
		"PYTHONUNBUFFERED=1",  // flush per line
		"PIP_DISABLE_PIP_VERSION_CHECK=1",
	)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("installer: stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("installer: stderr pipe: %w", err)
	}

	i.bus.Info("installer", "running pip", map[string]any{"args": args})
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("installer: pip start: %w", err)
	}

	// Drain both streams in parallel — they get the same treatment.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); i.consumePipLines(stdout, phase, emit) }()
	go func() { defer wg.Done(); i.consumePipLines(stderr, phase, emit) }()
	wg.Wait()

	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("installer: pip %s failed: %w", phase, err)
	}
	i.bus.Info("installer", "pip ok", map[string]any{
		"phase":    phase,
		"duration": time.Since(start).String(),
	})
	return nil
}

func (i *Installer) consumePipLines(r io.Reader, phase string, emit func(types.InstallProgress)) {
	scanner := bufio.NewScanner(r)
	// pip download progress lines can be long-ish; bump the buffer.
	scanner.Buffer(make([]byte, 0, 64*1024), 256*1024)
	// Custom split: pip emits the live download progress with carriage returns
	// (\r) instead of newlines so a single terminal line gets overwritten in
	// place. Default ScanLines only sees \n, so during the ~5min torch download
	// we'd hear nothing. Splitting on either character lets each \r-update
	// surface as its own "line" — empty tokens get dropped by the consumer.
	scanner.Split(scanLinesOrCRs)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		i.bus.Trace("installer", line, nil)
		if pct, ok := parsePipPercent(line); ok {
			// Raw pip output — deliberately NOT translated (no MessageKey): it's
			// tool output like the log lines below it, not prose we authored.
			emit(types.InstallProgress{
				Phase:           phase,
				Message:         truncate(line, 120),
				PercentEstimate: pct,
			})
		}
	}
}

// scanLinesOrCRs is a bufio.SplitFunc that treats either \r or \n as a line
// terminator. Empty tokens are returned for consecutive separators (e.g. \r\n
// produces a token then an empty token); the consumer must filter them.
func scanLinesOrCRs(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	for i, b := range data {
		if b == '\n' || b == '\r' {
			return i + 1, data[:i], nil
		}
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func parsePipPercent(line string) (int, bool) {
	m := pipFractionRE.FindStringSubmatch(line)
	if m == nil {
		return 0, false
	}
	cur, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, false
	}
	tot, err := strconv.ParseFloat(m[2], 64)
	if err != nil || tot == 0 {
		return 0, false
	}
	pct := int((cur / tot) * 100)
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return pct, true
}

// venvPythonPath returns the path to the venv's interpreter. On Windows venvs
// the exe lives at Scripts/python.exe; on POSIX it's bin/python.
func venvPythonPath(venvDir string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(venvDir, "Scripts", "python.exe")
	}
	return filepath.Join(venvDir, "bin", "python")
}

// VenvPython is the exported variant for callers (app.go) that need to read
// the resolved interpreter path after a successful install.
func VenvPython(venvDir string) string {
	return venvPythonPath(venvDir)
}

// EngineInfoFor probes whether a venv at the given path looks usable. We don't
// try to import imference_engine here — just check the interpreter exists, runs,
// and reports a version. The sidecar's healthz handles the deeper validation.
func EngineInfoFor(ctx context.Context, venvDir string) types.EngineInfo {
	py := venvPythonPath(venvDir)
	info := types.EngineInfo{VenvDir: venvDir, PythonPath: py, PinnedVersion: PinnedEngineVersion()}
	if _, err := os.Stat(py); err != nil {
		return info
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	probe := exec.CommandContext(probeCtx, py, "--version")
	probe.SysProcAttr = hideWindowAttr() // no console flash under the GUI build
	if err := probe.Run(); err != nil {
		return info
	}
	info.Installed = true
	info.EngineVersion, info.Dev, info.DevPath = probeEngineMeta(ctx, py)
	// A Dev (editable) checkout is intentionally pinned to whatever the working
	// tree says — never flag it "outdated", or the startup check (ensureEngineUpToDate)
	// would uninstall it and reinstall the release tarball, clobbering the dev
	// source (even if the IMFERENCE_ENGINE_SOURCE env var was forgotten this launch).
	if !info.Dev && info.PinnedVersion != "" && info.EngineVersion != "" &&
		info.EngineVersion != info.PinnedVersion {
		info.Outdated = true
	}
	return info
}

// probeEngineMeta reads the installed imference-engine version AND whether it's
// an editable (dev) install, from the venv. The version comes from
// importlib.metadata. The editable/dev flag is derived from WHERE the package
// resolves: importlib.util.find_spec locates imference_engine's source without
// importing it (no heavy torch import), and if that path is OUTSIDE the venv
// prefix, it's an editable checkout (`pip install -e <local source>`). This is
// more robust than PEP 610 direct_url.json, which older pip (23.x) editable
// installs don't reliably expose via importlib.metadata. devPath is the source
// repo root. Returns ("", false, "") when the package isn't installed or the
// probe fails/times out — callers treat "" as "unknown".
func probeEngineMeta(ctx context.Context, py string) (version string, dev bool, devPath string) {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// Prints up to 3 lines: version, then (only when editable) "1" + repo root.
	const script = `import importlib.metadata as m, importlib.util, sys, os
try:
    print(m.version('imference-engine'))
except Exception:
    print('')
spec = importlib.util.find_spec('imference_engine')
if spec and spec.origin:
    o = os.path.realpath(spec.origin)
    prefix = os.path.realpath(sys.prefix)
    if not o.startswith(prefix + os.sep):  # source lives outside the venv → editable
        print('1')
        print(os.path.dirname(os.path.dirname(o)))  # .../repo/imference_engine/__init__.py -> repo
`
	cmd := exec.CommandContext(probeCtx, py, "-c", script)
	cmd.SysProcAttr = hideWindowAttr()
	out, err := cmd.Output()
	if err != nil {
		return "", false, ""
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], "\r")
	}
	if len(lines) >= 1 {
		version = strings.TrimSpace(lines[0])
	}
	if len(lines) >= 2 && strings.TrimSpace(lines[1]) == "1" {
		dev = true
	}
	if dev && len(lines) >= 3 {
		devPath = strings.TrimSpace(lines[2])
	}
	return version, dev, devPath
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// humanBytes renders a byte count as a short human string ("6.9 GB"). Returns
// "?" for a negative total (server sent no Content-Length).
func humanBytes(n int64) string {
	if n < 0 {
		return "?"
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for x := n / unit; x >= unit; x /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

// done100 marks a phase-complete event (100%), keeping the prog() call sites
// free of struct-literal noise.
func done100(p types.InstallProgress) types.InstallProgress {
	p.PercentEstimate = 100
	return p
}
