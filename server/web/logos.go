package web

import (
	"context"
	"html"
	"io"
	"regexp"

	"github.com/a-h/templ"

	openaidriver "github.com/jdpedrie/psmith/server/providers/openai"
)

// providerLogoSlug is the mark a configured provider wears: the one lookup
// every page that draws a provider goes through. "" means there is none and
// the page keeps the provider's letter. The apps hold the same rules in
// PsmithProviderMark (PsmithKit) and ProviderLogo.slug (PsmithUI).
func providerLogoSlug(driverType string, cfg providerConfig) string {
	switch driverType {
	case "anthropic", "claude-code-subprocess":
		return "anthropic"
	case "google":
		return "google"
	case "codex-app-server":
		return "openai"
	case "openai-compatible":
		p := openaidriver.PresetByID(openaidriver.PresetID(cfg.PresetID))
		if p.ID == openaidriver.PresetCustom {
			p = openaidriver.PresetByID(openaidriver.InferPreset(cfg.Catalog, cfg.BaseURL))
		}
		return p.LogoSlug
	}
	return ""
}

var logoSlugRE = regexp.MustCompile(`^[a-z0-9-]+$`)

func logoSVG(slug string) ([]byte, bool) {
	if !logoSlugRE.MatchString(slug) {
		return nil, false
	}
	b, err := assetsFS.ReadFile("assets/logos/" + slug + ".svg")
	return b, err == nil
}

func hasLogo(slug string) bool {
	_, ok := logoSVG(slug)
	return ok
}

// provMark draws a provider's tile: its mark when slug has one, else the
// fallback letter. The SVG goes inline so a monochrome mark takes the
// tile's text color in both themes.
func provMark(class, slug, fallback string) templ.Component {
	return templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		if svg, ok := logoSVG(slug); ok {
			_, err := io.WriteString(w, `<span class="`+html.EscapeString(class)+` has-logo" aria-hidden="true">`+string(svg)+`</span>`)
			return err
		}
		_, err := io.WriteString(w, `<span class="`+html.EscapeString(class)+`" aria-hidden="true">`+html.EscapeString(fallback)+`</span>`)
		return err
	})
}
