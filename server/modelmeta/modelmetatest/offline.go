// Package modelmetatest gives tests a model catalog that never reaches
// models.dev.
package modelmetatest

import (
	"net/http"
	"time"

	"github.com/jdpedrie/psmith/server/modelmeta"
)

// Offline returns a catalog that starts loaded and empty, so a lookup never
// triggers a fetch. Seed it with LoadSnapshot or MergeSnapshot. An explicit
// Refresh fails fast against a closed local port.
func Offline() *modelmeta.LiveCatalog {
	c := modelmeta.NewLiveCatalog(&modelmeta.Fetcher{
		URL:    "http://127.0.0.1:1/api.json",
		Client: &http.Client{Timeout: 2 * time.Second},
	})
	c.LoadSnapshot(modelmeta.Snapshot{})
	return c
}
