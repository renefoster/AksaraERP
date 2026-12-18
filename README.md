# ERP Modular

Multi-tenant ERP: Go backend, PostgreSQL. API only. [Design](docs/ARCHITECTURE.md), [API](docs/API.md), [tech stack](docs/TECH-STACK.md).

Needs Go 1.27+, Podman and podman-compose.

```sh
podman-compose up -d            # PostgreSQL on 127.0.0.1:5435
cd backend
cp .env.example .env
set -a; . ./.env; set +a
go run ./cmd/erp migrate
go test ./...                   # wipes and rebuilds the erp_test database
go run ./cmd/erp create-tenant -slug demo -name Demo -owner-email you@example.com -owner-name You
go run ./cmd/erp serve          # http://127.0.0.1:8080/healthz
```
