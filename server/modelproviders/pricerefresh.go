package modelproviders

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/events"
	"github.com/jdpedrie/psmith/server/modelmeta"
	"github.com/jdpedrie/psmith/server/store"
)

// DefaultPriceRefreshInterval matches the catalog snapshot's own max age:
// refreshing more often would compare against the same snapshot.
const DefaultPriceRefreshInterval = 12 * time.Hour

// priceRefreshLastRunKey is where the job leaves its last result, in
// server_settings. The log says the same thing; this is what survives it.
const priceRefreshLastRunKey = "price_refresh_last_run"

// PriceRefreshLastRun is the JSON stored under priceRefreshLastRunKey.
type PriceRefreshLastRun struct {
	At      time.Time `json:"at"`
	Checked int       `json:"checked"`
	Changed int       `json:"changed"`
	Error   string    `json:"error,omitempty"`
}

// PriceRefreshResult counts one run.
type PriceRefreshResult struct {
	// Checked is the models compared with the catalog.
	Checked int
	// Changed is the models whose prices were rewritten.
	Changed int
}

// PriceRefresher keeps enabled models' prices in step with the catalog
// (ADR-0023). A model's row is a snapshot taken when it was enabled; cost is
// computed from the row, so a price the provider has since changed makes
// every cost figure after it wrong.
//
// It rewrites only rows whose prices came from the catalog and haven't been
// set by hand since, and records each change for the user to see.
type PriceRefresher struct {
	svc      *Service
	pool     *pgxpool.Pool
	catalog  modelmeta.Catalog
	interval time.Duration
	log      *slog.Logger
}

// NewPriceRefresher builds the job over this service's queries, catalog and
// provider configs. An interval of zero or less makes Run return at once.
func (s *Service) NewPriceRefresher(pool *pgxpool.Pool, interval time.Duration) *PriceRefresher {
	return &PriceRefresher{svc: s, pool: pool, catalog: s.catalog, interval: interval, log: s.logger}
}

// Run refreshes on the interval until ctx ends. The first run waits a short
// random time so it doesn't land on startup's other work, and each wait is
// jittered by a tenth so restarts don't line runs up. One goroutine, so a
// run can't overlap the last.
func (r *PriceRefresher) Run(ctx context.Context) {
	if r.interval <= 0 {
		r.log.Info("price refresher off")
		return
	}
	r.log.Info("price refresher started", "interval", r.interval)
	defer r.log.Info("price refresher stopped")
	wait := time.Duration(rand.Int64N(int64(min(r.interval/10, 5*time.Minute)) + 1))
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if res, err := r.RunOnce(ctx); err != nil {
			r.log.Warn("price refresh failed", "error", err, "checked", res.Checked, "changed", res.Changed)
		} else {
			r.log.Info("price refresh done", "checked", res.Checked, "changed", res.Changed)
		}
		tenth := int64(r.interval / 10)
		wait = r.interval - time.Duration(tenth/2) + time.Duration(rand.Int64N(tenth+1))
	}
}

// RunOnce compares every refreshable model with the catalog once. A model
// the catalog doesn't list, or lists without a price, is left as it is. A
// catalog that can't answer fails the run: prices already written stay, the
// rest wait for the next one. The result is recorded either way.
func (r *PriceRefresher) RunOnce(ctx context.Context) (PriceRefreshResult, error) {
	res, err := r.refresh(ctx)
	last := PriceRefreshLastRun{At: time.Now().UTC(), Checked: res.Checked, Changed: res.Changed}
	if err != nil {
		last.Error = err.Error()
	}
	raw, _ := json.Marshal(last)
	if serr := r.svc.queries.UpsertServerSetting(ctx, store.UpsertServerSettingParams{
		Key: priceRefreshLastRunKey, Value: string(raw),
	}); serr != nil {
		err = errors.Join(err, fmt.Errorf("record last run: %w", serr))
	}
	return res, err
}

