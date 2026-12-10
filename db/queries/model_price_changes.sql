-- name: ListRefreshableUserModels :many
-- Every enabled model whose prices came from the catalog and haven't been
-- set by hand since, across all users, with what the refresher needs to
-- find it in the catalog. The provider's config stays encrypted here.
SELECT um.user_model_provider_id, um.model_id, um.display_name,
       um.input_price_per_million, um.output_price_per_million,
       um.cache_read_per_million, um.cache_write_per_million,
       ump.user_id, ump.type AS provider_type
FROM user_models um
JOIN user_model_providers ump ON ump.id = um.user_model_provider_id
WHERE um.enabled
  AND um.metadata_source = 'catalog'
  AND um.pricing_edited_at IS NULL
ORDER BY ump.user_id, um.user_model_provider_id, um.model_id;

-- name: UpdateUserModelPricing :exec
-- The four prices and nothing else. Skips a row the user has priced by hand
-- since it was listed.
UPDATE user_models
SET input_price_per_million  = $3,
    output_price_per_million = $4,
    cache_read_per_million   = $5,
    cache_write_per_million  = $6,
    metadata_snapshot_at     = NOW()
WHERE user_model_provider_id = $1 AND model_id = $2 AND pricing_edited_at IS NULL;

-- name: SetUserModelPricingEditedAt :exec
-- NULL clears the stamp.
UPDATE user_models
SET pricing_edited_at = $3
WHERE user_model_provider_id = $1 AND model_id = $2;

-- name: GetOpenModelPriceChange :one
SELECT * FROM model_price_changes
WHERE user_model_provider_id = $1 AND model_id = $2 AND dismissed_at IS NULL;

-- name: InsertModelPriceChange :one
INSERT INTO model_price_changes (
    id, user_id, user_model_provider_id, model_id, display_name,
    old_input_per_million, old_output_per_million,
    old_cache_read_per_million, old_cache_write_per_million,
    new_input_per_million, new_output_per_million,
    new_cache_read_per_million, new_cache_write_per_million
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
RETURNING *;

-- name: UpdateOpenModelPriceChange :exec
-- A further change to a model whose note is still up: the new prices move,
-- the old ones stay where the user last saw them.
UPDATE model_price_changes
SET new_input_per_million       = $2,
    new_output_per_million      = $3,
    new_cache_read_per_million  = $4,
    new_cache_write_per_million = $5,
    display_name                = $6,
    changed_at                  = NOW()
WHERE id = $1 AND dismissed_at IS NULL;

-- name: DeleteModelPriceChange :exec
DELETE FROM model_price_changes WHERE id = $1;

-- name: ListOpenModelPriceChanges :many
SELECT * FROM model_price_changes
WHERE user_id = $1 AND dismissed_at IS NULL
ORDER BY changed_at DESC, id;

-- name: DismissModelPriceChange :execrows
UPDATE model_price_changes
SET dismissed_at = NOW()
WHERE id = $1 AND user_id = $2 AND dismissed_at IS NULL;
