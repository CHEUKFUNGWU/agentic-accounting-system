-- 0010 backs the BL-36 voucher numbering with the database (REQ-0035 review
-- P1-6, SRC-0033): a voucher number is unique per entity. The number format
-- JV-<period>-<sequence> (JV-2026-10-0001) carries the period, so the index
-- spans every period. Numbers issued before 0010 in the year-only format
-- (JV-2026-0001) recur every month by design and stay as posted: posted
-- entries are never edited, so the index covers only the period format.

-- +goose Up
CREATE UNIQUE INDEX ux_journal_entries_entity_voucher_no
    ON journal_entries (entity_code, voucher_no)
    WHERE voucher_no LIKE 'JV-____-__-%';

-- +goose Down
DROP INDEX IF EXISTS ux_journal_entries_entity_voucher_no;
