-- +goose Up
-- Cost warning threshold: a predicted-input-cost figure past which the
-- composer warns before a send.
--
-- Global, per user. cost_warning_mode picks how the threshold is
-- derived: 'share' takes cost_warning_share_percent of the model's flat
-- input price per million tokens, read as dollars (10 on a $5/M model
-- is $0.50); 'fixed' takes cost_warning_fixed_usd as is.
ALTER TABLE user_preferences
    ADD COLUMN cost_warning_mode TEXT NOT NULL DEFAULT 'share'
        CHECK (cost_warning_mode IN ('share', 'fixed')),
    ADD COLUMN cost_warning_share_percent DOUBLE PRECISION NOT NULL DEFAULT 10
        CHECK (cost_warning_share_percent > 0 AND cost_warning_share_percent <= 1000),
    ADD COLUMN cost_warning_fixed_usd DOUBLE PRECISION NOT NULL DEFAULT 0.5
        CHECK (cost_warning_fixed_usd > 0);

-- Per-model override in USD. NULL means the global threshold applies.
ALTER TABLE user_models
    ADD COLUMN cost_warning_usd DOUBLE PRECISION
        CHECK (cost_warning_usd > 0);

-- Stamped when a message in the context is edited or deleted. The cost
-- forecast compares it with the last reply's time: a later stamp means
-- the provider's cached prefix no longer matches what the next request
-- will send.
ALTER TABLE contexts
    ADD COLUMN history_edited_at TIMESTAMPTZ;

-- +goose Down
ALTER TABLE contexts DROP COLUMN history_edited_at;
ALTER TABLE user_models DROP COLUMN cost_warning_usd;
ALTER TABLE user_preferences
    DROP COLUMN cost_warning_fixed_usd,
    DROP COLUMN cost_warning_share_percent,
    DROP COLUMN cost_warning_mode;
