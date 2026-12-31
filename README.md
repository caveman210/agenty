# Agenty

Agenty is a Go incident-triage and lifecycle service built as a learning DevOps project. It currently uses only the Go standard library (`go 1.26.7`, zero external dependencies) and exposes Prometheus-format metrics.

## Current capabilities (Slice 1 – Incident Core)

- **Stateless triage endpoint:** `POST /api/v1/incidents/triage` classifies log text using 3 deterministic rules (`SEV-1` for `FATAL`/`OOM`/`PANIC`, `SEV-2` for `TIMEOUT`/`504`/`DEADLOCK`, `SEV-3` fallback).
- **Incident lifecycle:** `open -> acknowledged -> investigating -> resolved -> closed`, with controlled reopen (`resolved`/`closed -> open`, requiring a non-empty `note`).
- **Multi-role participants (tracking only):** Incidents can attach humans, AI agents, or service accounts as `assignee` (max one active, kept in sync with `Incident.Assignee`), `co-programmer`, `evaluator`, `maintainer`, or `reporter`.
- **Append-only audit trail:** Every create, assign, participant change, and state transition records an immutable audit entry atomically via `Store.WithTx`.
- **Portable storage interface:** `internal/incident.Store` defines CRUD methods + `WithTx` (with `context.Context`); business rules live in `internal/incident.Service`. Supports `MemoryStore` (default) and `SQLiteStore` (`modernc.org/sqlite`).
- **Actuator & metrics endpoints:**
  - `GET /actuator/health`
  - `GET /actuator/info`
  - `GET /actuator/prometheus` (`agenty_incident_triage_latency_seconds`, `agenty_incident_classified_total`)

## API endpoints

| Method | Path | Purpose |
| --- | --- | --- |
| `POST` | `/api/v1/incidents/triage` | Classify raw log text without creating an incident |
| `POST` | `/api/v1/incidents` | Create an incident (auto-classifies if `logs` is provided) |
| `GET` | `/api/v1/incidents` | List incidents (optional `?state=` and `?service=` filters) |
| `GET` | `/api/v1/incidents/{id}` | Get a single incident |
| `POST` | `/api/v1/incidents/{id}/assign` | Assign an incident (`assignee`, optional `actor`, `note`) |
| `POST` | `/api/v1/incidents/{id}/acknowledge` | Transition to `acknowledged` |
| `POST` | `/api/v1/incidents/{id}/investigate` | Transition to `investigating` |
| `POST` | `/api/v1/incidents/{id}/resolve` | Transition to `resolved` (sets `resolvedAt`) |
| `POST` | `/api/v1/incidents/{id}/close` | Transition to `closed` |
| `POST` | `/api/v1/incidents/{id}/reopen` | Transition back to `open` (requires non-empty `note`) |
| `GET` | `/api/v1/incidents/{id}/audit` | List append-only audit entries for an incident |
| `POST` | `/api/v1/incidents/{id}/participants` | Add a participant (`identity`, `role`, optional `actor`, `note`) |
| `GET` | `/api/v1/incidents/{id}/participants` | List active participants on an incident |
| `DELETE` | `/api/v1/incidents/{id}/participants/{participantID}` | Remove a participant (optional `?actor=&note=` query params) |

## Run & test

```sh
# Enter dev environment (or use `nix shell nixpkgs#go`)
AGENTY_STORE=memory go run ./cmd/agenty                               # default (in-memory)
AGENTY_STORE=sqlite AGENTY_SQLITE_PATH=agenty.db go run ./cmd/agenty  # persistent SQLite
go test -race -v ./...
go vet ./...
```

Configuration:
- `AGENTY_STORE`: storage backend selector (`memory` default, or `sqlite`; unknown values fail startup).
- `AGENTY_SQLITE_PATH`: path to the SQLite database file when `AGENTY_STORE=sqlite` (default: `agenty.db`).
- `DEBUG`: any non-empty value enables debug logging.

[prometheus.yml](prometheus.yml) scrapes `host.containers.internal:8080/actuator/prometheus` every 5 seconds for running Prometheus alongside Agenty in Podman.

## Current limitations

- **Memory default:** Data is lost on restart unless `AGENTY_STORE=sqlite` is set (Postgres/other adapters are not implemented yet).
- **Unauthenticated:** All endpoints are open; `actor` is caller-supplied until auth is implemented.
- **Deterministic 3-rule classifier:** No webhooks, GitHub integration, on-call scheduling, notifications, UI, or AI analysis yet.
- **No automated remediation:** Recommendations are text only; nothing is executed.
