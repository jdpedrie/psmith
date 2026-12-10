// psmithd is the Psmith server.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"

	"github.com/jdpedrie/psmith/gen/psmith/v1/psmithv1connect"
	_ "github.com/jdpedrie/psmith/plugins/all"
	"github.com/jdpedrie/psmith/plugins/mcp"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/conversations"
	"github.com/jdpedrie/psmith/server/crypto"
	"github.com/jdpedrie/psmith/server/embeddersvc"
	"github.com/jdpedrie/psmith/server/embeddings"
	"github.com/jdpedrie/psmith/server/events"
	"github.com/jdpedrie/psmith/server/files"
	"github.com/jdpedrie/psmith/server/langfuse"
	"github.com/jdpedrie/psmith/server/langfusesvc"
	"github.com/jdpedrie/psmith/server/mcpserver"
	"github.com/jdpedrie/psmith/server/modelmeta"
	"github.com/jdpedrie/psmith/server/modelproviders"
	"github.com/jdpedrie/psmith/server/preferencessvc"
	"github.com/jdpedrie/psmith/server/profiles"
	"github.com/jdpedrie/psmith/server/providerauth"
	"github.com/jdpedrie/psmith/server/speechsvc"
	"github.com/jdpedrie/psmith/server/storage"
	"github.com/jdpedrie/psmith/server/store"
	"github.com/jdpedrie/psmith/server/stream"
	"github.com/jdpedrie/psmith/server/streamsvc"
	"github.com/jdpedrie/psmith/server/web"

	// Driver packages self-register their provider type in init().
	_ "github.com/jdpedrie/psmith/server/providers/anthropic"
	_ "github.com/jdpedrie/psmith/server/providers/claudecode"
	_ "github.com/jdpedrie/psmith/server/providers/codex"
	_ "github.com/jdpedrie/psmith/server/providers/google"
	_ "github.com/jdpedrie/psmith/server/providers/openai"

	// Embedder packages self-register in init() too.
	_ "github.com/jdpedrie/psmith/server/embeddings/openai"

	// Speech drivers register themselves the same way.
	_ "github.com/jdpedrie/psmith/server/speech/grok"
	_ "github.com/jdpedrie/psmith/server/speech/openaicompat"
)

// stubServices is empty now that all five services have implementations.
// Kept as a placeholder so future services can land here if needed.
type stubServices struct{}

