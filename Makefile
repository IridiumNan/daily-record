.PHONY: run build test race vet fmt

run:
	go run .

build:
	go build -o daily-record .

test:
	go test ./...

race:
	go test -race ./...

vet:
	go vet ./...

fmt:
	gofmt -w .
