package cloud

import "testing"

// MOSS-Image is ONE backend, like Z-Image: the 50-step model is engine-managed
// ("auto") and a few-step merge is a row with its own file and recipe.
func TestMossImageBackend(t *testing.T) {
	for _, in := range []string{"moss-image", "mossimage", " MOSS_Image "} {
		if got := normalizeEngine(in); got != "moss-image" {
			t.Errorf("normalizeEngine(%q) = %q", in, got)
		}
	}
	if got := normalizeEngine("moss-image-turbo"); got != "" {
		t.Errorf("there is no turbo backend, got %q", got)
	}
	const b = "moss-image"
	if !IsImageBackend(b) {
		t.Fatal("moss-image is not a loadable image backend")
	}
	if SupportsRefImages(b) || IsEditBackend(b) {
		t.Error("moss-image is text-to-image only")
	}
	if IsSingleFileBackend(b) {
		t.Error("moss-image is not offered in the custom checkpoint flow yet")
	}

	full := toModelInfo(apiModel{ModelType: "image", ImEngine: "moss-image", ModelURL: "auto"}, true)
	if full.BackendType != b || !IsEngineManaged(&full) {
		t.Fatalf("50-step row: backend %q, engine-managed %v", full.BackendType, IsEngineManaged(&full))
	}
	fast := toModelInfo(apiModel{ModelType: "image", ImEngine: "moss-image",
		ModelURL: "https://cdn.example/image/x/moss_image_sft_8stepdmd_int8_convrot.safetensors"}, true)
	if fast.BackendType != b || IsEngineManaged(&fast) {
		t.Fatalf("8-step row: backend %q, engine-managed %v", fast.BackendType, IsEngineManaged(&fast))
	}
	// A transformer-only file needs the shared base; the catalog may leave it out.
	if fast.BaseModel != "OpenMOSS-Team/MOSS-Image-SFT" {
		t.Errorf("8-step row base model = %q", fast.BaseModel)
	}
}
