-- +goose Up
-- The message's age (later assistant replies on its branch) at the last
-- send that stripped its expired blocks. Null means nothing is stripped.
-- History assembly drops every block whose lifetime is below this, so two
-- sends in a row build the same bytes. See docs/design/expiring-blocks.md.
ALTER TABLE messages ADD COLUMN blocks_stripped_age INTEGER;

-- +goose Down
ALTER TABLE messages DROP COLUMN blocks_stripped_age;
