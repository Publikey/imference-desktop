"""Python sidecar for imference-desktop-go.

Long-running process spawned by the Go side. Communicates over stdin/stdout
using runqy-python's JSON-lines protocol — same protocol the GPU workers
(sdxl-multimodel-v2) use under Runqy in production. One subprocess = one
loaded engine.

Wire shape (set by runqy_python):
  Go → Python (stdin)  : {"task_id": "...", "payload": {...}}
  Python → Go (stdout) : {"task_id": "...", "result": {...}, "error": null, "retry": false}
                         or {"status": "ready"} once the engine has loaded.
  Python → Go (stderr) : free-form logs (everything written via `logging`).

Logs from the engine and from this script land in stderr → the Go parent
streams them into the in-app LogPanel automatically. No need for a separate
log-tail endpoint.

Boot config via env vars:
    IMFERENCE_LOCAL_SDXL_PATH   absolute path to a .safetensors checkpoint (required)

    Engine runtime knobs are read by RuntimeConfig.from_env() — IMAGE_DEVICE,
    IMAGE_MODEL_CDN, IMAGE_MODEL_CACHE, IMAGE_USE_TINY_VAE,
    IMAGE_ENABLE_CPU_OFFLOAD, MAX_GPU_MODELS, MAX_CPU_MODELS. The Go parent sets
    the CDN + offline cache so a cold load never touches HuggingFace.
"""
from __future__ import annotations

import base64
import io
import logging
import os
import sys

from runqy_python import load, run, task

# Force all logging output to stderr so the JSON protocol on stdout stays
# pristine. runqy_python._protect_stdout() also redirects sys.stdout to
# stderr internally — this is belt-and-suspenders.
logging.basicConfig(
    stream=sys.stderr,
    level=logging.INFO,
    format="%(asctime)s %(levelname)s %(name)s: %(message)s",
)
logger = logging.getLogger("imference.sidecar")

# Handle under which the single local model is registered. Arbitrary — the
# engine behavior is driven by the backend= passed to register_model, not this
# name. Kept stable so generate() can reference it.
MODEL_NAME = "local"

# Instruction-edit backends (Qwen-Image-Edit): only the instruct-edit tool.
EDIT_BACKENDS = ("qwenimage-edit", "longcat-edit")


def _device_label(dev) -> str:
    """Render the engine's Device for the ready line / result payloads.

    On AMD, ROCm torch masquerades as CUDA (device string stays "cuda:0"), so
    the raw torch_str can't tell the vendors apart — append a "(rocm)" marker
    using the engine's Device.backend when available. getattr fallback keeps
    this working on engine versions predating the backend property. Must stay
    a single whitespace-free token: the Go parent scrapes it from the ready
    line with `Sidecar ready on (\\S+) device`.
    """
    if dev is None:
        return "unknown"
    label = dev.torch_str
    if getattr(dev, "backend", dev.kind) == "rocm":
        label += "(rocm)"
    return label


# Engine packages holding a per-VRAM build table (weights "auto").
_BUILD_PACKAGES = {
    "flux2-klein": "flux2klein",
    "ernie-image": "ernieimage",
    "lumina2": "lumina2",
    "qwenimage": "qwenimage",
    "longcat": "longcat",
    "longcat-edit": "longcat",
    "moss-image": "mossimage",
}


def _apply_build_offload(runtime, backend: str) -> None:
    """Take the offload mode from the engine's measured build for this card.

    The build a model with engine-managed weights gets (quantization, encoder
    storage) and the offload mode it was measured with go together: the Go
    side's generic VRAM thresholds know nothing about them. Only when the user
    left both offload settings on Auto."""
    pkg = _BUILD_PACKAGES.get(backend)
    if not pkg:
        return
    try:
        import importlib

        builds = importlib.import_module(f"imference_engine.{pkg}.builds")
        from imference_engine.managers.builds import cuda_vram_gb

        build = builds.recommend_build(cuda_vram_gb())
        for key, value in build.runtime_kwargs().items():
            setattr(runtime, key, value)
        logger.info(
            "Engine build for this card: %s (%s) -> enable_offload=%s offload_mode=%s",
            build.name, build.reason, runtime.enable_offload,
            getattr(runtime, "offload_mode", None),
        )
    except Exception:  # noqa: BLE001 — unknown engine version: keep the env settings
        logger.warning("No build table for backend %s; keeping the offload settings", backend, exc_info=True)


