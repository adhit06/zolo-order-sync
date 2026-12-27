# AI usage

Notes are added per slice while working, not reconstructed at the end.

## Planning
- Claude (desktop chat) drafted a first design; Claude Code checked it against the exercise README.
- Errors found in that draft: a poison job that kills its worker would loop forever; an
  `erp_reference` check cannot prevent duplicates after a timeout; `erp_reference` was already in
  the first migration, leaving nothing to migrate online.

## Slice 1: skeleton, migrations, compose
- Claude Code wrote the code and added MOCK_DEDUP to the mock ERP.
- Checked: go vet, go build, API plus two workers starting together on a temporary Postgres.
- Verified later with podman: compose up from a clean copy (API, 2 workers), 12 mock ERP tests on Node 24.
- Review pass fixed: API stop grace period, ports bound to localhost, HTTP server timeouts, request log, mock dedup docs and tests.
- Restructured into a lean clean architecture (adapter, platform; domain and usecase arrive with slice 2).
