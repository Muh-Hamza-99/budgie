BINARY := budgie
GOFLAGS := -trimpath
LDFLAGS := -s -w

.PHONY: build test test-race bench clean

build:
	CGO_ENABLED=0 go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/budgie

test:
	CGO_ENABLED=0 go test ./...

test-race:
	go test -race -short ./...

bench:
	CGO_ENABLED=0 go test -v -run "TestFTS5LatencyAt50KMessages|TestColdCLILatencyAndDaemonRSS" ./internal/store/... ./internal/cli/...

clean:
	rm -f $(BINARY)
