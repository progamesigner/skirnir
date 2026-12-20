VERSION := $(shell cat VERSION)

.PHONY: build
build:
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=v$(VERSION)" -o dist/skirnir ./cmd/skirnir
