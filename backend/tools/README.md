# Fixture generators (historical)

The `gen_*.py` scripts generated `../fixtures/` from the Python reference implementation during REQ-0035 ([ADR-0002 D3](../../03-planning/adr-0002-backend-golang-migration.md)). The reference was deleted at the P6 cutover on 2026-12-25, so these scripts no longer run from this tree. They stay because they document how each fixture was produced, including the REST normalization rules R1–R11 that `internal/api/apitest/normalize.go` mirrors.

To rerun one, check out the last commit that has both trees (`94365a8`, the P6 evidence merge) and follow the script's docstring there. Paths in the scripts (`backend/`, `backend-go/`) are the paths of that commit.

The fixtures are now this backend's golden baseline. Change a recorded output only with a reviewed reason: a registered divergence in `../fixtures/divergences.yaml`, or an owner decision recorded in `01-inputs/`.