func (r *PriceRefresher) refresh(ctx context.Context) (PriceRefreshResult, error) {
	var res PriceRefreshResult
	rows, err := r.svc.queries.ListRefreshableUserModels(ctx)
	if err != nil {
		return res, fmt.Errorf("list models: %w", err)
	}
	// One config read per provider, not per model: reading it decrypts.
	catalogIDs := map[uuid.UUID]string{}
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		catalogID, seen := catalogIDs[row.UserModelProviderID]
		if !seen {
			prov, err := r.svc.queries.GetUserModelProvider(ctx, row.UserModelProviderID)
			if err != nil {
				return res, fmt.Errorf("provider %s: %w", row.UserModelProviderID, err)
			}
			cfg, err := r.svc.resolveProviderConfig(prov)
			if err != nil {
				return res, fmt.Errorf("provider %s config: %w", row.UserModelProviderID, err)
			}
			catalogID = configCatalogProviderID(prov.Type, cfg)
			catalogIDs[row.UserModelProviderID] = catalogID
		}
		if catalogID == "" {
			continue
		}
		cm, err := r.catalog.LookupModel(ctx, catalogID, row.ModelID)
		if errors.Is(err, modelmeta.ErrNotFound) {
			continue
		}
		if err != nil {
			return res, fmt.Errorf("catalog lookup %s/%s: %w", catalogID, row.ModelID, err)
		}
		res.Checked++
		if cm.Pricing == nil {
			continue
		}
		next := fourPrices{
			floatPtrOrNil(cm.Pricing.InputPerMillion), floatPtrOrNil(cm.Pricing.OutputPerMillion),
			floatPtrOrNil(cm.Pricing.CacheReadPerMillion), floatPtrOrNil(cm.Pricing.CacheWritePerMillion),
		}
		current := fourPrices{row.InputPricePerMillion, row.OutputPricePerMillion, row.CacheReadPerMillion, row.CacheWritePerMillion}
		if current.equal(next) {
			continue
		}
		if err := r.apply(ctx, row, current, next); err != nil {
			return res, fmt.Errorf("apply %s/%s: %w", catalogID, row.ModelID, err)
		}
		res.Changed++
		r.log.Info("model price changed", "provider_id", row.UserModelProviderID, "model", row.ModelID)
		r.svc.publishProviderEvent(ctx, row.UserID, row.UserModelProviderID, events.ProviderChangeUpdated)
	}
	return res, nil
}