@load
def setup() -> dict:
    """Loaded once before the first task. Initializes the engine and
    registers the user's SDXL checkpoint. The returned dict becomes the
    `context` argument passed to every @task call."""
    weights = os.environ.get("IMFERENCE_LOCAL_SDXL_PATH")
    if not weights:
        # Raising from @load makes runqy_python emit {"status":"error",...}
        # on stdout and exit 1 — the Go side surfaces that as a clean
        # startup error in the UI.
        raise RuntimeError("IMFERENCE_LOCAL_SDXL_PATH not set")
    # "auto": the engine picks the build that fits the card and fetches it from
    # the CDN itself (FLUX.2 klein, ERNIE-Image, Qwen-Image 2512, Lumina 2).
    engine_managed = weights.strip().lower() == "auto"
    if engine_managed:
        weights = "auto"
    elif not os.path.isfile(weights):
        raise RuntimeError(f"SDXL weights not found at {weights}")

    # Lazy import — keeps the import chain off the critical path of stdout
    # protection (and helps if the user has a half-broken engine venv).
    from imference_engine import Engine, RuntimeConfig

    # All runtime knobs come from the engine's documented env contract via
    # RuntimeConfig.from_env(): IMAGE_DEVICE, IMAGE_MODEL_CDN, IMAGE_MODEL_CACHE,
    # IMAGE_USE_TINY_VAE, IMAGE_ENABLE_CPU_OFFLOAD, MAX_GPU_MODELS, MAX_CPU_MODELS.
    # The Go parent sets the CDN + offline cache (base-components never hit
    # HuggingFace) and, later, the user's machine-tuning toggles. Anything unset
    # falls back to the engine's host-adaptive defaults (device=auto, etc.).
    runtime = RuntimeConfig.from_env()
    logger.info(
        "Engine runtime: device=%s use_tiny_vae=%s enable_offload=%s "
        "model_cdn=%s model_cache_dir=%s",
        runtime.device, runtime.use_tiny_vae, runtime.enable_offload,
        runtime.model_cdn, runtime.model_cache_dir,
    )

    # Backend selection comes from the Go parent (from the selected catalog
    # entry). Defaults keep the historical SDXL single-file behavior. Z-Image
    # finetunes ship transformer-only and need a base_model repo for the shared
    # tokenizer/text-encoder/VAE (resolved offline via the CDN).
    backend = os.environ.get("IMFERENCE_LOCAL_BACKEND", "sdxl").strip() or "sdxl"
    base_model = os.environ.get("IMFERENCE_LOCAL_BASE_MODEL", "").strip() or None
    shift_raw = os.environ.get("IMFERENCE_BACKEND_SHIFT", "").strip()
    shift = float(shift_raw) if shift_raw else None

    if engine_managed and os.environ.get("IMFERENCE_OFFLOAD_AUTO") == "1":
        _apply_build_offload(runtime, backend)

    logger.info(
        "Loading engine: backend=%s weights=%s base_model=%s shift=%s",
        backend, weights, base_model, shift,
    )
    eng = Engine(runtime=runtime).load()
    eng.register_model(MODEL_NAME, backend=backend, weights_path=weights, base_model=base_model)
    logger.info(f"Sidecar ready on {_device_label(eng._device)} device")
    # Stash resolved device + backend config so generate() can dispatch per
    # backend and echo the device without reaching into Engine private state.
    return {
        "engine": eng,
        "device": _device_label(eng._device),
        "backend": backend,
        "shift": shift,
    }