func main() {
	stop, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(stop, nil); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

// run serves until stop ends, then shuts down gracefully. listening, when
// set, is told the bound address once the port is open.
func run(stop context.Context, listening func(net.Addr)) error {
	addr := envOr("PSMITH_ADDR", ":8080")
	dsn := os.Getenv("PSMITH_DSN")
	if dsn == "" {
		return errors.New("PSMITH_DSN is required (Postgres connection string)")
	}

	// Background work outlives stop: it has to keep running through the
	// graceful shutdown and ends only when run returns.
	ctx, cancel := context.WithCancel(context.WithoutCancel(stop))
	defer cancel()

	poolCfg, err := poolConfig(dsn)
	if err != nil {
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return err
	}
	defer pool.Close()

	if err := pool.Ping(ctx); err != nil {
		return err
	}

	queries := store.New(pool)

	if err := auth.Bootstrap(ctx, queries,
		os.Getenv("PSMITH_BOOTSTRAP_ADMIN_USERNAME"),
		os.Getenv("PSMITH_BOOTSTRAP_ADMIN_PASSWORD"),
	); err != nil {
		return err
	}

	// LiveCatalog: in-memory cache, lazy fetch from models.dev. No DB
	// tables, no periodic refresh. The cache populates on first lookup
	// (typically within seconds of the first DiscoverModels or
	// LookupModel call) and refreshes only when the user explicitly
	// invokes the RefreshCatalog RPC.
	catalog := modelmeta.NewLiveCatalog(nil)

	supervisor := stream.New(queries, slog.Default())
	if err := supervisor.RecoverInterrupted(ctx); err != nil {
		return fmt.Errorf("recover interrupted streams: %w", err)
	}

	// Background pruner — keeps stream_chunks from accumulating
	// indefinitely. Default 1h retention covers late mobile reconnects;
	// see internal/stream/cleanup.go for tuning notes. Cancel runs at
	// graceful shutdown so the goroutine exits before main returns.
	stopChunkCleanup := stream.StartChunkCleanup(ctx, queries, stream.CleanupConfig{}, slog.Default())
	defer stopChunkCleanup()

	// Embedding worker + searcher placeholders. The actual
	// construction lands below after `cipher` loads, because the
	// per-user Resolver needs the cipher to decrypt stored api_keys.
	var embedSearcher *embeddings.Searcher
	var embedderCachingResolver *embeddings.CachingResolver

	// Load the master encryption key from PSMITH_MASTER_KEY (or mint a
	// throwaway one when PSMITH_DEV_AUTOKEY=1). When neither is set the
	// server falls back to crypto.Nop{} — config blobs land in the DB
	// in plaintext, with a loud warning so deployers don't ship that
	// posture by accident.
	cipher, err := loadCipher()
	if err != nil {
		return fmt.Errorf("load cipher: %w", err)
	}

	// Per-user embedder Resolver: prefer the user's stored config
	// (from EmbedderService writes), falling back to PSMITH_EMBEDDER
	// when set and the user has no row. The CachingResolver memoizes
	// per-user builds; EmbedderService.invalidateCache drops the
	// entry on Update/Delete so the next embed pass sees the change
	// without a process restart.
	var fallbackEmbedder embeddings.Embedder
	if name := os.Getenv("PSMITH_EMBEDDER"); name != "" {
		embedder, eerr := embeddings.Build(name, []byte(os.Getenv("PSMITH_EMBEDDER_CONFIG")))
		if eerr != nil {
			return fmt.Errorf("build fallback embedder %q: %w", name, eerr)
		}
		fallbackEmbedder = embedder
	}
	dbBuild := embeddersvc.NewDBResolver(queries, cipher)
	embedderCachingResolver = &embeddings.CachingResolver{
		Build: func(ctx context.Context, userID uuid.UUID) (embeddings.Embedder, error) {
			e, err := dbBuild(ctx, userID)
			if err == nil {
				return e, nil
			}
			if errors.Is(err, embeddings.ErrNoEmbedderForUser) && fallbackEmbedder != nil {
				return fallbackEmbedder, nil
			}
			return nil, err
		},
	}
	w := embeddings.NewWorker(pool, embedderCachingResolver,
		embeddings.WorkerConfig{}, slog.Default())
	go w.Run(ctx)
	embedSearcher = embeddings.NewSearcher(pool, embedderCachingResolver)

	authSvc := auth.NewService(queries)
	// On every successful login, materialize the system profile
	// templates if the user hasn't been seeded yet. Idempotent —
	// no-op for already-seeded users. Non-fatal failure keeps the
	// login path online during transient DB issues.
	authSvc.SetPostLoginHook(func(hookCtx context.Context, userID uuid.UUID) error {
		return profiles.SeedSystemProfiles(hookCtx, pool, queries, cipher, userID)
	})

	// Backfill any users who predate the seeding mechanism (or who
	// got added templates after a build update). Runs once per
	// startup; the same idempotency guard inside SeedSystemProfiles
	// means a flag-already-true user is a no-op.
	if err := profiles.BackfillSystemProfiles(ctx, pool, queries, cipher); err != nil {
		slog.Warn("system profile backfill failed", "err", err)
	}
	authInterceptor := auth.NewInterceptor(queries,
		psmithv1connect.AuthServiceLoginProcedure,
		psmithv1connect.AuthServiceProbeProcedure,
	)
	opts := connect.WithInterceptors(authInterceptor)

	// Filesystem-backed file storage. $PSMITH_DATA_DIR is the operator's
	// chosen root; defaults to ./psmithd-data so dev "just works." On
	// first boot the `files/` subdirectory is created at 0700.
	dataDir := os.Getenv("PSMITH_DATA_DIR")
	if dataDir == "" {
		dataDir = "psmithd-data"
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("create data dir: %w", err)
	}
	fsStorage, err := storage.NewFS(dataDir)
	if err != nil {
		return fmt.Errorf("init storage: %w", err)
	}
	// History assembly re-reads every attachment in a conversation on every
	// send, so the same images are pulled off disk dozens of times over a long
	// chat. Blobs are content-addressed, so a cache entry can never go stale.
	// Set PSMITH_ATTACHMENT_CACHE_MB=0 to disable.
	cacheMB := int64(256)
	if v := os.Getenv("PSMITH_ATTACHMENT_CACHE_MB"); v != "" {
		n, perr := strconv.ParseInt(v, 10, 64)
		if perr != nil {
			return fmt.Errorf("PSMITH_ATTACHMENT_CACHE_MB: %w", perr)
		}
		cacheMB = n
	}
	fileStorage := storage.NewReadCache(fsStorage, cacheMB*1024*1024)

	// HMAC key for signed `/files/{id}` URLs, derived off the master
	// crypto key so URL-signature secret material rotates with the
	// rest of the at-rest secret.
	masterKey, _, err := crypto.LoadKey()
	if err != nil {
		return fmt.Errorf("load master key for url signing: %w", err)
	}
	urlSigningKey := files.DeriveSigningKey(masterKey)
	baseURL := os.Getenv("PSMITH_PUBLIC_BASE_URL") // empty → clients prepend

	// Per-process pub/sub bus for account-scoped events (profile,
	// conversation, and provider mutations). In-memory only — restart
	// loses any in-flight events, and clients re-fetch on every entry
	// path so a missed push is recoverable.
	eventBus := events.New(slog.Default())

	// One manager for both services: it holds the sign-ins in progress, and
	// the conversations service refreshes through the same instance the
	// model-providers service signed in with.
	providerAuth := providerauth.NewManager()
	if base := os.Getenv("PSMITH_PROVIDER_AUTH_BASE"); base != "" {
		// Test suites only: sign-in talks to a stand-in (cmd/fake-provider-auth)
		// instead of OpenRouter and ChatGPT.
		slog.Warn("provider sign-in is pointed at a stand-in, not the real providers", "base", base)
		providerAuth.Endpoints = providerauth.EndpointsAt(base)
	}
	modelProvidersSvc := modelproviders.NewService(queries, catalog, cipher, slog.Default()).WithBus(eventBus).WithProviderAuth(providerAuth)
	// Enabled models' prices follow the catalog (ADR-0023). A job, not a
	// command: it starts here and runs for the life of the process.
	refreshEvery, err := priceRefreshInterval(os.Getenv("PSMITH_PRICE_REFRESH_INTERVAL"))
	if err != nil {
		return err
	}
	go modelProvidersSvc.NewPriceRefresher(pool, refreshEvery).Run(ctx)
	profilesSvc := profiles.NewService(queries, pool, cipher).WithBus(eventBus)
	eventsSvc := events.NewService(eventBus)

	// Process-wide Langfuse emitter. Per-user gating happens inside
	// the Emitter via SetUserConfig; the integration is fully opt-in
	// (a user without a user_langfuse_config row is silently skipped
	// with no DB hop). Wired before the conversations service so we
	// can hand the emitter in.
	langfuseEmitter := langfuse.NewEmitter(slog.Default(), langfuse.EmitterConfig{})
	conversationsSvc := conversations.NewService(queries, pool, catalog, supervisor, cipher, fileStorage, slog.Default()).WithBus(eventBus).WithProviderAuth(providerAuth)
	conversationsSvc.SetLangfuseEmitter(langfuseEmitter)
	if embedSearcher != nil {
		conversationsSvc.SetSearcher(embedSearcher)
	}

	// Single supervisor hook fans out to title generation +
	// Langfuse emit. Both run in their own goroutines (see
	// OnAssistantPersisted) so a slow titler doesn't gate
	// observability emit (and vice versa).
	supervisor.SetOnAssistantMaterialized(conversationsSvc.OnAssistantPersisted)
	// Every terminal that persists a row (assistant, compression,
	// errored) publishes ConversationChanged so other clients of the
	// same account stay live.
	supervisor.SetOnRunMaterialized(conversationsSvc.OnRunMaterialized)

	langfuseSvc := langfusesvc.NewService(queries, cipher, langfuseEmitter, slog.Default())
	// Prime the per-user credential cache from existing rows so the
	// first turn after restart traces correctly (without this, the
	// cache only populates after the first Update RPC of the new
	// process). Best-effort: a load failure here logs and continues.
	if err := langfuseSvc.LoadAllOnStartup(ctx); err != nil {
		slog.Warn("langfuse: bootstrap load failed", "err", err)
	}

	embedderSvc := embeddersvc.NewService(queries, cipher,
		embedderCachingResolver.Invalidate, slog.Default())
	embedderSvc.SetServerDefault(fallbackEmbedder != nil)

	speechSvc := speechsvc.NewService(queries, cipher, slog.Default())

	streamsSvc := streamsvc.NewService(queries, supervisor)
	filesSvc := files.NewService(queries, fileStorage, urlSigningKey, baseURL)

	mux := http.NewServeMux()
	mux.Handle(psmithv1connect.NewAuthServiceHandler(authSvc, opts))
	mux.Handle(psmithv1connect.NewModelProvidersServiceHandler(modelProvidersSvc, opts))
	mux.Handle(psmithv1connect.NewProfilesServiceHandler(profilesSvc, opts))
	mux.Handle(psmithv1connect.NewConversationsServiceHandler(conversationsSvc, opts))
	mux.Handle(psmithv1connect.NewStreamsServiceHandler(streamsSvc, opts))
	mux.Handle(psmithv1connect.NewFilesServiceHandler(filesSvc, opts))
	mux.Handle(psmithv1connect.NewLangfuseServiceHandler(langfuseSvc, opts))
	mux.Handle(psmithv1connect.NewPreferencesServiceHandler(preferencessvc.NewService(queries), opts))
	mux.Handle(psmithv1connect.NewEmbedderServiceHandler(embedderSvc, opts))
	mux.Handle(psmithv1connect.NewSpeechServiceHandler(speechSvc, opts))
	mux.Handle(psmithv1connect.NewDeviceToolsServiceHandler(
		conversationsSvc.DeviceToolsService(), opts))
	mux.Handle(psmithv1connect.NewEventsServiceHandler(eventsSvc, opts))
	// Raw-bytes endpoint for signed file URLs. Bypasses Connect framing
	// so a system image loader can fetch the bytes directly.
	mux.HandleFunc("GET /files/{id}", filesSvc.BytesHandler())
	mux.HandleFunc("HEAD /files/{id}", filesSvc.BytesHandler())
	// Plain HTTP probe used by the iOS/Mac shells to flip their
	// connectivity flag. Cheap on purpose — no auth, no DB hop, just
	// a constant 200. Failure (TCP refused, TLS handshake fail,
	// timeout) is what the client treats as "offline".
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	// MCP server — exposes a curated subset of the Connect RPCs as
	// Model Context Protocol tools so an assistant attached to a
	// profile can self-introspect and edit its own and other profiles
	// (the "profile builder" use case). Auth piggybacks on the same
	// Bearer-token sessions; user resolution happens inside the
	// handler so it can return the HTTP-status flavour of unauth.
	mcpSrv := mcpserver.New(profilesSvc, conversationsSvc, modelProvidersSvc, slog.Default())
	mux.Handle("/mcp", mcpserver.Handler(mcpSrv, queries))
	// Register the in-process MCP transport. Plugin instances configured
	// with `transport: "inproc"` (e.g. the seeded "Psmith Manager" profile)
	// dispatch directly through HandleRPC — no port, no token, the
	// authenticated user on ctx flows through unchanged.
	mcp.RegisterInprocMCPDispatcher(mcpSrv.HandleRPC)
	// Elicitation response endpoint — clients POST the user's answer
	// here for any in-flight elicit chunk the conversation stream
	// surfaced. Same Bearer-token auth as the rest; ownership-checked
	// against the conversation row. See
	// internal/conversations/elicit_handler.go for the handler.
	mux.Handle("POST /conversations/{id}/elicitations/{eid}/respond", conversationsSvc.ElicitHandler())
	// Speech synthesis: bearer-authenticated audio streaming for one
	// message. Non-RPC because the response is raw chunked PCM.
	mux.HandleFunc("POST /tts", speechSvc.TTSHandler())
	// Device-tool response endpoint — the connected client POSTs the
	// result of a CHUNK_TYPE_DEVICE_TOOL_USE here, which unblocks the
	// server-side `app_tools` plugin's ExecuteTool. Same auth shape +
	// convo-ownership check as the elicit endpoint.
	mux.Handle("POST /conversations/{id}/device-tools/{call_id}/respond",
		conversationsSvc.DeviceToolsHandler())

	// Server-rendered web UI. A presentation layer over the same services,
	// called in-process, served from this mux on distinct paths (/login,
	// /chats, /c/{id}, /web-assets). Cookie sessions reuse the bearer
	// session table; the conversation streams over SSE.
	web.New(web.Deps{
		Queries:       queries,
		Auth:          authSvc,
		Conversations: conversationsSvc,
		Models:        modelProvidersSvc,
		Profiles:      profilesSvc,
		Embedder:      embedderSvc,
		Langfuse:      langfuseSvc,
		Files:         filesSvc,
		Supervisor:    supervisor,
		Bus:           eventBus,
		Preferences:   preferencessvc.NewService(queries),
		Speech:        speechSvc,
		Streams:       streamsSvc,
		ProviderAuth:  providerAuth,
		Logger:        slog.Default(),
	}).Mount(mux)

	srv := &http.Server{
		Addr:    addr,
		Handler: h2c.NewHandler(mux, &http2.Server{}),
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	if listening != nil {
		listening(ln.Addr())
	}
	errCh := make(chan error, 1)
	go func() {
		slog.Info("psmithd listening", "addr", addr)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-stop.Done():
		slog.Info("shutting down")
	}

	shutdownCtx, cancelShutdown := context.WithTimeout(context.WithoutCancel(stop), 10*time.Second)
	defer cancelShutdown()
	// Drain the Langfuse buffer before exiting so the last few
	// turns from a busy session don't get dropped on shutdown.
	// Stop is bounded by the same shutdownCtx so a hung Langfuse
	// host can't block server exit indefinitely.
	langfuseEmitter.Stop(shutdownCtx)
	return srv.Shutdown(shutdownCtx)
}

// poolConfig parses the DSN and sizes the pool.
//
// Pool sizing is explicit rather than pgx's default (4, or NumCPU when
// higher). Every active stream holds a connection through each flush, and
// the send path issues a dozen short queries before the upstream call, so
// the pool saturates long before the database does. Concurrent streams,
// not cores, is the dimension that matters.
//
// The DSN wins if it already carries pool_max_conns, so an operator
// tuning through the connection string is not silently overridden.
func poolConfig(dsn string) (*pgxpool.Config, error) {
	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse dsn: %w", err)
	}
	if !strings.Contains(dsn, "pool_max_conns") {
		poolCfg.MaxConns = 25
		if v := os.Getenv("PSMITH_DB_MAX_CONNS"); v != "" {
			n, perr := strconv.ParseInt(v, 10, 32)
			if perr != nil || n < 1 {
				return nil, fmt.Errorf("PSMITH_DB_MAX_CONNS must be a positive integer, got %q", v)
			}
			poolCfg.MaxConns = int32(n)
		}
	}
	return poolCfg, nil
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// loadCipher resolves the at-rest encryption cipher from the
// environment per crypto.LoadKey's contract:
//
//   - PSMITH_MASTER_KEY set     → AES-256-GCM with that key.
//   - PSMITH_DEV_AUTOKEY=1       → AES-256-GCM with an ephemeral key
//     (loud warning; data won't survive a
//     restart). Local-dev convenience.
//   - neither set               → crypto.Nop{} (passthrough). Config
//     blobs land in plaintext; loud
//     warning on boot.
//
// Returns a non-nil Cipher so service constructors don't have to
// special-case nil. Errors only on a malformed PSMITH_MASTER_KEY (bad
// base64, wrong length) — the policy choice "no key, run unencrypted"
// is intentional and surfaces as a warning, not a failure.
func loadCipher() (crypto.Cipher, error) {
	key, ephemeral, err := crypto.LoadKey()
	if err != nil {
		return nil, err
	}
	if key == nil {
		slog.Warn("psmithd: no encryption key configured; provider config blobs will be stored in plaintext",
			"hint", "set PSMITH_MASTER_KEY to a base64-encoded 32-byte key (use `psmith genkey` to mint one)",
		)
		return crypto.Nop{}, nil
	}
	if ephemeral {
		slog.Warn("psmithd: PSMITH_DEV_AUTOKEY in use — encryption key was minted for this process and lost on restart",
			"hint", "set PSMITH_MASTER_KEY for any data you want to read after a restart",
		)
	}
	return crypto.NewAESGCM(key)
}

// priceRefreshInterval reads PSMITH_PRICE_REFRESH_INTERVAL: a Go duration,
// empty for the default, zero to turn the price refresher off.
func priceRefreshInterval(v string) (time.Duration, error) {
	if v == "" {
		return modelproviders.DefaultPriceRefreshInterval, nil
	}
	if v == "0" {
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("PSMITH_PRICE_REFRESH_INTERVAL: %w", err)
	}
	if d < 0 {
		return 0, fmt.Errorf("PSMITH_PRICE_REFRESH_INTERVAL: %s is negative; use 0 to turn the refresh off", v)
	}
	return d, nil
}
