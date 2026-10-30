VERSION ?= 0.3.0-dev
LDFLAGS := -s -w -X main.version=$(VERSION)
TARGETS := darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 linux/arm windows/amd64

.PHONY: build test dist clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/printagent ./cmd/printagent

test:
	go vet ./...
	go test ./...

# GOARM=6: the 32-bit ARM binary runs on every Raspberry Pi, the first one and the Zero (ARMv6)
# included, and on ARMv7.
dist:
	@for t in $(TARGETS); do \
		os=$${t%/*}; arch=$${t#*/}; ext=""; [ $$os = windows ] && ext=".exe"; \
		echo "dist/printagent-$$os-$$arch$$ext"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch GOARM=6 go build -trimpath -ldflags "$(LDFLAGS)" \
			-o dist/printagent-$$os-$$arch$$ext ./cmd/printagent || exit 1; \
	done

clean:
	rm -rf dist
