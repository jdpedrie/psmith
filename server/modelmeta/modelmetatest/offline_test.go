package modelmetatest

import (
	"context"
	"errors"
	"testing"

	"github.com/jdpedrie/psmith/server/modelmeta"
)

func TestOffline_ServesWhatItIsGivenAndNeverFetches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := Offline()

	// A fetch would fail against the closed port, so a nil error here means
	// the lookup was answered from the loaded snapshot.
	got, err := c.ListProviders(ctx)
	if err != nil || len(got) != 0 {
		t.Fatalf("empty catalog: %v, %v", got, err)
	}
	if _, err := c.LookupModel(ctx, "anthropic", "nope"); !errors.Is(err, modelmeta.ErrNotFound) {
		t.Fatalf("lookup on an empty catalog: %v, want ErrNotFound", err)
	}

	c.LoadSnapshot(modelmeta.Snapshot{Providers: []modelmeta.ProviderSnapshot{{
		Provider: modelmeta.Provider{ID: "anthropic", Name: "Anthropic"},
	}}})
	got, err = c.ListProviders(ctx)
	if err != nil || len(got) != 1 || got[0].ID != "anthropic" {
		t.Fatalf("after seeding: %v, %v", got, err)
	}

	if err := c.Refresh(ctx); err == nil {
		t.Error("Refresh reached something; it should fail against the closed port")
	}
}
