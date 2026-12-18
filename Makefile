.PHONY: proto test build up down

proto:
	PATH="$$PATH:$$(go env GOPATH)/bin" protoc -I api/proto \
		--go_out=gen --go_opt=paths=source_relative \
		--go-grpc_out=gen --go-grpc_opt=paths=source_relative \
		api/proto/flight/v1/flight.proto

test:
	go test -race ./...

build:
	go build ./...

up:
	docker compose up --build

down:
	docker compose down -v