@task
def generate(payload: dict, ctx: dict) -> dict:
    """Handle one generation request. Payload mirrors the desktop's
    GenerationRequest (camelCase preserved between Go and the renderer).

    Returns a dict with seeds/images/errors arrays aligned by index.
    """
    engine = ctx["engine"]

    # Generation editing tools (vary / inpaint / outpaint, and instruct-edit on
    # an edit model) run here, on the loaded model, through
    # imference_engine.tools.run_tool. Multiple inputs (instruct-edit's
    # "references") arrive as lists of paths. The result is the
    # ToolResult dict with outputs written under output_dir — never base64
    # (the Go reader caps a stdout line at 4 MB).
    if payload.get("tool_id"):
        return _run_tool(payload, engine)

    if ctx.get("backend") in EDIT_BACKENDS:
        # Instruction-edit models have no text-to-image mode (the Go side
        # refuses first; this keeps the message clear for any other caller).
        raise ValueError("this model edits images: use Edit > Edit with instructions")

    prompt = payload.get("prompt")
    if not prompt:
        # @task exceptions are surfaced as {error: traceback} on stdout —
        # so the Go side sees a clear failure rather than a silent empty image.
        raise ValueError("payload.prompt is required")

    # img2img: when a base64 source image is present, decode it to a PIL image
    # and let the engine denoise from it. In img2img the engine derives the
    # output size from the source, so width/height are ignored. None → text2img.
    source_image = None
    src_b64 = payload.get("source_image") or payload.get("sourceImage")
    if src_b64:
        from PIL import Image

        source_image = Image.open(io.BytesIO(base64.b64decode(src_b64))).convert("RGB")
    strength = payload.get("strength")
    if not strength:  # None or 0 → engine default
        strength = 0.75

    # guidance_scale MUST preserve an explicit 0 — for Krea 2 Turbo (and other
    # guidance-distilled models) 0 means "guidance OFF", their nominal recipe;
    # the old `or 6.0` silently turned it into CFG 6 and doubled the transformer
    # passes. For every sampling param, absent/0-for-never-legit-zero values are
    # passed as None so the ENGINE's precedence chain (request > model > engine
    # family > global) fills them — hardcoded fallbacks here would shadow the
    # per-backend recipes (e.g. krea2's 8 steps).
    guidance = payload.get("guidance_scale")
    if guidance is None:
        guidance = payload.get("guidanceScale")

    gen_kwargs = dict(
        model=MODEL_NAME,
        prompt=prompt,
        negative_prompt=payload.get("negative_prompt") or payload.get("negativePrompt"),
        width=payload.get("width") or None,
        height=payload.get("height") or None,
        num_steps=payload.get("num_steps") or payload.get("numSteps") or None,
        guidance_scale=guidance,
        seed=payload.get("seed"),
        source_image=source_image,
        strength=strength,
        batch=1,
    )

    if ctx.get("backend") == "zimage":
        # Z-Image has no CLIP tokenizer (no clip_skip) and a fixed flow-matching
        # scheduler (scheduler ignored). Its sampler behavior is controlled by
        # backend_options["shift"] instead, supplied by the Go side from the
        # model's catalog entry.
        shift = ctx.get("shift")
        if shift:
            gen_kwargs["backend_options"] = {"shift": float(shift)}
    else:
        # SDXL: per-model clip-skip + scheduler injected by the Go side from the
        # catalog entry. None → engine uses its defaults.
        gen_kwargs["clip_skip"] = payload.get("clip_skip") or payload.get("clipSkip")
        gen_kwargs["scheduler"] = payload.get("scheduler") or payload.get("schedulerDefault")

    # User LoRAs ([{source: <local path>, weight}]), validated Go-side against
    # the library and the backend. The engine applies them unfused and clears
    # them after the request.
    loras = payload.get("loras")
    if loras:
        gen_kwargs["loras"] = loras

    result = engine.generate(**gen_kwargs)

    errors_by_index = {e.batch_index: e.error for e in result.errors}
    images_b64: list[str] = []
    error_strs: list[str] = []
    for i, img in enumerate(result.images):
        if img is None:
            images_b64.append("")
            error_strs.append(errors_by_index.get(i, "unknown error"))
        else:
            buf = io.BytesIO()
            img.save(buf, format="PNG")
            images_b64.append(base64.b64encode(buf.getvalue()).decode("ascii"))
            error_strs.append("")

    return {
        "seeds": result.seeds,
        "images": images_b64,
        "errors": error_strs,
        "device": ctx.get("device"),
    }


TOOL_PROGRESS_PREFIX = "IMTOOL_PROGRESS "


def _run_tool(payload: dict, engine) -> dict:
    """Run a generation tool on this sidecar's engine. Payload:
    {"tool_id", "job_id", "inputs": {name: path}, "params", "output_dir"}.
    Returns {"tool": ToolResult.to_dict()} or {"tool_error": {code, message}}."""
    import json

    try:
        from imference_engine.tools import ToolError, run_tool
    except ImportError as e:  # engine predates the tools (< 0.5.0)
        return {"tool_error": {"code": "unsupported_runtime",
                               "message": f"this engine has no editing tools (update to >= 0.5.0): {e}"}}
    job_id = str(payload.get("job_id") or "")

    def progress(stage, fraction):
        try:
            sys.stderr.write(TOOL_PROGRESS_PREFIX + json.dumps(
                {"task_id": job_id, "stage": stage, "fraction": round(float(fraction), 4)}) + "\n")
            sys.stderr.flush()
        except Exception:
            pass

    params = dict(payload.get("params") or {})
    # The sidecar holds one model, registered as MODEL_NAME: the tool must use it.
    params["model"] = MODEL_NAME
    output_dir = payload.get("output_dir")
    if not output_dir:
        return {"tool_error": {"code": "invalid_input", "message": "payload.output_dir is required"}}
    os.makedirs(output_dir, exist_ok=True)
    try:
        res = run_tool(payload["tool_id"], payload.get("inputs") or {}, params,
                       output_dir=output_dir, engine=engine, on_progress=progress)
    except ToolError as e:
        logger.warning("tool %s failed: %s: %s", payload["tool_id"], e.code, e)
        return {"tool_error": e.to_dict()}
    return {"tool": res.to_dict()}


def _warm() -> None:
    """Pre-stage base-components from the CDN so the first real generation does
    not pay the download. Reads the same env contract as setup()
    (IMAGE_MODEL_CDN / IMAGE_MODEL_CACHE), so the parent must set them before
    invoking. SDXL only (~365 MB) — Z-Image / WAN bases are large and are warmed
    lazily on selection instead of here. warm() is best-effort: a failed prefetch
    logs a warning and falls back to a lazy fetch at first use.

    Run standalone:  python main.py warm
    """
    from imference_engine import Engine, RuntimeConfig

    specs = [("sdxl", None)]
    logger.info("Warming base-components: %s", specs)
    Engine(runtime=RuntimeConfig.from_env()).load().warm(specs)
    logger.info("Warm complete")


if __name__ == "__main__":
    if len(sys.argv) > 1 and sys.argv[1] == "warm":
        _warm()
    else:
        run()
