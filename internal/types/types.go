// Package types holds structs shared between the Wails-bound App and the
// internal sub-packages. They double as the JSON contract exposed to the
// React frontend via Wails' auto-generated TS bindings, so JSON tags are
// camelCase to feel native to JS.
package types

// Settings persisted via internal/settings.Store. Empty strings are the
// signal for "not configured" — the frontend offers the SettingsDialog when
// any required field is empty.
type Settings struct {
	APIKey     string `json:"apiKey"`
	PythonPath string `json:"pythonPath"`
	SDXLPath   string `json:"sdxlPath"`
	CloudModel string `json:"cloudModel"`
	// OutputDir overrides where generated images are auto-saved. When empty,
	// defaults to imagesink.DefaultDir() (typically <home>/Pictures/Imference).
	OutputDir string `json:"outputDir"`
	// PaymentMode picks the cloud auth scheme: "bearer" (default; uses APIKey)
	// or "x402" (pays per request from the local wallet on Base mainnet).
	PaymentMode string `json:"paymentMode"`
	// WalletAddress is the public EVM address of the configured wallet,
	// mirrored here for display in the UI when the renderer hasn't unlocked
	// the keychain yet. The private key itself NEVER lives in this file —
	// it's in the OS keychain (Windows Credential Manager).
	WalletAddress string `json:"walletAddress"`
	// LocalModel is the currently-selected local model (chosen from the
	// imference catalog and downloaded to SDXLPath). Nil until the user picks
	// one. Its config drives local generation defaults — see App.GenerateLocal.
	LocalModel *ModelInfo `json:"localModel,omitempty"`
	// PreviousLocalModel is the model code that was loaded before the user
	// switched to a local edit model from the "Edit with instructions" dialog
	// (App.SwitchToEditModel), so App.SwitchBackFromEditModel can restore it.
	PreviousLocalModel string `json:"previousLocalModel,omitempty"`
	// LocalEditModel is the edit model the user picked for local runs in the
	// "Edit with instructions" dialog (App.SetLocalEditModel). Empty = the
	// catalog's first locally runnable edit model.
	LocalEditModel string `json:"localEditModel,omitempty"`
	// EngineRuntime holds host-machine tuning for the engine (device, VAE mode,
	// offload, model-residency caps, WAN quantization). Applied as env vars when
	// the sidecar starts. NOT generation params — those live in the generation UI.
	EngineRuntime EngineRuntimeSettings `json:"engineRuntime"`
	// CloudModelInfo is the full catalog entry for the selected cloud model
	// (CloudModel holds just its code, the value actually sent to the server).
	// Stored so the form selector can show the model's details and seed cloud
	// generation params (steps/cfg/resolution) the same way LocalModel does.
	// Nil until the user picks a cloud model from the form.
	CloudModelInfo *ModelInfo `json:"cloudModelInfo,omitempty"`
	// CustomModels are user-supplied checkpoints (LocalPath set) registered via
	// UseCustomModel, kept so they stay selectable in the model dropdown. The
	// files themselves are referenced in place — never copied, never deleted.
	// UI-only: not a sidecar-affecting field (the active model is LocalModel).
	CustomModels []ModelInfo `json:"customModels,omitempty"`
	// Loras is the user's LoRA library, registered via AddLora. Files are
	// referenced in place — never copied, never deleted.
	Loras []LoraEntry `json:"loras,omitempty"`
	// ModelCacheQuotaBytes caps the total size of downloaded weights. Downloaded
	// models are kept so switching back is instant; past the quota the least
	// recently used are evicted. 0 means the default (modelcache.DefaultQuotaBytes).
	// The ACTIVE model is never evicted, so the total can exceed this transiently.
	// Excludes the shared base-component cache (model-cache/), which is purged
	// manually — those files are shared across every checkpoint of a family.
	ModelCacheQuotaBytes int64 `json:"modelCacheQuotaBytes,omitempty"`
	// ModelCacheMinFreeBytes is the free-space cushion to preserve on the cache
	// volume. Unlike the quota (a housekeeping target), this is a hard wall: a
	// download that would eat into it fails before any network call. 0 = default.
	ModelCacheMinFreeBytes int64 `json:"modelCacheMinFreeBytes,omitempty"`
	// Tools holds the editing-tools preferences.
	Tools ToolsSettings `json:"tools"`
	// UsagePingOff turns off the anonymous once-a-day "this install is active"
	// ping that rides on the model catalog request (internal/usageping).
	UsagePingOff bool `json:"usagePingOff,omitempty"`
}

