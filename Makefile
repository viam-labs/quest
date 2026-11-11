MODULE_BINARY := bin/quest
GO_SRC := $(shell find . -name '*.go')

$(MODULE_BINARY): Makefile go.mod $(GO_SRC)
	GOOS=$(VIAM_BUILD_OS) GOARCH=$(VIAM_BUILD_ARCH) go build -o $(MODULE_BINARY) ./cmd/module

lint:
	gofmt -s -w .

test:
	go test -race ./...

module.tar.gz: meta.json $(MODULE_BINARY)
	tar czf $@ meta.json $(MODULE_BINARY)

setup:
	go mod tidy

.PHONY: lint test setup
