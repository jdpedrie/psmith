-- +goose Up
-- The embedding dimension is a per-user setting, so the column can't carry
-- one. An untyped `vector` holds any length up to pgvector's 16000; the
-- length of a stored vector is `vector_dims(embedding)`.
--
-- pgvector can't build an ANN index over a column with no fixed dimension,
-- so the HNSW index goes and search is an exact scan of the caller's rows.
-- docs/design/embeddings-and-search.md has the reasoning and the per-size
-- expression index to add if a deployment outgrows the scan.
--
-- The type change rewrites `messages`. Stored 768-dimension vectors survive.
DROP INDEX IF EXISTS messages_embedding_hnsw;

ALTER TABLE messages
    ALTER COLUMN embedding TYPE vector;

-- +goose Down
-- vector(768) refuses any other length, so vectors of another size are
-- cleared first. The worker embeds those rows again.
UPDATE messages
SET embedding       = NULL,
    embedding_model = NULL,
    embedding_at    = NULL
WHERE embedding IS NOT NULL
  AND vector_dims(embedding) <> 768;

ALTER TABLE messages
    ALTER COLUMN embedding TYPE vector(768);

CREATE INDEX messages_embedding_hnsw
    ON messages USING hnsw (embedding vector_cosine_ops)
    WHERE embedding IS NOT NULL;