// ToolsSettings are the editing-tools preferences.
type ToolsSettings struct {
	// Mode is where tools run by default: "auto" (local when this machine can,
	// else the cloud — the default), "local" (always local) or "cloud".
	Mode string `json:"mode,omitempty"`
	// LocalAPIDisabled turns off the 127.0.0.1 HTTP API agents use to run
	// tools locally (enabled by default; the zero value keeps it on).
	LocalAPIDisabled bool `json:"localApiDisabled,omitempty"`
	// AgentsCanSpend lets AI agents (the Imference MCP server) use this
	// account's API key for cloud runs: the local API hands it out on request
	// (GET /v1/cloud-credentials). Off by default.
	AgentsCanSpend bool `json:"agentsCanSpend,omitempty"`
	// IdleMinutes stops the tools sidecar (releasing its models) after this
	// many idle minutes. 0 = default (10).
	IdleMinutes int `json:"idleMinutes,omitempty"`
	// Device forces the tools' device (auto | cpu | cuda | directml | rocm | mps).
	Device string `json:"device,omitempty"`
}

// LoraEntry is one LoRA file in the user's library.
type LoraEntry struct {
	Path string `json:"path"`
	Name string `json:"name"`
	// Family is the model family the file was trained for ("sdxl", "sd15",
	// "flux", …), read from its safetensors header; "" when unrecognized.
	Family    string `json:"family,omitempty"`
	SizeBytes int64  `json:"sizeBytes"`
	// TriggerWords are the prompt words the file says it was trained with.
	TriggerWords []string `json:"triggerWords,omitempty"`
	// TextEncoderTrained false = UNet-only LoRA: trigger words are optional.
	TextEncoderTrained bool `json:"textEncoderTrained,omitempty"`

	// Set for LoRAs downloaded from the imference catalog (DownloadCatalogLora).
	// CatalogCode is the lora_code; the file lives in the app's managed LoRA
	// folder and is deleted with the entry (Managed). Local imports leave these
	// empty and are referenced in place.
	CatalogCode string `json:"catalogCode,omitempty"`
	Managed     bool   `json:"managed,omitempty"`
	Image       string `json:"image,omitempty"`
	// CompatibleFamilyCodes are the catalog's model families (sdxl / pony /
	// illustrious …): finer than Family (the architecture). Empty = unknown.
	CompatibleFamilyCodes []string `json:"compatibleFamilyCodes,omitempty"`
	// Catalog pre-config: the weight a generation starts at and its bounds.
	WeightDefault *float64 `json:"weightDefault,omitempty"`
	WeightMin     *float64 `json:"weightMin,omitempty"`
	WeightMax     *float64 `json:"weightMax,omitempty"`
}

// CatalogLora is one curated LoRA from the imference catalog (GET /api/loras).
type CatalogLora struct {
	Code                  string   `json:"code"`
	Name                  string   `json:"name"`
	ShortDescription      string   `json:"shortDescription,omitempty"`
	MediumDescription     string   `json:"mediumDescription,omitempty"`
	Image                 string   `json:"image,omitempty"`
	Category              string   `json:"category,omitempty"`
	Engine                string   `json:"engine"`
	FamilyCode            string   `json:"familyCode"`
	FamilyName            string   `json:"familyName,omitempty"`
	CompatibleFamilyCodes []string `json:"compatibleFamilyCodes"`
	URL                   string   `json:"url"`
	Filename              string   `json:"filename,omitempty"`
	SHA256                string   `json:"sha256,omitempty"`
	SizeBytes             int64    `json:"sizeBytes,omitempty"`
	TriggerWords          []string `json:"triggerWords"`
	TextEncoderTrained    *bool    `json:"textEncoderTrained,omitempty"`
	WeightDefault         float64  `json:"weightDefault"`
	WeightMin             float64  `json:"weightMin"`
	WeightMax             float64  `json:"weightMax"`
	CreatorName           string   `json:"creatorName,omitempty"`
	CreatorURL            string   `json:"creatorUrl,omitempty"`
	Licence               string   `json:"licence,omitempty"`
}

// LoraProgress is emitted on "lora:progress" while a catalog LoRA downloads.
// Done=true ends it; Error is set on failure.
type LoraProgress struct {
	Code    string `json:"code"`
	Percent int    `json:"percent"`
	Done    bool   `json:"done"`
	Error   string `json:"error,omitempty"`
}

// LoraRef is one LoRA applied to a generation.
type LoraRef struct {
	Path   string  `json:"path"`
	Name   string  `json:"name,omitempty"`
	Weight float64 `json:"weight"`
}

// CachedModel is one downloaded checkpoint, as shown in Settings → Storage.
// Key is its filename in the managed models dir — the handle for deletion.
type CachedModel struct {
	Key        string `json:"key"`
	ModelCode  string `json:"modelCode,omitempty"`
	ModelName  string `json:"modelName,omitempty"`
	Bytes      int64  `json:"bytes"`
	LastUsedAt string `json:"lastUsedAt"`
	// Active marks the model the engine currently has loaded — it can't be
	// deleted (the file is mmap'd) and is never evicted.
	Active bool `json:"active"`
	// Orphan marks a file whose provenance is unknown (a leftover from an older
	// build, or indexed while the catalog was unreachable). Evicted first.
	Orphan bool `json:"orphan"`
}

