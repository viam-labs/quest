GO_BUILD_ENV   := CGO_ENABLED=0 GOOS=$(VIAM_BUILD_OS) GOARCH=$(VIAM_BUILD_ARCH)
GO_BUILD_FLAGS := -tags no_cgo -ldflags "-s -w"
MODULE_BINARY  := bin/quest

$(MODULE_BINARY): bin *.go cmd/module/*.go go.mod meta.json
	$(GO_BUILD_ENV) go build $(GO_BUILD_FLAGS) -o $(MODULE_BINARY) cmd/module/cmd.go

# tests run on the host, not the cross-compile target
test:
	go test -race ./...

lint:
	gofmt -w -s .

update:
	go get go.viam.com/rdk@latest
	go mod tidy

module: $(MODULE_BINARY) test
	tar czf module.tar.gz $(MODULE_BINARY) meta.json

bin:
	-mkdir bin

setup:
	go mod download

.PHONY: test lint update module setup
