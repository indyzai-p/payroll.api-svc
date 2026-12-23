# Payroll API (Go 1.26, module `indyzai/payroll`)

- `cmd/payroll-api-svc` · `internal/httpapi` (routes, auth) · `internal/workspace` (domain rules, reads, encrypted store on MySQL, PostgreSQL or Oracle).
- The rules mirror the UI engine (`../payroll.payroll-ui/src/lib/demo`). Change both; `parity_test.go` compares Go with a recording of the UI (`testdata/parity.json`). `testdata/seed.json` (tests only) is the UI fixtures' `seedState()` as JSON; the service ships no sample data.
- Tax and payroll rates are data (`engine.go` only evaluates): defaults in `pay_rules` (seeded by db-svc), test copy in `testdata/rules` (= the UI's `src/test/rules`). Change all three together.
- `internal/workspace/access.go` (who sees and changes what, from the auth org tree) is server-only. A new command must be classed there.
- No database credentials or schema here: the database (`PAYROLL_DB`) is reached through `indyzai.db-svc` (module `payroll`, `migrations/<engine>/payroll` there). Keep SQL portable; `Engine.Bind` rewrites placeholders.
- `internal/platform/dbsvc` is a copy made by db-svc's `scripts/sync-client.sh`; `internal/platform/authsvc` is generated from auth-svc's `session.proto` and `orgtree.proto`. Don't edit either.
- Fast check: `go build ./... && go vet ./... && go test ./...`. Run: `make up` (Podman). Never read or print `.env`.

- Staff events from POS: `internal/events` (AMQP) stores them, `internal/workspace/inbox.go` applies them once. The message is shared with pos.api-svc `internal/platform/hrevents`: change both together.
