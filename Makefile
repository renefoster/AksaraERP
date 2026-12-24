.PHONY: db-up db-down build vet test

db-up:
	podman-compose up -d

db-down:
	podman-compose down

build:
	cd backend && go build ./...

vet:
	cd backend && go vet ./...

test:
	cd backend && go test -race ./...