// StorageInfo is the cheap storage readout: everything here comes from the
// cache index plus one syscall, so it's safe to fetch on dialog open.
type StorageInfo struct {
	QuotaBytes   int64  `json:"quotaBytes"`
	MinFreeBytes int64  `json:"minFreeBytes"`
	UsedBytes    int64  `json:"usedBytes"`
	FreeBytes    int64  `json:"freeBytes"`
	ModelsDir    string `json:"modelsDir"`
	BaseCacheDir string `json:"baseCacheDir"`
	EngineDir    string `json:"engineDir"`
}

// FolderSizes is the expensive part of the storage readout — each figure is a
// full directory walk (the engine venv holds tens of thousands of files), so
// it's a separate call the UI resolves after painting.
type FolderSizes struct {
	ModelsBytes    int64 `json:"modelsBytes"`
	BaseCacheBytes int64 `json:"baseCacheBytes"`
	EngineBytes    int64 `json:"engineBytes"`
}

// UpdateInfo is the result of App.CheckForUpdate: the app's own version vs the
// latest GitHub release. URL is the release page to open in the browser —
// there is no in-app download (the app isn't code-signed yet).
type UpdateInfo struct {
	CurrentVersion  string `json:"currentVersion"`          // "dev" or "X.X.X"
	LatestVersion   string `json:"latestVersion,omitempty"` // "X.X.X" (tag without v)
	URL             string `json:"url,omitempty"`           // release page html_url
	UpdateAvailable bool   `json:"updateAvailable"`
}

// EngineRuntimeSettings holds host-tuning for the engine. All seven image
// backends (SDXL, SD 1.5, Z-Image, FLUX, Chroma, Qwen-Image, Anima) share the
// engine's single IMAGE_* env contract and only one loads per sidecar, so they
// share ONE Image block rather than a block each. WAN video has its own WAN_*
// contract. (Pre-unification builds stored separate `sdxl`/`zimage` blocks;
// settings.reload() migrates the old `sdxl` block into `image`.)
type EngineRuntimeSettings struct {
	Image ImageRuntimeSettings `json:"image"`
	Wan   WanRuntimeSettings   `json:"wan"`
}

// ImageRuntimeSettings tunes the active image backend (shared IMAGE_* env
// contract). UseTinyVAE only affects SDXL / SD 1.5; the engine ignores it for
// Z-Image / FLUX / Chroma / Qwen-Image / Anima.
type ImageRuntimeSettings struct {
	// Device: "" / "auto" | cuda | cuda:N | mps | cpu. "cuda" covers BOTH
	// NVIDIA and AMD GPUs — torch's ROCm build presents the AMD GPU under the
	// cuda device string, so there is no separate "rocm" value.
	Device     string `json:"device,omitempty"`
	UseTinyVAE bool   `json:"useTinyVae,omitempty"` // SDXL/SD1.5 TAESD — ~10× faster VAE decode
	// EnableCPUOffload is tri-state: nil = Auto (the desktop enables offload on
	// NVIDIA/AMD cards below autoOffloadVRAMThresholdGiB — see resolveCPUOffload
	// — so a small-VRAM GPU doesn't oversubscribe VRAM and crawl via WDDM
	// shared-memory spill), *true = force on, *false = force off. On a card the
	// full pipe fits on, Auto leaves it off (full residency is fastest).
	EnableCPUOffload *bool `json:"enableCpuOffload,omitempty"`
	// OffloadMode picks the offload MECHANISM when offload is enabled
	// (engine env IMAGE_OFFLOAD_MODE): "" or "auto" = backend+VRAM-aware pick
	// (heavy DiTs whose compute module can't fit the card get "group" —
	// block-streamed, ~5-6 GB peak VRAM; everything else gets "model"),
	// "model" / "group" force it. Ignored while offload is off.
	OffloadMode  string `json:"offloadMode,omitempty"`
	MaxGPUModels string `json:"maxGpuModels,omitempty"` // "" / "auto" / int
	MaxCPUModels string `json:"maxCpuModels,omitempty"` // "" / "auto" / int
}

// WanRuntimeSettings tunes the WAN video backend (WAN_* env contract). Applies
// once the video backend is enabled; ignored by the image backends. The two
// bool knobs are pointers because the engine defaults them to true — nil means
// "leave at engine default", *false means the user explicitly disabled it.
type WanRuntimeSettings struct {
	Device           string `json:"device,omitempty"`
	MemoryProfile    string `json:"memoryProfile,omitempty"`    // "" / "auto" | gguf_q8 | gguf_q6 | gguf_q5 | gguf_q4
	TextEncoderQuant string `json:"textEncoderQuant,omitempty"` // "" / int8 | none
	VAETiling        *bool  `json:"vaeTiling,omitempty"`        // engine default true
	EnableOffload    *bool  `json:"enableOffload,omitempty"`    // engine default true
	MaxResident      string `json:"maxResident,omitempty"`      // "" / int
}

