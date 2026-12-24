<picture>
  <source media="(prefers-color-scheme: dark)" srcset="logo/dark-mode-trimmed.png">
  <img src="logo/light-mode-trimmed.png" alt="AksaraERP, modular enterprise suite" width="420">
</picture>

# AksaraERP

Multi-tenant ERP: Go backend, PostgreSQL. API only. [Design](docs/ARCHITECTURE.md), [API](docs/API.md), [accounting](docs/ACCOUNTING.md), [tech stack](docs/TECH-STACK.md).

Needs Go 1.27.5 or newer (`backend/go.mod` pins `go 1.27.5`; an older Go tries to download that toolchain and fails offline), Podman and podman-compose.

```sh
podman-compose up -d            # PostgreSQL on 127.0.0.1:5435
cd backend
cp .env.example .env
sed -i "s|^DATA_KEY=.*|DATA_KEY=$(openssl rand -base64 32)|" .env
set -a; . ./.env; set +a
go run ./cmd/erp migrate
go test ./...                   # wipes and rebuilds the erp_test database
go run ./cmd/erp create-tenant -slug demo -name Demo -owner-email you@example.com -owner-name You
go run ./cmd/erp serve          # http://127.0.0.1:8080/healthz
```

Backups and restores: [docs/BACKUP.md](docs/BACKUP.md). Replacing `DATA_KEY`:
[docs/KEY-ROTATION.md](docs/KEY-ROTATION.md).

## CI

GitHub Actions runs on every pull request and branch push. It uses the Go
version pinned in `backend/go.mod`, caches modules, and runs `go build ./...`,
`go vet ./...`, and `go test -race ./...` against PostgreSQL 16 initialized with
`backend/dev/init.sql`, then `govulncheck`. The `backend` check is required on `main`.

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md). Only the owner merges pull requests.

## Maintaining with AI

For repository conventions, implementation patterns, verification commands and
safe change boundaries, read [AGENTS.md](AGENTS.md) and
[docs/AI-MAINTENANCE.md](docs/AI-MAINTENANCE.md).
