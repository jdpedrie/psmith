// Package preferencessvc serves the PreferencesService Connect RPCs:
// per-user client preferences stored on the server so every device a
// user signs in on reads the same values.
package preferencessvc

import (
	"context"
	"errors"
	"fmt"
	"math"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/costforecast"
	"github.com/jdpedrie/psmith/server/store"
)

// Service implements psmithv1connect.PreferencesServiceHandler.
type Service struct {
	queries *store.Queries
}

func NewService(queries *store.Queries) *Service {
	return &Service{queries: queries}
}

// GetPreferences returns the stored row, or the defaults when the user
// has never changed a setting.
func (s *Service) GetPreferences(ctx context.Context, _ *connect.Request[psmithv1.GetPreferencesRequest]) (*connect.Response[psmithv1.GetPreferencesResponse], error) {
	user := auth.MustFromContext(ctx)
	prefs, err := s.load(ctx, user)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&psmithv1.GetPreferencesResponse{Preferences: prefs}), nil
}

// UpdatePreferences merges the request's set fields onto the current
// values and writes the whole row.
func (s *Service) UpdatePreferences(ctx context.Context, req *connect.Request[psmithv1.UpdatePreferencesRequest]) (*connect.Response[psmithv1.UpdatePreferencesResponse], error) {
	user := auth.MustFromContext(ctx)
	prefs, err := s.load(ctx, user)
	if err != nil {
		return nil, err
	}
	if v := req.Msg.ContextWarningTokens; v != nil {
		if *v < 0 {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("context_warning_tokens must be >= 0, got %d", *v))
		}
		prefs.ContextWarningTokens = *v
	}
	if v := req.Msg.CostWarningMode; v != nil {
		if _, ok := costModeToStorage[*v]; !ok {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("cost_warning_mode must be SHARE or FIXED, got %s", v))
		}
		prefs.CostWarningMode = *v
	}
	if v := req.Msg.CostWarningSharePercent; v != nil {
		if math.IsNaN(*v) || *v <= 0 || *v > costforecast.MaxSharePercent {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("cost_warning_share_percent must be in (0, %g], got %g", costforecast.MaxSharePercent, *v))
		}
		prefs.CostWarningSharePercent = *v
	}
	if v := req.Msg.CostWarningFixedUsd; v != nil {
		if math.IsNaN(*v) || math.IsInf(*v, 0) || *v <= 0 {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("cost_warning_fixed_usd must be > 0, got %g", *v))
		}
		prefs.CostWarningFixedUsd = *v
	}
	row, err := s.queries.UpsertUserPreferences(ctx, store.UpsertUserPreferencesParams{
		UserID:                  user.ID,
		ContextWarningTokens:    prefs.ContextWarningTokens,
		CostWarningMode:         costModeToStorage[prefs.CostWarningMode],
		CostWarningSharePercent: prefs.CostWarningSharePercent,
		CostWarningFixedUsd:     prefs.CostWarningFixedUsd,
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(&psmithv1.UpdatePreferencesResponse{Preferences: rowToProto(row)}), nil
}

func (s *Service) load(ctx context.Context, user auth.User) (*psmithv1.UserPreferences, error) {
	row, err := s.queries.GetUserPreferences(ctx, user.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return defaults(), nil
	}
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return rowToProto(row), nil
}

// defaults is what a user who never changed a setting gets. Kept in
// step with the column defaults in migrations 00054 and 00059.
func defaults() *psmithv1.UserPreferences {
	return &psmithv1.UserPreferences{
		ContextWarningTokens:    0,
		CostWarningMode:         psmithv1.CostWarningMode_COST_WARNING_MODE_SHARE,
		CostWarningSharePercent: costforecast.DefaultSharePercent,
		CostWarningFixedUsd:     costforecast.DefaultFixedUSD,
	}
}

// Storage spelling of each mode. The map doubles as the whitelist of
// modes an update may set.
var costModeToStorage = map[psmithv1.CostWarningMode]string{
	psmithv1.CostWarningMode_COST_WARNING_MODE_SHARE: "share",
	psmithv1.CostWarningMode_COST_WARNING_MODE_FIXED: "fixed",
}

func rowToProto(r store.UserPreference) *psmithv1.UserPreferences {
	mode := psmithv1.CostWarningMode_COST_WARNING_MODE_SHARE
	if r.CostWarningMode == "fixed" {
		mode = psmithv1.CostWarningMode_COST_WARNING_MODE_FIXED
	}
	return &psmithv1.UserPreferences{
		ContextWarningTokens:    r.ContextWarningTokens,
		CostWarningMode:         mode,
		CostWarningSharePercent: r.CostWarningSharePercent,
		CostWarningFixedUsd:     r.CostWarningFixedUsd,
	}
}

// ThresholdSettings converts stored preferences into the cost
// forecast's threshold inputs. A nil row means the defaults.
func ThresholdSettings(r *store.UserPreference) costforecast.ThresholdSettings {
	if r == nil {
		return costforecast.DefaultThresholdSettings()
	}
	mode := costforecast.ModeShare
	if r.CostWarningMode == "fixed" {
		mode = costforecast.ModeFixed
	}
	return costforecast.ThresholdSettings{
		Mode:         mode,
		SharePercent: r.CostWarningSharePercent,
		FixedUSD:     r.CostWarningFixedUsd,
	}
}