// ModelInfo is one entry from imference.com/api/models, trimmed to the fields
// the desktop app uses. Doubles as the JSON contract for the frontend model
// picker. Only models with a non-empty ModelURL can run locally — the rest are
// cloud-only / proprietary (Flux, GPT-Image, Veo, Wan video, …).
type ModelInfo struct {
	ModelCode         string `json:"modelCode"`
	Name              string `json:"name"`
	ShortDescription  string `json:"shortDescription"`
	MediumDescription string `json:"mediumDescription"`
	Image             string `json:"image"`    // thumbnail URL
	ModelURL          string `json:"modelUrl"` // downloadable .safetensors ("" = cloud-only)
	// LocalPath is the absolute path of a user-supplied checkpoint (custom
	// model added via UseCustomModel). Non-empty = custom: no catalog entry,
	// no download — the sidecar loads this file directly.
	LocalPath      string `json:"localPath,omitempty"`
	PromptPre      string `json:"promptPre"`
	PromptNegative string `json:"promptNegative"`
	// Steps / cfg / clip-skip bounds, straight from the catalog. A nil Default
	// is the catalog saying the model has no such knob — the form then offers no
	// control for it, rather than a slider that moves nothing (gpt-image-1
	// publishes neither steps nor cfg; minimax-h3 no cfg). Same contract as the
	// Duration trio below.
	StepsDefault     *int     `json:"stepsDefault,omitempty"`
	StepsMin         *int     `json:"stepsMin,omitempty"`
	StepsMax         *int     `json:"stepsMax,omitempty"`
	CfgDefault       *float64 `json:"cfgDefault,omitempty"`
	CfgMin           *float64 `json:"cfgMin,omitempty"`
	CfgMax           *float64 `json:"cfgMax,omitempty"`
	SkipDefault      *int     `json:"skipDefault,omitempty"` // clip-skip
	SchedulerDefault string   `json:"schedulerDefault"`
	FormatCode       string   `json:"formatCode"`
	// BackendType is the internal engine backend, normalized from the catalog's
	// im_engine field, one of the image backends (sdxl, sd15, zimage, flux,
	// chroma, qwenimage, anima) or "wan". (im_engine "external" and null
	// are filtered out upstream in cloud.ListModels — not locally runnable.)
	BackendType string `json:"backendType,omitempty"`
	// BaseModel is the HF repo id of the shared base-components a backend needs
	// (Z-Image finetunes, e.g. "Tongyi-MAI/Z-Image-Turbo"). Empty for
	// self-contained SDXL single-file checkpoints. Resolved offline via the CDN.
	BaseModel string `json:"baseModel,omitempty"`
	// ShiftDefault is the Z-Image flow-matching shift (3.0≈480p, 5.0≈720p),
	// passed as backend_options={"shift": …}. Ignored by SDXL. 0 → engine default.
	ShiftDefault float64 `json:"shiftDefault,omitempty"`
	// Cost is the cloud run cost in credits (1 credit = $0.001). Local runs are
	// free. CanLocal/CanCloud declare where the model may run.
	Cost     int  `json:"cost"`
	CanLocal bool `json:"canLocal"`
	CanCloud bool `json:"canCloud"`
	// RefImages is how many reference images the model takes, resolved from the
	// catalog's accepts_image_input + image_input_max: 0 = none, 1 = a single
	// source image (img2img), 2 = first + last frame (video interpolation).
	// Reference images are always OPTIONAL — a model that accepts them still
	// runs from the prompt alone.
	//
	// Resolved in cloud.refImageSlots: a catalog row that omits the capability
	// falls back to 1 for locally-runnable models, preserving the img2img
	// affordance every local model had before the columns existed.
	RefImages int `json:"refImages"`
	// CloudImg2Img: the cloud runs the generation tools (vary, outpaint) with
	// this model, i.e. its endpoint takes a source image (catalog
	// accepts_image_input) and runs on an imference engine. Krea 2 and the
	// external models (gpt-image) do not: the API refuses those runs.
	CloudImg2Img bool `json:"cloudImg2Img,omitempty"`
	// External: the model runs at a third-party provider (catalog im_engine
	// "external", e.g. OpenAI gpt-image): prompts and images leave imference.
	External bool `json:"external,omitempty"`
	// HasAudio marks a video model whose output carries an audio track
	// (catalog has_audio). Carried through for the UI to surface; nothing in the
	// generation path depends on it.
	HasAudio bool `json:"hasAudio,omitempty"`
	// ModelType is what the model produces: "image" or "video". Resolved on the
	// Go side (catalog model_type, else the engine) so the UI never guesses.
	ModelType string `json:"modelType,omitempty"`
	// Duration controls (seconds) for video models that let the caller pick a
	// clip length. A nil Default means the model has no such control — the
	// composer then offers nothing, rather than a slider that changes nothing.
	DurationDefault *float64 `json:"durationDefault,omitempty"`
	DurationMin     *float64 `json:"durationMin,omitempty"`
	DurationMax     *float64 `json:"durationMax,omitempty"`
	// Formats are the model's supported resolutions/ratios (im_format). Empty
	// when the catalog has none — the UI then falls back to generic formats.
	Formats []FormatOption `json:"formats,omitempty"`
	// Catalog organization (im_model family/group) for sorting/grouping the list.
	Order      int    `json:"order,omitempty"`
	FamilyCode string `json:"familyCode,omitempty"`
	FamilyName string `json:"familyName,omitempty"`
	// FamilyOrder is the catalog's display rank for the family. The picker uses
	// it to order the groups it builds from families — cloud-only models with no
	// local backend to group by.
	FamilyOrder int    `json:"familyOrder,omitempty"`
	GroupCode   string `json:"groupCode,omitempty"`
}

