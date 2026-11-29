package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	psmithv1 "github.com/jdpedrie/psmith/gen/psmith/v1"
	"github.com/jdpedrie/psmith/pluginapi"
	"github.com/jdpedrie/psmith/server/auth"
	"github.com/jdpedrie/psmith/server/costforecast"
	"github.com/jdpedrie/psmith/server/modelmeta"
	"github.com/jdpedrie/psmith/server/preferencessvc"
	"github.com/jdpedrie/psmith/server/providers"
	"github.com/jdpedrie/psmith/server/providers/openai"
	"github.com/jdpedrie/psmith/server/store"
)

// GetCostForecast predicts the input cost of the next message in a
// conversation and returns it with the caller's resolved warning
// threshold. See ForecastCost for how the inputs are gathered.
func (s *Service) GetCostForecast(ctx context.Context, req *connect.Request[psmithv1.GetCostForecastRequest]) (*connect.Response[psmithv1.GetCostForecastResponse], error) {
	user := auth.MustFromContext(ctx)

	convID, err := uuid.Parse(req.Msg.ConversationId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid conversation_id: %w", err))
	}
	var target *ForecastTarget
	if req.Msg.ProviderId != nil || req.Msg.ModelId != nil {
		if req.Msg.ProviderId == nil || req.Msg.ModelId == nil || *req.Msg.ModelId == "" {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("provider_id and model_id must be set together"))
		}
		pid, err := uuid.Parse(*req.Msg.ProviderId)
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid provider_id: %w", err))
		}
		target = &ForecastTarget{ProviderID: pid, ModelID: *req.Msg.ModelId}
	}

	forecast, err := s.ForecastCost(ctx, user.ID, convID, target)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&psmithv1.GetCostForecastResponse{Forecast: CostForecastToProto(forecast)}), nil
}

// ForecastTarget names the model a forecast is for.
type ForecastTarget struct {
	ProviderID uuid.UUID
	ModelID    string
}

// ForecastCost gathers what costforecast.Compute needs for one
// conversation and runs it. target is the model about to be sent to;
// nil resolves the way a send without a per-turn override does
// (conversation default, then profile default), falling back to the
// model that produced the last reply.
//
// It reads stored rows only. No provider is called, so the token
// figure is the last reply's reported usage plus a character-count
// estimate for anything newer, not a fresh count.
//
// Errors are connect errors: NotFound for a conversation the user does
// not own, InvalidArgument for a provider they do not own. A model
// with no row or no price is not an error; the forecast comes back
// with Available false.
func (s *Service) ForecastCost(ctx context.Context, userID, conversationID uuid.UUID, target *ForecastTarget) (costforecast.Forecast, error) {
	conv, err := s.fetchOwnedConversation(ctx, conversationID, userID)
	if err != nil {
		return costforecast.Forecast{}, err
	}
	activeCtx, err := s.queries.GetActiveContextByConversation(ctx, conv.ID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return costforecast.Forecast{}, nil
		}
		return costforecast.Forecast{}, connect.NewError(connect.CodeInternal, fmt.Errorf("load active context: %w", err))
	}

	var chain []store.ListMessageChainForForecastRow
	leafID, err := s.resolveParent(ctx, s.queries, activeCtx, nil)
	if err != nil {
		return costforecast.Forecast{}, err
	}
	if leafID != nil {
		chain, err = s.queries.ListMessageChainForForecast(ctx, *leafID)
		if err != nil {
			return costforecast.Forecast{}, connect.NewError(connect.CodeInternal, fmt.Errorf("load message chain: %w", err))
		}
	}
	basis, newerChars := forecastBasis(chain)

	if target == nil {
		target = s.defaultForecastTarget(ctx, conv, basis)
		if target == nil {
			return costforecast.Forecast{}, nil
		}
	}
	provRow, err := s.queries.GetUserModelProvider(ctx, target.ProviderID)
	if err != nil || provRow.UserID != userID {
		return costforecast.Forecast{}, connect.NewError(connect.CodeInvalidArgument, errors.New("provider not found"))
	}
	// Enabled or not: a disabled hand-added model still has prices.
	modelRow, err := s.queries.GetUserModel(ctx, store.GetUserModelParams{
		UserModelProviderID: provRow.ID,
		ModelID:             target.ModelID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return costforecast.Forecast{}, nil
		}
		return costforecast.Forecast{}, connect.NewError(connect.CodeInternal, fmt.Errorf("load model: %w", err))
	}

	var prefsRow *store.UserPreference
	if row, err := s.queries.GetUserPreferences(ctx, userID); err == nil {
		prefsRow = &row
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return costforecast.Forecast{}, connect.NewError(connect.CodeInternal, fmt.Errorf("load preferences: %w", err))
	}
	threshold := preferencessvc.ThresholdSettings(prefsRow)
	threshold.ModelOverrideUSD = modelRow.CostWarningUsd

	settings, err := s.assembleCallSettings(ctx, conv, provRow.ID, target.ModelID, modelRow.DefaultSettings)
	if err != nil {
		return costforecast.Forecast{}, connect.NewError(connect.CodeInternal, fmt.Errorf("assemble call settings: %w", err))
	}

	in := costforecast.Input{
		Now:         time.Now(),
		Pricing:     forecastPricing(modelRow),
		Threshold:   threshold,
		NewerTokens: (newerChars + costforecast.CharsPerToken - 1) / costforecast.CharsPerToken,
	}
	facts := s.cacheFacts(ctx, provRow, activeCtx.ID, target.ModelID, settings)
	if basis != nil {
		last := costforecast.LastReply{
			InputTokens:      intOf(basis.InputTokens),
			OutputTokens:     intOf(basis.OutputTokens),
			CacheReadTokens:  intOf(basis.CacheReadTokens),
			CacheWriteTokens: intOf(basis.CacheWriteTokens),
			RequestedAt:      s.lastRequestTime(ctx, activeCtx.ID, *basis),
			SameModel: basis.ProviderID != nil && *basis.ProviderID == provRow.ID &&
				basis.ModelID != nil && *basis.ModelID == target.ModelID,
		}
		in.Last = &last
		in.HistoryChanged = activeCtx.HistoryEditedAt != nil && activeCtx.HistoryEditedAt.After(basis.CreatedAt)
		facts.LastPromptTokens = last.PromptTokens()
		facts.LastCacheTokens = last.CacheReadTokens + last.CacheWriteTokens
	}
	in.Cache = costforecast.PolicyFor(facts)
	return costforecast.Compute(in), nil
}

