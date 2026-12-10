package conversations

import (
	"context"

	"github.com/google/uuid"

	"github.com/jdpedrie/psmith/pluginapi"
	"github.com/jdpedrie/psmith/server/costforecast"
	"github.com/jdpedrie/psmith/server/store"
)

// expiredOnChain is what a strip would remove from one branch right now.
type expiredOnChain struct {
	ids                     []uuid.UUID
	ages                    []int32
	expiredBytes, tailBytes int
}

// findExpiredOnChain adapts a stored, root-first chain for
// pluginapi.FindExpiredOnChain. Errored replies never reach the wire, so
// they neither count toward age nor sit in the tail.
func findExpiredOnChain(chain []store.Message, rules []pluginapi.ExpiringRule) expiredOnChain {
	wire := make([]pluginapi.ChainMessage, 0, len(chain))
	ids := make([]uuid.UUID, 0, len(chain))
	for _, m := range chain {
		if len(m.ErrorPayload) > 0 {
			continue
		}
		wire = append(wire, pluginapi.ChainMessage{Reply: m.Role == "assistant", Content: m.Content, StrippedAge: m.BlocksStrippedAge})
		ids = append(ids, m.ID)
	}
	found := pluginapi.FindExpiredOnChain(wire, rules)
	out := expiredOnChain{ages: found.Ages, expiredBytes: found.ExpiredBytes, tailBytes: found.TailBytes}
	for _, i := range found.Messages {
		out.ids = append(out.ids, ids[i])
	}
	return out
}

// stripExpiredBlocks decides whether this send drops the branch's expired
// blocks and, if so, records it on the messages before history is built.
// The builder then strips exactly what is recorded, on this send and every
// later one, so the prefix only moves when we chose to move it.
//
// Best-effort: a failure leaves the blocks in place and the send goes on.
func (s *Service) stripExpiredBlocks(ctx context.Context, t preparedTurn, leafID uuid.UUID) {
	rows, err := s.queries.ListMessageChainForHistory(ctx, leafID)
	if err != nil {
		s.logger.Warn("expiring blocks: load chain", "conversation_id", t.conv.ID, "err", err)
		return
	}
	chain := make([]store.Message, len(rows))
	for i, r := range rows {
		chain[i] = r.Message
	}
	pending := findExpiredOnChain(chain, t.pipeline.ExpiringRules())
	if len(pending.ids) == 0 {
		return
	}
	forecast, err := s.ForecastCost(ctx, t.user.ID, t.conv.ID, &ForecastTarget{ProviderID: t.providerID, ModelID: t.modelID})
	if err != nil {
		s.logger.Warn("expiring blocks: forecast", "conversation_id", t.conv.ID, "err", err)
		return
	}
	expiredTokens := (pending.expiredBytes + costforecast.CharsPerToken - 1) / costforecast.CharsPerToken
	tailTokens := pending.tailBytes / costforecast.CharsPerToken
	decision := costforecast.ShouldStripExpired(forecast, expiredTokens, tailTokens)
	s.logger.Info("expiring blocks",
		"conversation_id", t.conv.ID,
		"strip", decision.Strip,
		"reason", string(decision.Reason),
		"messages", len(pending.ids),
		"expired_tokens", expiredTokens,
		"tail_tokens", tailTokens,
		"saving_usd", decision.SavingUSD,
		"cost_usd", decision.CostUSD)
	if !decision.Strip {
		return
	}
	if err := s.queries.SetMessagesBlocksStrippedAge(ctx, store.SetMessagesBlocksStrippedAgeParams{
		Ids:  pending.ids,
		Ages: pending.ages,
	}); err != nil {
		s.logger.Warn("expiring blocks: record strip", "conversation_id", t.conv.ID, "err", err)
	}
}

// expiringRulesFor resolves the conversation's expiring rules for the paths
// that only read: titles and compression. A pipeline that fails to resolve
// yields none, which leaves every block in place.
func (s *Service) expiringRulesFor(ctx context.Context, conv store.Conversation) []pluginapi.ExpiringRule {
	pl, err := s.resolvePluginPipelineForConversation(ctx, conv)
	if err != nil {
		s.logger.Warn("expiring blocks: resolve pipeline", "conversation_id", conv.ID, "err", err)
		return nil
	}
	return pl.ExpiringRules()
}
