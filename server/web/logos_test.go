package web

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	openaidriver "github.com/jdpedrie/psmith/server/providers/openai"
)

const swiftLogosDir = "../../clients/PsmithSwift/Sources/PsmithUI/Resources/Logos"

// knownLogoSlugs is every slug the server hands a client: the two native
// drivers and each preset's.
func knownLogoSlugs() []string {
	out := []string{"anthropic", "google"}
	for _, p := range openaidriver.AllPresets() {
		out = append(out, p.LogoSlug)
	}
	return out
}

// Every slug has its mark on all three clients: the SVG the Mac app draws,
// the PNG the iOS app draws, and the web client's embedded copy of the SVG.
func TestEveryKnownProviderHasAMarkOnEveryClient(t *testing.T) {
	t.Parallel()
	for _, slug := range knownLogoSlugs() {
		if slug == "" {
			t.Error("a preset has no logo slug")
			continue
		}
		svg, err := os.ReadFile(filepath.Join(swiftLogosDir, slug+".svg"))
		if err != nil {
			t.Errorf("%s: no SVG for the Mac app: %v", slug, err)
			continue
		}
		if _, err := os.Stat(filepath.Join(swiftLogosDir, slug+".png")); err != nil {
			t.Errorf("%s: no PNG for the iOS app (make logos-png): %v", slug, err)
		}
		web, err := assetsFS.ReadFile("assets/logos/" + slug + ".svg")
		if err != nil {
			t.Errorf("%s: no SVG in the web client: %v", slug, err)
			continue
		}
		if !bytes.Equal(web, svg) {
			t.Errorf("%s: the web client's SVG differs from the apps'", slug)
		}
		if !hasLogo(slug) {
			t.Errorf("hasLogo(%q) = false", slug)
		}
	}
	if hasLogo("") || hasLogo("no-such-provider") || hasLogo("../app") {
		t.Error("hasLogo is true for a slug with no mark")
	}
}

func TestProviderLogoSlug(t *testing.T) {
	t.Parallel()
	cases := []struct {
		typ  string
		cfg  providerConfig
		want string
	}{
		{"anthropic", providerConfig{}, "anthropic"},
		{"claude-code-subprocess", providerConfig{}, "anthropic"},
		{"google", providerConfig{}, "google"},
		{"codex-app-server", providerConfig{}, "openai"},
		{"openai-compatible", providerConfig{PresetID: "chatgpt"}, "openai"},
		{"openai-compatible", providerConfig{PresetID: "qwen"}, "qwen-color"},
		{"openai-compatible", providerConfig{BaseURL: "https://api.openai.com/v1"}, "openai"},
		{"openai-compatible", providerConfig{Catalog: "groq", BaseURL: "https://proxy.example.com"}, "groq"},
		{"openai-compatible", providerConfig{PresetID: "from-a-newer-server", BaseURL: "https://api.x.ai/v1"}, "xai"},
		{"openai-compatible", providerConfig{BaseURL: "https://llm.example.com/v1"}, ""},
		{"openai-compatible", providerConfig{}, ""},
		{"something-new", providerConfig{PresetID: "groq"}, ""},
	}
	for _, p := range openaidriver.AllPresets() {
		cases = append(cases, struct {
			typ  string
			cfg  providerConfig
			want string
		}{"openai-compatible", providerConfig{PresetID: string(p.ID)}, p.LogoSlug})
	}
	for _, c := range cases {
		if got := providerLogoSlug(c.typ, c.cfg); got != c.want {
			t.Errorf("providerLogoSlug(%q, %+v) = %q, want %q", c.typ, c.cfg, got, c.want)
		}
	}
}

// The tile keeps its box; the mark takes the letter's place when there is
// one, and the letter stays for a provider with none.
func TestProviderMarkDrawsTheLogoOrTheLetter(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	if err := provMark("mono-av", "anthropic", "A").Render(context.Background(), &b); err != nil {
		t.Fatal(err)
	}
	got := b.String()
	if !strings.Contains(got, `class="mono-av has-logo"`) || !strings.Contains(got, "<svg") || strings.Contains(got, ">A<") {
		t.Errorf("a known provider draws %q", got)
	}
	b.Reset()
	if err := provMark("mono-av", "", "N").Render(context.Background(), &b); err != nil {
		t.Fatal(err)
	}
	if got := b.String(); got != `<span class="mono-av" aria-hidden="true">N</span>` {
		t.Errorf("a provider with no mark draws %q", got)
	}
}

func TestTemplateChoicesCarryTheirLogo(t *testing.T) {
	t.Parallel()
	slug := "openrouter"
	v := tplFrom(&psmithv1.ProviderTemplate{CatalogProviderId: "openrouter", Name: "OpenRouter", DriverType: "openai-compatible", LogoSlug: &slug})
	if v.Logo != "openrouter" {
		t.Errorf("logo = %q", v.Logo)
	}
}

// The providers list, the Add provider tiles and first-run setup all draw
// the mark for a provider that has one.
func TestProviderSurfacesDrawLogos(t *testing.T) {
	t.Parallel()
	e := newSAEnv(t, false)
	e.provider("anthropic", "Mine", `{"api_key":"k"}`)
	e.provider("openai-compatible", "Old OpenAI", `{"api_key":"k","base_url":"https://api.openai.com/v1"}`)
	e.provider("openai-compatible", "Nas", `{"api_key":"k","base_url":"https://llm.example.com/v1"}`)

	list := e.mustOK(e.do("GET", "/settings/providers", nil), "Old OpenAI")
	if n := strings.Count(list, `class="mono-av has-logo"`); n != 2 {
		t.Errorf("the list draws %d logos, want 2 (Anthropic and the preset-less OpenAI)", n)
	}
	if !strings.Contains(list, `<span class="mono-av" aria-hidden="true">N</span>`) {
		t.Error("the custom endpoint lost its letter")
	}

	add := e.mustOK(e.do("GET", "/settings/providers/new", nil), "Groq")
	if n, want := strings.Count(add, `class="mono-av has-logo"`), len(knownLogoSlugs())-1; n != want {
		t.Errorf("Add provider draws %d logos, want %d (every template but Anthropic, which is added)", n, want)
	}
	if !strings.Contains(add, `<span class="mono-av" aria-hidden="true">+</span>`) {
		t.Error("Custom lost its plus")
	}
}