// forecastBasis finds the newest reply on the chain that carries
// usage, and counts the characters of everything after it. With no
// such reply the whole chain is "after": a context fresh from
// compression holds a summary nobody has sent yet.
func forecastBasis(chain []store.ListMessageChainForForecastRow) (basis *store.ListMessageChainForForecastRow, newerChars int) {
	for i := len(chain) - 1; i >= 0; i-- {
		row := &chain[i]
		if row.Role == "assistant" && row.InputTokens != nil {
			return row, newerChars
		}
		newerChars += int(row.ContentChars)
	}
	return nil, newerChars
}

// defaultForecastTarget resolves the model a send with no per-turn
// override would use. Nil when nothing resolves.
func (s *Service) defaultForecastTarget(ctx context.Context, conv store.Conversation, basis *store.ListMessageChainForForecastRow) *ForecastTarget {
	pid, mid, err := s.resolveProviderModel(ctx, conv, &psmithv1.SendMessageRequest{}, pluginapi.TurnRoute{}, false)
	if err == nil {
		return &ForecastTarget{ProviderID: pid, ModelID: mid}
	}
	if basis != nil && basis.ProviderID != nil && basis.ModelID != nil {
		return &ForecastTarget{ProviderID: *basis.ProviderID, ModelID: *basis.ModelID}
	}
	return nil
}

