package providerkit

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/providerauth"
	"github.com/jdpedrie/psmith/server/providerauth/authtest"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/store"
)

// memQueries is one provider row that can be read and rewritten, as the
// refresh path does.
type memQueries struct {
	mu      sync.Mutex
	row     store.UserModelProvider
	updates int
	failing bool
}

func (m *memQueries) GetUserModelProvider(context.Context, uuid.UUID) (store.UserModelProvider, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.row, nil
}

func (m *memQueries) UpdateUserModelProviderEncryptedConfig(_ context.Context, arg store.UpdateUserModelProviderEncryptedConfigParams) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failing {
		return errors.New("database is down")
	}
	m.row.ConfigEncrypted = arg.ConfigEncrypted
	m.row.Config = nil
	m.updates++
	return nil
}

// keyRecorder registers a driver type that records the api_key each build
// was given: the token a request would be sent with.
func keyRecorder(t *testing.T) (typeName string, keys func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	typeName = "signed-in-" + uuid.NewString()[:8]
	providers.Register(typeName, func(_ providers.Deps, cfg json.RawMessage) (providers.Provider, error) {
		var c struct {
			APIKey string `json:"api_key"`
		}
		json.Unmarshal(cfg, &c)
		mu.Lock()
		seen = append(seen, c.APIKey)
		mu.Unlock()
		return statelessDriver{}, nil
	})
	return typeName, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// signedIn returns an opener over one ChatGPT-signed-in provider row.
func signedIn(t *testing.T) (Opener, *memQueries, *authtest.Fake, providerauth.Result, func() []string) {
	t.Helper()
	fake := authtest.New(t)
	m := fake.Manager()
	f, authorize, err := m.Start(providerauth.StartParams{
		Kind: providerauth.KindChatGPT, HostID: "urn:uuid:" + uuid.NewString(),
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.Complete(context.Background(), f, fake.Approve(t, authorize))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := providerauth.WriteResult([]byte(`{}`), res.APIKey, res.OAuth)
	if err != nil {
		t.Fatal(err)
	}
	typeName, keys := keyRecorder(t)
	id, _ := uuid.NewV7()
	q := &memQueries{row: store.UserModelProvider{ID: id, UserID: uuid.New(), Type: typeName, ConfigEncrypted: cfg}}
	return Opener{Queries: q, Cipher: crypto.Nop{}, Auth: m}, q, fake, res, keys
}

func nearExpiry(o Opener) {
	now := time.Now().Add(58 * time.Minute)
	o.Auth.Now = func() time.Time { return now }
}

func TestBuild_AFreshTokenIsUsedAsIs(t *testing.T) {
	o, q, fake, res, keys := signedIn(t)
	if _, err := o.Build(context.Background(), q.row); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if fake.RefreshCalls != 0 || q.updates != 0 {
		t.Errorf("refreshed a token with an hour left: %d calls, %d writes", fake.RefreshCalls, q.updates)
	}
	if got := keys(); len(got) != 1 || got[0] != res.APIKey {
		t.Errorf("built with %v, want the stored token", got)
	}
}

func TestBuild_ATokenNearExpiryIsRefreshedAndStored(t *testing.T) {
	o, q, fake, res, keys := signedIn(t)
	nearExpiry(o)
	stale := q.row
	if _, err := o.Build(context.Background(), stale); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if fake.RefreshCalls != 1 || q.updates != 1 {
		t.Fatalf("refresh calls = %d, writes = %d; want one each", fake.RefreshCalls, q.updates)
	}
	got := keys()
	if len(got) != 1 || got[0] == res.APIKey || got[0] == "" {
		t.Errorf("built with %v, want the refreshed token", got)
	}
	stored, _ := providerauth.ReadOAuth(q.row.ConfigEncrypted)
	if stored.RefreshToken == res.OAuth.RefreshToken {
		t.Error("the rotated refresh token was not stored; the next refresh would fail")
	}
	if !strings.Contains(string(q.row.ConfigEncrypted), got[0]) {
		t.Error("the new access token was not stored")
	}
}

// Refresh tokens rotate. Without the lock and the re-read, each of these
// would spend the same token and all but one would be told it was reused.
func TestBuild_ConcurrentRequestsRefreshOnce(t *testing.T) {
	o, q, fake, _, keys := signedIn(t)
	nearExpiry(o)
	stale := q.row
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := o.Build(context.Background(), stale)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("Build: %v", err)
		}
	}
	fake.Locked(func() {
		if fake.RefreshCalls != 1 {
			t.Errorf("refresh calls = %d, want 1", fake.RefreshCalls)
		}
	})
	got := keys()
	for _, k := range got {
		if k != got[0] {
			t.Fatalf("requests were built with different tokens: %v", got)
		}
	}
}

func TestBuild_ADeadSignInIsStoredAsNeedingSignIn(t *testing.T) {
	o, q, fake, _, keys := signedIn(t)
	nearExpiry(o)
	fake.RefreshError = "invalid_grant"
	if _, err := o.Build(context.Background(), q.row); !errors.Is(err, providerauth.ErrSignInRequired) {
		t.Fatalf("err = %v, want ErrSignInRequired", err)
	}
	stored, _ := providerauth.ReadOAuth(q.row.ConfigEncrypted)
	if !stored.NeedsSignIn || stored.RefreshToken != "" {
		t.Errorf("stored = %+v", stored)
	}
	if len(keys()) != 0 {
		t.Error("a driver was built for a provider that can't authenticate")
	}
	// The next request fails without asking the provider again.
	if _, err := o.Build(context.Background(), q.row); !errors.Is(err, providerauth.ErrSignInRequired) {
		t.Fatalf("second err = %v", err)
	}
	if fake.RefreshCalls != 1 {
		t.Errorf("refresh calls = %d, want 1: a dead sign-in must not be retried on every send", fake.RefreshCalls)
	}
}

func TestBuild_ATemporaryRefreshFailureLeavesTheSignInAlone(t *testing.T) {
	o, q, fake, res, _ := signedIn(t)
	nearExpiry(o)
	fake.RefreshError = "server_error"
	_, err := o.Build(context.Background(), q.row)
	if err == nil || errors.Is(err, providerauth.ErrSignInRequired) {
		t.Fatalf("err = %v, want a plain failure", err)
	}
	stored, _ := providerauth.ReadOAuth(q.row.ConfigEncrypted)
	if stored.RefreshToken != res.OAuth.RefreshToken || stored.NeedsSignIn || q.updates != 0 {
		t.Errorf("the stored sign-in changed: %+v", stored)
	}
}

// The provider rotated the refresh token and we couldn't write it down.
// Sending anyway would work for an hour and then fail for good.
func TestBuild_FailsWhenTheRefreshedTokensCannotBeStored(t *testing.T) {
	o, q, _, _, keys := signedIn(t)
	nearExpiry(o)
	q.failing = true
	if _, err := o.Build(context.Background(), q.row); err == nil {
		t.Fatal("Build succeeded with tokens it could not store")
	}
	if len(keys()) != 0 {
		t.Error("a driver was built")
	}
}

func TestBuild_AKeyProviderNeverTouchesTheAuthManager(t *testing.T) {
	o, q, fake, _, keys := signedIn(t)
	nearExpiry(o)
	q.row.ConfigEncrypted = []byte(`{"api_key":"sk-pasted"}`)
	if _, err := o.Build(context.Background(), q.row); err != nil {
		t.Fatal(err)
	}
	if fake.RefreshCalls != 0 || q.updates != 0 {
		t.Error("a pasted-key provider was refreshed")
	}
	if got := keys(); len(got) != 1 || got[0] != "sk-pasted" {
		t.Errorf("built with %v", got)
	}
}
