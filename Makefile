GO ?= go
VERSION ?= 0.1.0

.PHONY: all build test deb pkg clean
all: build

build:
	mkdir -p dist
	$(GO) build -trimpath -o dist/machine .

test:
	$(GO) test ./...

deb:
	GO="$(GO)" VERSION="$(VERSION)" sh packaging/build.sh deb

pkg:
	GO="$(GO)" VERSION="$(VERSION)" sh packaging/build.sh pkg

clean:
	rm -rf dist
