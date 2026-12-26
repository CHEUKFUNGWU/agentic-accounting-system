-- 0011 backs the hash chain with the database (REQ-0035 review P2-15): two
-- sealed entries of one entity cannot hold the same chain position. The
-- allocator serializes postings under the entity lock; this index makes a
-- duplicate block a constraint violation instead of a silent fork. Drafts
-- carry no hash and stay outside the index.

-- +goose Up
CREATE UNIQUE INDEX ux_journal_entries_entity_block_index
    ON journal_entries (entity_code, block_index)
    WHERE entry_hash IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS ux_journal_entries_entity_block_index;