// FormatOption is one supported resolution/ratio for a model (from im_format).
type FormatOption struct {
	FormatCode string `json:"formatCode"`
	Name       string `json:"name,omitempty"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	Ratio      string `json:"ratio,omitempty"`
	IsDefault  bool   `json:"isDefault"`
	// CreditMultiplier scales the model's per-run price for this format (1 = SD,
	// 2 = HD). nil = no surcharge. The composer shows the resulting price, so it
	// applies the same formula the server bills with.
	CreditMultiplier *float64 `json:"creditMultiplier,omitempty"`
}

// WalletInfo is what the renderer sees when it asks about the wallet
// status. The private key is never exposed through this struct.
type WalletInfo struct {
	Configured  bool   `json:"configured"`  // true if a key exists in the keychain
	Address     string `json:"address"`     // checksummed hex (0x…) or ""
	BalanceUSDC string `json:"balanceUSDC"` // human string ("1.234"), atomic / 10^6
	Network     string `json:"network"`     // always "base-mainnet" in this POC
	Error       string `json:"error,omitempty"`
}

// CreditInfo is the renderer's view of the cloud account's remaining credits,
// fetched with the Bearer API key (the "API key (credit)" payment mode). Mirrors
// the balance readout the imference web app shows. Configured is false when no
// key is set, so the Settings UI can prompt for a key instead of showing an error.
type CreditInfo struct {
	Configured bool    `json:"configured"`      // true when an API key was available to query
	Credits    float64 `json:"credits"`         // remaining credit balance
	Error      string  `json:"error,omitempty"` // populated on a failed lookup (bad key, network)
}

// CardCheckout is an in-app card purchase of one credit pack (Stripe Embedded
// Checkout): the frontend mounts Stripe's form with ClientSecret and
// PublishableKey. APIKey is the key the credits land on — a new one when the
// buyer had none — adopted by the app once the payment is done.
type CardCheckout struct {
	ClientSecret   string `json:"clientSecret"`
	PublishableKey string `json:"publishableKey"`
	APIKey         string `json:"apiKey"`
}

// CryptoCoin is a coin a pack can be paid with (NOWPayments, enabled on the
// imference.com account).
type CryptoCoin struct {
	Code   string  `json:"code"`
	Name   string  `json:"name"`
	MinUSD float64 `json:"minUsd"`
}

// CryptoPayment is a pack to pay in crypto: send PayAmount of PayCurrency to
// PayAddress (with PayinExtraID as memo/tag when set) before ExpiresAt. APIKey
// is the key the credits land on (a new one for a buyer without one).
type CryptoPayment struct {
	OrderID      string `json:"orderId"`
	APIKey       string `json:"apiKey"`
	PayAddress   string `json:"payAddress"`
	PayAmount    string `json:"payAmount"`
	PayCurrency  string `json:"payCurrency"`
	CoinName     string `json:"coinName"`
	Network      string `json:"network"`
	PayinExtraID string `json:"payinExtraId"`
	ExpiresAt    string `json:"expiresAt"`
	Credits      int64  `json:"credits"`
}

// CryptoStatus is a crypto payment's state: waiting, confirming, confirmed,
// sending, partially_paid, finished, expired, failed or refunded. Credited is
// what reached the key so far.
type CryptoStatus struct {
	Status   string `json:"status"`
	Credits  int64  `json:"credits"`
	Credited int64  `json:"credited"`
}

// GenerationRequest is the unified frontend → Go payload for both modes.
// Mirrors imference-desktop/src/renderer/src/lib/types.ts GenerationParams.
type GenerationRequest struct {
	Prompt         string  `json:"prompt"`
	NegativePrompt string  `json:"negativePrompt,omitempty"`
	Width          int     `json:"width"`
	Height         int     `json:"height"`
	NumSteps       int     `json:"numSteps"`
	GuidanceScale  float64 `json:"guidanceScale"`
	// Seed is a pointer so the JSON can carry null (= random) vs 0 (= explicit zero).
	Seed *int `json:"seed,omitempty"`
	// Scheduler and ClipSkip are usually injected server-side from the selected
	// LocalModel's config (App.GenerateLocal) rather than set by the renderer,
	// but the fields exist so a caller can override. Empty/nil → engine default.
	Scheduler string `json:"scheduler,omitempty"`
	ClipSkip  *int   `json:"clipSkip,omitempty"`
	// RefImages are the model's reference images, in slot order — slot 0 is the
	// img2img source (or a video's first frame), slot 1 a video's last frame.
	// Always optional: a model that accepts them still runs prompt-only. How
	// many slots a model offers comes from ModelInfo.RefImages.
	//
	// SourceImage below stays the wire field for slot 0 so the engine contract
	// (and every shipped sidecar) is untouched; normalizeRefImages keeps the two
	// in sync, whichever one the caller filled.
	RefImages []string `json:"refImages,omitempty"`
	// SourceImage enables img2img: a base64 source the engine denoises from
	// instead of pure noise. May be a data-URL ("data:image/png;base64,…") or
	// raw base64 — the sidecar client strips any data-URL prefix. Empty = text2img.
	SourceImage string `json:"sourceImage,omitempty"`
	// Strength is the img2img denoising strength (0 = keep source, 1 = ignore it).
	// FormatCode is the format the user selected; the cloud price depends on it.
	FormatCode string `json:"formatCode,omitempty"`
	// DurationS is the requested clip length in seconds — cloud video models
	// that publish duration bounds. Ignored by the local sidecar, whose
	// generate() takes no such kwarg.
	DurationS float64 `json:"durationS,omitempty"`
	// Only meaningful with SourceImage set. 0/unset → engine default (0.75). In
	// img2img the output size is derived from the source image (Width/Height ignored).
	Strength float64 `json:"strength,omitempty"`
	// Loras are stacked on the local model (local mode, SDXL only for now —
	// see loras.BackendSupports). Paths must be entries of Settings.Loras.
	Loras []LoraRef `json:"loras,omitempty"`
	// CloudLoras are catalog LoRAs (by code) for a cloud generation; imference
	// resolves and validates them against its im_lora catalog.
	CloudLoras []CloudLoraRef `json:"cloudLoras,omitempty"`
}

// CloudLoraRef is one catalog LoRA applied to a cloud generation.
type CloudLoraRef struct {
	Code   string  `json:"code"`
	Weight float64 `json:"weight"`
}

// SavedImage is one previously-generated image found on disk in the output
// folder. The renderer fetches its bytes lazily via GetSavedImage(name) (base64
// over the Wails bridge). Basic fields are parsed from the filename
// "<YYYYMMDD-HHMMSS>_<source>_<seed>.<ext>"; Meta comes from the "<name>.json"
// sidecar when present.
type SavedImage struct {
	Name string `json:"name"` // file name (key for GetSavedImage / DeleteSavedImage)
	// Kind is the media kind by extension: "image" | "video". Drives <img> vs
	// <video> rendering in the gallery/lightbox.
	Kind      string `json:"kind"`
	Source    string `json:"source"`    // "local" | "cloud" | …
	Seed      int    `json:"seed"`      // 0 when unparseable
	SavedPath string `json:"savedPath"` // absolute path on disk
	// Width/Height let the renderer reserve the right aspect box before the bytes
	// load (masonry with any format). 0 when the header couldn't be read.
	Width  int `json:"width"`
	Height int `json:"height"`
	// Meta is the generation metadata from the sidecar JSON. Nil for images saved
	// before this feature (or hand-added files).
	Meta *GenerationMeta `json:"meta,omitempty"`
}

// GenerationMeta captures how an image was produced. Written verbatim to a
// "<image>.json" sidecar at save time, and read back to drive the gallery's
// detail view and filters. Format-agnostic — reused as-is for future video.
// PendingCloudJob is one in-flight cloud generation persisted to disk so it
// survives an app close / crash / poll timeout. Recorded at enqueue (once the
// server returns a request_id), removed on completion. On next launch the app
// resumes polling each one — the request_id + result live server-side forever,
// so a paid-for generation is never lost. Rail is "credits" | "x402".
type PendingCloudJob struct {
	JobID     string          `json:"jobId"`
	RequestID string          `json:"requestId"`
	Kind      string          `json:"kind"` // image | video
	Rail      string          `json:"rail"`
	Prompt    string          `json:"prompt"`
	Meta      *GenerationMeta `json:"meta,omitempty"`
	CreatedAt string          `json:"createdAt"`
}

type GenerationMeta struct {
	Prompt         string    `json:"prompt"`
	NegativePrompt string    `json:"negativePrompt,omitempty"`
	Source         string    `json:"source"`              // "local" | "cloud"
	ModelCode      string    `json:"modelCode,omitempty"` // catalog code
	ModelName      string    `json:"modelName,omitempty"` // display name
	Engine         string    `json:"engine,omitempty"`    // e.g. "sdxl" | "flux" | "zimage" | "wan"
	Width          int       `json:"width,omitempty"`
	Height         int       `json:"height,omitempty"`
	FormatCode     string    `json:"formatCode,omitempty"` // "square" | "portrait" | "landscape"
	NumSteps       int       `json:"numSteps,omitempty"`
	GuidanceScale  float64   `json:"guidanceScale,omitempty"`
	Scheduler      string    `json:"scheduler,omitempty"`
	ClipSkip       *int      `json:"clipSkip,omitempty"`
	Seed           int       `json:"seed"`
	Img2Img        bool      `json:"img2img,omitempty"`
	Strength       float64   `json:"strength,omitempty"`
	Loras          []LoraRef `json:"loras,omitempty"`
	CreatedAt      string    `json:"createdAt"` // RFC3339

	// Editing-tool outputs (Source "tool"): which tool made the file, with
	// which params, from which gallery image, and where it ran.
	Tool        string         `json:"tool,omitempty"`
	ToolParams  map[string]any `json:"toolParams,omitempty"`
	SourceImage string         `json:"sourceImage,omitempty"`
	RanOn       string         `json:"ranOn,omitempty"` // "local" | "cloud"
}

// GalleryFilter narrows ListSavedImages. Empty fields mean "no constraint".
type GalleryFilter struct {
	Engine    string `json:"engine"`    // e.g. "sdxl" | "flux" | "zimage" | "wan"
	ModelCode string `json:"modelCode"` // exact catalog code
	Source    string `json:"source"`    // "local" | "cloud"
	Text      string `json:"text"`      // free-text, matched against the prompt (case-insensitive)
}

// Facet is one filterable value with how many saved images carry it.
type Facet struct {
	Value string `json:"value"`
	Label string `json:"label"`
	Count int    `json:"count"`
}

// GalleryFacets are the distinct filterable values across the whole gallery,
// used to build the filter UI.
type GalleryFacets struct {
	Models  []Facet `json:"models"`
	Engines []Facet `json:"engines"`
	Sources []Facet `json:"sources"`
}

// GenerationResult is the unified Go → frontend response. Same shape for
// cloud and local: image always arrives as base64 PNG/WebP so the React
// side just sets `<img src="data:image/png;base64,..."/>` regardless of source.
type GenerationResult struct {
	ImageBase64 string `json:"imageBase64"`
	Seed        int    `json:"seed"`
	Source      string `json:"source"` // "cloud" | "local"
	// SavedPath is the absolute path to the auto-saved copy on disk. Empty
	// string when save failed (the failure is logged but doesn't fail the
	// generation — the in-memory base64 result is still usable).
	SavedPath string `json:"savedPath"`
	// Meta is the generation metadata (same as the sidecar), so the freshly
	// generated image shows the same details in the UI as gallery images.
	Meta *GenerationMeta `json:"meta,omitempty"`
}

// GenerateProgress is broadcast on the "generate:progress" event channel during
// a local generation — one per denoise step, parsed from the engine's stderr
// progress bar. Lets the UI show a real progress bar instead of an opaque
// "Generating…". Cloud generation doesn't emit these (no per-step feedback).
type GenerateProgress struct {
	Step    int `json:"step"`
	Total   int `json:"total"`
	Percent int `json:"percent"`
	// Download is set while the ENGINE fetches model files before the run (a
	// model with engine-managed weights, on its first use): Step / Total are
	// zero and Percent is the file's. Nil once the download is over.
	Download *DownloadProgress `json:"download,omitempty"`
}

// DownloadProgress is one model file the engine is fetching from the CDN.
type DownloadProgress struct {
	File     string `json:"file"`
	DoneMiB  int    `json:"doneMiB"`
	TotalMiB int    `json:"totalMiB"`
}

// SidecarStatus is broadcast via Wails events on the "sidecar:status" channel
// every time the sidecar manager transitions states. The frontend uses the
// `state` discriminator to render the header pill and to enable/disable the
// Run Local button.
type SidecarStatus struct {
	State   string `json:"state"` // idle | starting | ready | error | stopped
	Port    int    `json:"port,omitempty"`
	Device  string `json:"device,omitempty"`
	Message string `json:"message,omitempty"`
}

// PythonInfo is the result of DetectPython: which interpreter we picked, and
// its self-reported version. Used by the frontend's installer panel.
type PythonInfo struct {
	Path    string `json:"path"`
	Version string `json:"version"`
}

// EngineInfo reflects whether the bundled-engine venv exists and looks valid.
// Computed on demand by GetEngineInfo — cheap, fast, can be called every time
// the SettingsDialog opens.
type EngineInfo struct {
	Installed  bool   `json:"installed"`
	VenvDir    string `json:"venvDir"`
	PythonPath string `json:"pythonPath"`
	// EngineVersion is the imference-engine version currently installed in the
	// venv (via importlib.metadata), "" when unknown / not installed.
	EngineVersion string `json:"engineVersion"`
	// PinnedVersion is the version the desktop ships with (parsed from
	// EngineTarball), "" under a dev source override where no version is enforced.
	PinnedVersion string `json:"pinnedVersion"`
	// Outdated is true when both versions are known and differ — the startup
	// check force-reinstalls the pinned engine in that case. Always false for a
	// Dev (editable) install, which is pinned to its working tree, not a release.
	Outdated bool `json:"outdated"`
	// Dev is true when the engine is an editable (`pip install -e`) checkout —
	// a local dev source, not an official release. Detected from PEP 610
	// direct_url.json in the venv.
	Dev bool `json:"dev"`
	// DevPath is the editable checkout's source directory when Dev is true ("" otherwise).
	DevPath string `json:"devPath"`
}

// InstallProgress is emitted on the "install:progress" event channel during
// InstallEngine. The frontend renders a phase label + percent bar from this,
// and the final entry (Done=true or Error!="") lets it re-enable the button.
type InstallProgress struct {
	Phase string `json:"phase"` // detect | venv | torch | sidecar-deps | engine | done | error
	// Message is a short human-readable string for the UI ("Downloading torch
	// (~3 GB)…"). For verbose pip lines, callers should publish to logbus
	// directly — those flow into the LogPanel and don't bloat this event.
	//
	// English only. Anything the user reads must ALSO set MessageKey; Message
	// then serves as the log line and the fallback when a key is missing.
	Message string `json:"message"`
	// MessageKey is the i18n key the renderer translates, with MessageArgs as
	// interpolation values. Go can't translate (the chosen language lives in the
	// renderer's localStorage), so user-facing progress text is emitted as a key
	// plus already-formatted values — byte sizes stay "6.5 GB" in every locale.
	MessageKey  string            `json:"messageKey,omitempty"`
	MessageArgs map[string]string `json:"messageArgs,omitempty"`
	// PercentEstimate is 0–100, monotone within each long-running phase. Zero
	// during indeterminate phases (detect, venv create) so the UI shows a
	// barber-pole instead of a fake percent.
	PercentEstimate int    `json:"percentEstimate"`
	Done            bool   `json:"done"`
	Error           string `json:"error,omitempty"`
}

// CloudHistoryOutput is one file a past cloud call produced (GET /history).
// URL is "" once the output has expired: the file may be gone.
type CloudHistoryOutput struct {
	Name   string `json:"name,omitempty"`
	Kind   string `json:"kind"`
	Format string `json:"format,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	Text   string `json:"text,omitempty"`
	URL    string `json:"url,omitempty"`
}

