-- +goose Up
-- Set when the user changes a price by hand, cleared when they refresh the
-- model from the catalog. The price refresher leaves a stamped row alone.
-- metadata_source can't carry this: it stays 'catalog' after an edit.
ALTER TABLE user_models ADD COLUMN pricing_edited_at timestamptz;

-- One row per price change the refresher made to an enabled model, shown to
-- the user as a note until they dismiss it.
CREATE TABLE model_price_changes (
    id                         uuid PRIMARY KEY,
    user_id                    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    user_model_provider_id     uuid NOT NULL REFERENCES user_model_providers(id) ON DELETE CASCADE,
    model_id                   text NOT NULL,
    display_name               text NOT NULL,
    old_input_per_million      double precision,
    old_output_per_million     double precision,
    old_cache_read_per_million double precision,
    old_cache_write_per_million double precision,
    new_input_per_million      double precision,
    new_output_per_million     double precision,
    new_cache_read_per_million double precision,
    new_cache_write_per_million double precision,
    changed_at                 timestamptz NOT NULL DEFAULT now(),
    dismissed_at               timestamptz
);

-- At most one undismissed change per model: a second change before the first
-- is dismissed updates that row.
CREATE UNIQUE INDEX model_price_changes_open_per_model
    ON model_price_changes (user_model_provider_id, model_id)
    WHERE dismissed_at IS NULL;

CREATE INDEX model_price_changes_open_by_user
    ON model_price_changes (user_id, changed_at DESC)
    WHERE dismissed_at IS NULL;

-- +goose Down
DROP TABLE model_price_changes;
ALTER TABLE user_models DROP COLUMN pricing_edited_at;
