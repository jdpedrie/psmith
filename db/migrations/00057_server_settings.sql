-- +goose Up
-- Values that belong to this psmithd install, not to a user. The first is
-- the host id ChatGPT sign-in asks for.
CREATE TABLE server_settings (
    key        text PRIMARY KEY,
    value      text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE server_settings;
