-- 0012 holds agents' proposed resolutions for the human exception queue
-- (REQ-0035 review P2-22, SRC-0033). Only a person closes an exception; an
-- agent's resolve_exception records its proposed note here and the
-- exception stays OPEN until a person confirms it. One proposal per
-- exception: a later proposal replaces the earlier one.

-- +goose Up
CREATE TABLE exception_proposals (
    exception_id VARCHAR(64) NOT NULL,
    proposed_by_principal_key VARCHAR(64) NOT NULL,
    proposed_by_position VARCHAR(32) NOT NULL,
    note TEXT NOT NULL,
    proposed_at TIMESTAMP WITH TIME ZONE NOT NULL,
    PRIMARY KEY (exception_id)
);

-- +goose Down
DROP TABLE IF EXISTS exception_proposals;