// CloudHistoryItem is one past cloud call. The server keeps the call and its
// results only: never the prompt or the settings.
type CloudHistoryItem struct {
	RequestID      string               `json:"request_id"`
	CreatedAt      string               `json:"created_at"`
	Rail           string               `json:"rail"` // "credits" | "x402"
	Kind           string               `json:"kind"` // "image" | "video" | "tool"
	ToolID         string               `json:"tool_id,omitempty"`
	Status         string               `json:"status"` // "pending" | "done" | "failed"
	Error          string               `json:"error,omitempty"`
	ErrorCode      string               `json:"error_code,omitempty"`
	CreditsCharged int                  `json:"credits_charged"`
	Outputs        []CloudHistoryOutput `json:"outputs"`
	AvailableUntil *string              `json:"available_until"`
	Expired        bool                 `json:"expired"`
}

// CloudHistoryPage is one page of the call history, for one rail.
type CloudHistoryPage struct {
	Data           []CloudHistoryItem `json:"data"`
	NextCursor     string             `json:"next_cursor,omitempty"`
	RetentionHours int                `json:"retention_hours"`
	// Rail is whose calls these are; Rails lists the ones this user can read
	// (an API key: "credits", a wallet: "x402").
	Rail  string   `json:"rail"`
	Rails []string `json:"rails"`
}
