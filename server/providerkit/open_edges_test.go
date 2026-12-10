package providerkit

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/providerauth"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/store"
)

var (
	errSealed  = errors.New("cannot decrypt")
	errNoSeal  = errors.New("cannot encrypt")
	errDBDown  = errors.New("database is down")
	poisonBlob = []byte("poison")
)

// pickyCipher passes bytes through, except that it refuses to decrypt
// poisonBlob and, when noEncrypt is set, refuses to encrypt anything.
type pickyCipher struct{ noEncrypt bool }

func (c pickyCipher) Encrypt(p []byte) ([]byte, error) {
	if c.noEncrypt {
		return nil, errNoSeal
	}
	return p, nil
}

func (pickyCipher) Decrypt(c []byte) ([]byte, error) {
	if bytes.Equal(c, poisonBlob) {
		return nil, errSealed
	}
	return c, nil
}

// rereadQueries answers the refresh path's re-read with its own row or error,
// independent of the row the caller was holding.
type rereadQueries struct {
	*memQueries
	reread    *store.UserModelProvider
	rereadErr error
}

func (r rereadQueries) GetUserModelProvider(ctx context.Context, id uuid.UUID) (store.UserModelProvider, error) {
	if r.rereadErr != nil {
		return store.UserModelProvider{}, r.rereadErr
	}
	if r.reread != nil {
		return *r.reread, nil
	}
	return r.memQueries.GetUserModelProvider(ctx, id)
}

func TestConfig_PrefersTheEncryptedColumnAndReportsDecryptFailure(t *testing.T) {
	o := Opener{Cipher: pickyCipher{}}

	got, err := o.Config(store.UserModelProvider{ConfigEncrypted: []byte(`{"api_key":"new"}`), Config: []byte(`{"api_key":"legacy"}`)})
	if err != nil || string(got) != `{"api_key":"new"}` {
		t.Errorf("both columns: %s, %v", got, err)
	}
	got, err = o.Config(store.UserModelProvider{Config: []byte(`{"api_key":"legacy"}`)})
	if err != nil || string(got) != `{"api_key":"legacy"}` {
		t.Errorf("legacy column only: %s, %v", got, err)
	}

	got, err = o.Config(store.UserModelProvider{ConfigEncrypted: poisonBlob, Config: []byte(`{"api_key":"legacy"}`)})
	if !errors.Is(err, errSealed) || !strings.Contains(err.Error(), "decrypt provider config") {
		t.Errorf("err = %v", err)
	}
	if got != nil {
		t.Errorf("config %s returned alongside a decrypt failure", got)
	}
}

// A database failure is not "no such provider": callers answer ErrNotFound
// with a 404, which would hide an outage.
func TestLoad_StoreFailureIsNotNotFound(t *testing.T) {
	o := Opener{Queries: fakeQueries{err: errDBDown}, Cipher: crypto.Nop{}}
	_, err := o.Load(context.Background(), uuid.New(), uuid.New())
	if !errors.Is(err, errDBDown) || errors.Is(err, ErrNotFound) {
		t.Errorf("Load err = %v", err)
	}
	drv, _, err := o.Open(context.Background(), uuid.New(), uuid.New())
	if drv != nil || !errors.Is(err, errDBDown) {
		t.Errorf("Open = %v, %v", drv, err)
	}
	sl, _, err := o.OpenStateless(context.Background(), uuid.New(), uuid.New())
	if sl != nil || !errors.Is(err, errDBDown) {
		t.Errorf("OpenStateless = %v, %v", sl, err)
	}
}

func TestBuild_Failures(t *testing.T) {
	owner := uuid.New()

	t.Run("unregistered driver type", func(t *testing.T) {
		o := Opener{Cipher: crypto.Nop{}}
		drv, err := o.Build(context.Background(), row(t, "no-such-driver-"+uuid.NewString(), owner))
		if drv != nil || err == nil || !strings.Contains(err.Error(), "build driver") {
			t.Errorf("Build = %v, %v", drv, err)
		}
	})
	t.Run("undecryptable config", func(t *testing.T) {
		built := 0
		typeName := register(t, "never-built", func() providers.Provider { built++; return statelessDriver{} })
		r := row(t, typeName, owner)
		r.ConfigEncrypted = poisonBlob
		o := Opener{Queries: fakeQueries{row: r}, Cipher: pickyCipher{}}
		drv, _, err := o.Open(context.Background(), r.ID, owner)
		if drv != nil || !errors.Is(err, errSealed) {
			t.Errorf("Open = %v, %v", drv, err)
		}
		if built != 0 {
			t.Error("a driver was built from a config that could not be read")
		}
	})
}

