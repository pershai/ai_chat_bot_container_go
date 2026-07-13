.PHONY: build run test lint tidy docker up down fmt

build:
	go build -o bin/server ./cmd/server

run:
	go run ./cmd/server

test:
	go test ./...

lint:
	golangci-lint run

tidy:
	go mod tidy

fmt:
	gofmt -w .
	goimports -w .

docker:
	docker build -t ai-chat-bot .

up:
	docker compose up --build

down:
	docker compose down