// apply writes the new prices and the user's note in one transaction: a
// price that moved with no note, or a note for a price that didn't move,
// would each be a lie.
func (r *PriceRefresher) apply(ctx context.Context, row store.ListRefreshableUserModelsRow, current, next fourPrices) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := r.svc.queries.WithTx(tx)

	if err := q.UpdateUserModelPricing(ctx, store.UpdateUserModelPricingParams{
		UserModelProviderID:   row.UserModelProviderID,
		ModelID:               row.ModelID,
		InputPricePerMillion:  next[0],
		OutputPricePerMillion: next[1],
		CacheReadPerMillion:   next[2],
		CacheWritePerMillion:  next[3],
	}); err != nil {
		return err
	}
	open, err := q.GetOpenModelPriceChange(ctx, store.GetOpenModelPriceChangeParams{
		UserModelProviderID: row.UserModelProviderID, ModelID: row.ModelID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		id, uerr := uuid.NewV7()
		if uerr != nil {
			return uerr
		}
		_, err = q.InsertModelPriceChange(ctx, store.InsertModelPriceChangeParams{
			ID: id, UserID: row.UserID, UserModelProviderID: row.UserModelProviderID,
			ModelID: row.ModelID, DisplayName: row.DisplayName,
			OldInputPerMillion: current[0], OldOutputPerMillion: current[1],
			OldCacheReadPerMillion: current[2], OldCacheWritePerMillion: current[3],
			NewInputPerMillion: next[0], NewOutputPerMillion: next[1],
			NewCacheReadPerMillion: next[2], NewCacheWritePerMillion: next[3],
		})
	case err != nil:
	case (fourPrices{open.OldInputPerMillion, open.OldOutputPerMillion, open.OldCacheReadPerMillion, open.OldCacheWritePerMillion}).equal(next):
		// Back where the user last saw it: nothing left to tell.
		err = q.DeleteModelPriceChange(ctx, open.ID)
	default:
		err = q.UpdateOpenModelPriceChange(ctx, store.UpdateOpenModelPriceChangeParams{
			ID: open.ID, NewInputPerMillion: next[0], NewOutputPerMillion: next[1],
			NewCacheReadPerMillion: next[2], NewCacheWritePerMillion: next[3],
			DisplayName: row.DisplayName,
		})
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// fourPrices is input, output, cache read, cache write, per million tokens.
// Nil is "no price", which is not the same as free.
type fourPrices [4]*float64

func (a fourPrices) equal(b fourPrices) bool {
	for i := range a {
		if (a[i] == nil) != (b[i] == nil) || a[i] != nil && *a[i] != *b[i] {
			return false
		}
	}
	return true
}

// samePrices reports whether an edit left a model's four prices as they were.
func samePrices(before store.UserModel, after store.UpsertUserModelParams) bool {
	return fourPrices{before.InputPricePerMillion, before.OutputPricePerMillion, before.CacheReadPerMillion, before.CacheWritePerMillion}.
		equal(fourPrices{after.InputPricePerMillion, after.OutputPricePerMillion, after.CacheReadPerMillion, after.CacheWritePerMillion})
}

// --- RPCs ---

// ListModelPriceChanges returns the caller's undismissed price changes.
func (s *Service) ListModelPriceChanges(ctx context.Context, _ *connect.Request[psmithv1.ListModelPriceChangesRequest]) (*connect.Response[psmithv1.ListModelPriceChangesResponse], error) {
	u, ok := auth.FromContext(ctx)
	if !ok {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("not signed in"))
	}
	rows, err := s.queries.ListOpenModelPriceChanges(ctx, u.ID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	out := make([]*psmithv1.ModelPriceChange, 0, len(rows))
	for _, r := range rows {
		out = append(out, &psmithv1.ModelPriceChange{
			Id:                  r.ID.String(),
			UserModelProviderId: r.UserModelProviderID.String(),
			ModelId:             r.ModelID,
			DisplayName:         r.DisplayName,
			OldPricing: &psmithv1.ModelPricing{
				InputPerMillionTokens: r.OldInputPerMillion, OutputPerMillionTokens: r.OldOutputPerMillion,
				CacheReadPerMillionTokens: r.OldCacheReadPerMillion, CacheWritePerMillionTokens: r.OldCacheWritePerMillion,
			},
			NewPricing: &psmithv1.ModelPricing{
				InputPerMillionTokens: r.NewInputPerMillion, OutputPerMillionTokens: r.NewOutputPerMillion,
				CacheReadPerMillionTokens: r.NewCacheReadPerMillion, CacheWritePerMillionTokens: r.NewCacheWritePerMillion,
			},
			ChangedAt: timestamppb.New(r.ChangedAt),
		})
	}
	return connect.NewResponse(&psmithv1.ListModelPriceChangesResponse{Changes: out}), nil
}

// DismissModelPriceChange clears one of the caller's notes. Another user's
// reads as not found, as does one already dismissed.
func (s *Service) DismissModelPriceChange(ctx context.Context, req *connect.Request[psmithv1.DismissModelPriceChangeRequest]) (*connect.Response[psmithv1.DismissModelPriceChangeResponse], error) {
	u, ok := auth.FromContext(ctx)
	if !ok {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("not signed in"))
	}
	id, err := uuid.Parse(req.Msg.Id)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid id: %w", err))
	}
	n, err := s.queries.DismissModelPriceChange(ctx, store.DismissModelPriceChangeParams{ID: id, UserID: u.ID})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	if n == 0 {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("price change not found"))
	}
	return connect.NewResponse(&psmithv1.DismissModelPriceChangeResponse{}), nil
}