func TestOpenStateless_ReturnsTheDriverAndItsRow(t *testing.T) {
	owner := uuid.New()
	typeName := register(t, "stateless", func() providers.Provider { return statelessDriver{typeName: "the-driver"} })
	r := row(t, typeName, owner)
	o := Opener{Queries: fakeQueries{row: r}, Cipher: crypto.Nop{}}

	sl, got, err := o.OpenStateless(context.Background(), r.ID, owner)
	if err != nil {
		t.Fatalf("OpenStateless: %v", err)
	}
	if sl == nil || sl.Type() != "the-driver" {
		t.Errorf("driver = %v", sl)
	}
	if got.ID != r.ID || got.UserID != owner {
		t.Errorf("row = %+v", got)
	}
}

// A provider already known to need sign-in fails before any driver is built
// and without asking the auth server again.
func TestBuild_AProviderNeedingSignInIsRefusedWithoutARefresh(t *testing.T) {
	o, q, fake, res, keys := signedIn(t)
	dead := res.OAuth
	dead.NeedsSignIn = true
	dead.RefreshToken = ""
	cfg, err := providerauth.WriteResult([]byte(`{}`), "", dead)
	if err != nil {
		t.Fatal(err)
	}
	q.row.ConfigEncrypted = cfg

	if _, err := o.Build(context.Background(), q.row); !errors.Is(err, providerauth.ErrSignInRequired) {
		t.Fatalf("Build err = %v, want ErrSignInRequired", err)
	}
	if fake.RefreshCalls != 0 || q.updates != 0 || len(keys()) != 0 {
		t.Errorf("refresh calls = %d, writes = %d, builds = %d; want none", fake.RefreshCalls, q.updates, len(keys()))
	}
}

// The row a caller holds can predate another request's refresh. The re-read
// under the lock is what stops the rotated-away token being spent twice.
func TestFreshConfig_UsesTheStoredRowNotTheStaleOneItWasHanded(t *testing.T) {
	o, q, fake, res, _ := signedIn(t)
	nearExpiry(o)
	stale := q.row

	// Another request has refreshed since: the stored row carries a token
	// good for hours.
	later := res.OAuth
	later.RefreshToken = "rotated-by-someone-else"
	later.ExpiresAt = o.Auth.Now().Add(6 * time.Hour)
	cfg, err := providerauth.WriteResult([]byte(`{}`), "access-from-the-other-request", later)
	if err != nil {
		t.Fatal(err)
	}
	q.row.ConfigEncrypted = cfg

	got, err := o.FreshConfig(context.Background(), stale)
	if err != nil {
		t.Fatalf("FreshConfig: %v", err)
	}
	if !strings.Contains(string(got), "access-from-the-other-request") {
		t.Errorf("config = %s, want the stored row's token", got)
	}
	if fake.RefreshCalls != 0 || q.updates != 0 {
		t.Errorf("refresh calls = %d, writes = %d; the stored token was already fresh", fake.RefreshCalls, q.updates)
	}
}

func TestFreshConfig_RefreshPathFailures(t *testing.T) {
	t.Run("re-read fails", func(t *testing.T) {
		o, q, fake, _, _ := signedIn(t)
		nearExpiry(o)
		o.Queries = rereadQueries{memQueries: q, rereadErr: errDBDown}
		if _, err := o.FreshConfig(context.Background(), q.row); !errors.Is(err, errDBDown) {
			t.Fatalf("err = %v", err)
		}
		if fake.RefreshCalls != 0 {
			t.Error("the refresh token was spent though the current row could not be read")
		}
	})
	t.Run("re-read row cannot be decrypted", func(t *testing.T) {
		o, q, fake, _, _ := signedIn(t)
		nearExpiry(o)
		o.Cipher = pickyCipher{}
		unreadable := q.row
		unreadable.ConfigEncrypted = poisonBlob
		o.Queries = rereadQueries{memQueries: q, reread: &unreadable}
		if _, err := o.FreshConfig(context.Background(), q.row); !errors.Is(err, errSealed) {
			t.Fatalf("err = %v", err)
		}
		if fake.RefreshCalls != 0 {
			t.Error("the refresh token was spent though the current config could not be read")
		}
	})
	t.Run("refreshed tokens cannot be encrypted", func(t *testing.T) {
		o, q, fake, _, keys := signedIn(t)
		nearExpiry(o)
		o.Cipher = pickyCipher{noEncrypt: true}
		before := string(q.row.ConfigEncrypted)
		_, err := o.Build(context.Background(), q.row)
		if !errors.Is(err, errNoSeal) || !strings.Contains(err.Error(), "encrypt provider config") {
			t.Fatalf("err = %v", err)
		}
		if fake.RefreshCalls != 1 {
			t.Fatalf("refresh calls = %d, want 1: this case is about what happens after the provider answered", fake.RefreshCalls)
		}
		if q.updates != 0 || string(q.row.ConfigEncrypted) != before {
			t.Error("something was stored though encryption failed")
		}
		if len(keys()) != 0 {
			t.Error("a driver was built with tokens that could not be kept")
		}
	})
}