// cacheFacts collects what decides the provider's cache policy, apart
// from the last reply's token counts.
func (s *Service) cacheFacts(ctx context.Context, provRow store.UserModelProvider, contextID uuid.UUID, modelID string, settings providers.CallSettings) costforecast.CacheFacts {
	facts := costforecast.CacheFacts{ProviderType: provRow.Type}
	explicit := settings.ExplicitCache != nil && *settings.ExplicitCache
	switch provRow.Type {
	case "anthropic":
		if a := settings.Anthropic; a != nil {
			facts.AnthropicCacheDisabled = a.CacheEnabled != nil && !*a.CacheEnabled
			facts.AnthropicOneHour = a.CacheTTL == providers.CacheTTL1h
		}
		// The driver maps the explicit-cache toggle to the 1-hour tier.
		facts.AnthropicOneHour = facts.AnthropicOneHour || explicit
	case "google":
		if !explicit {
			break
		}
		row, err := s.queries.GetExplicitCache(ctx, store.GetExplicitCacheParams{
			ContextID:    contextID,
			ProviderType: provRow.Type,
			ModelID:      modelID,
		})
		if err == nil {
			facts.ExplicitCacheExpiresAt = &row.ExpiresAt
		}
	case "openai-compatible":
		if cfg, err := s.resolveProviderConfig(provRow); err == nil {
			facts.OfficialOpenAI = openai.IsOfficialEndpoint(cfg)
		}
	}
	return facts
}

// lastRequestTime is when the provider last saw this conversation's
// prefix. Cache lifetimes run from the start of a request, so the run's
// start is the honest figure for a single-request turn. A turn that
// called tools made several requests and the last one is what counts;
// its time is not stored, and the reply's own timestamp (written when
// the turn ended) is the closest thing to it.
func (s *Service) lastRequestTime(ctx context.Context, contextID uuid.UUID, basis store.ListMessageChainForForecastRow) time.Time {
	if basis.HasToolCalls {
		return basis.CreatedAt
	}
	started, err := s.queries.GetStreamRunStartForMessage(ctx, store.GetStreamRunStartForMessageParams{
		ContextID:       contextID,
		ResultMessageID: &basis.ID,
	})
	if err != nil {
		return basis.CreatedAt
	}
	return started
}

func forecastPricing(m store.UserModel) costforecast.Pricing {
	p := costforecast.Pricing{
		InputPerMillion:      m.InputPricePerMillion,
		CacheReadPerMillion:  m.CacheReadPerMillion,
		CacheWritePerMillion: m.CacheWritePerMillion,
	}
	if len(m.PricingTiers) > 0 {
		var tiers []modelmeta.PricingTier
		if err := json.Unmarshal(m.PricingTiers, &tiers); err == nil {
			p.Tiers = tiers
		}
	}
	return p
}

func intOf(v *int32) int {
	if v == nil {
		return 0
	}
	return int(*v)
}

// CostForecastToProto converts a forecast to its wire shape. Exported
// for the web layer, which renders the same forecast server-side.
func CostForecastToProto(f costforecast.Forecast) *psmithv1.CostForecast {
	if !f.Available {
		return &psmithv1.CostForecast{}
	}
	out := &psmithv1.CostForecast{
		Available:                  true,
		ThresholdUsd:               f.Threshold.USD,
		WarmCostUsd:                f.WarmCostUSD,
		ColdCostUsd:                f.ColdCostUSD,
		InputTokens:                int32(f.InputTokens),
		CachedTokens:               int32(f.CachedTokens),
		InputPerMillionTokens:      f.InputPerMillion,
		CacheReadPerMillionTokens:  f.CacheReadPerMillion,
		CacheWritePerMillionTokens: f.CacheWritePerMillion,
	}
	switch f.Threshold.Source {
	case costforecast.SourceModel:
		out.ThresholdSource = psmithv1.CostThresholdSource_COST_THRESHOLD_SOURCE_MODEL
	case costforecast.SourceGlobalFixed:
		out.ThresholdSource = psmithv1.CostThresholdSource_COST_THRESHOLD_SOURCE_GLOBAL_FIXED
	case costforecast.SourceGlobalShare:
		out.ThresholdSource = psmithv1.CostThresholdSource_COST_THRESHOLD_SOURCE_GLOBAL_SHARE
		pct := f.Threshold.SharePercent
		out.SharePercent = &pct
	}
	switch f.ColdReason {
	case costforecast.ColdReasonExpired:
		out.ColdReason = psmithv1.CostColdReason_COST_COLD_REASON_EXPIRED
	case costforecast.ColdReasonModelChanged:
		out.ColdReason = psmithv1.CostColdReason_COST_COLD_REASON_MODEL_CHANGED
	}
	if f.CacheExpiresAt != nil {
		out.CacheExpiresAt = timestamppb.New(*f.CacheExpiresAt)
	}
	return out
}
