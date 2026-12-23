# Build and development targets. `make push` builds the image on the build host
# and pushes it; nothing here deploys. Deployment is described in deploy/README.md.

# Versions are the UTC build time, YYYY.MM.DD-HHMM (for example 2026.12.21-1700).
# They sort in build order and need no git tag. Set once per make run, so the
# binary, the image tag and the labels always agree. Override: make push VERSION=...
ifndef VERSION
VERSION := $(shell date -u +%Y.%m.%d-%H%M)
endif
REVISION := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)$(shell test -z "$$(git status --porcelain 2>/dev/null)" || echo -dirty)

IMAGE    ?= danotchuuy/radio
PLATFORM ?= linux/amd64
# Docker context of the machine that builds images (docker context ls). The
# build context is sent there over ssh; registry credentials stay on this machine.
BUILD_CONTEXT ?= casp-build-01
DOCKER_BUILD   = docker --context $(BUILD_CONTEXT)
BIN     ?= bin/radio
GOFLAGS_BUILD = -trimpath -ldflags "-s -w -X main.version=$(VERSION)"

DEV_DB_NAME  ?= radio-pg
DEV_DB_PORT  ?= 54329
DEV_DB_IMAGE ?= postgres:17

SQLC_DIRS = $(patsubst %/sqlc.yaml,%,$(wildcard internal/*/sqlc.yaml))

.PHONY: help build test vet web web-test sqlc sqlc-diff dev-db run image push lyrics-image push-lyrics lyrics-macos version clean

help:
	@echo "build     front end + static binary at $(BIN)"
	@echo "test      go vet and go test (RADIO_TEST_PG or the $(DEV_DB_NAME) container for database tests)"
	@echo "web       build the front end into web/dist"
	@echo "sqlc      sqlc generate in every internal/*/ with a sqlc.yaml"
	@echo "dev-db    start the local $(DEV_DB_NAME) PostgreSQL container"
	@echo "run       run the binary locally with settings from .env"
	@echo "version   print the version this run would build"
	@echo "image     build $(IMAGE):<version> on the $(BUILD_CONTEXT) build host (not pushed)"
	@echo "push      image, then push <version> to the registry and move :latest to it (NO_LATEST=1 leaves :latest alone)"
	@echo "lyrics-image  build the lyrics service image <version>-lyrics"
	@echo "push-lyrics   lyrics-image, then push it and move :lyrics to it (NO_LATEST=1 leaves :lyrics alone)"
	@echo "lyrics-macos  the lyrics service for an Apple-silicon Mac: $(MACOS_BUNDLE) (see deploy/lyrics/macos)"

build: web
	CGO_ENABLED=0 go build $(GOFLAGS_BUILD) -o $(BIN) ./cmd/radio

vet:
	go vet ./...

test: vet
	go test ./...

web:
	cd web && npm ci && npm run build

web-test:
	cd web && npm test

sqlc:
	@set -e; for d in $(SQLC_DIRS); do echo "sqlc generate: $$d"; (cd $$d && sqlc generate); done

sqlc-diff:
	@set -e; for d in $(SQLC_DIRS); do echo "sqlc diff: $$d"; (cd $$d && sqlc diff); done

# The container from CLAUDE.md. Starts it if it exists, creates it otherwise.
dev-db:
	@if docker inspect $(DEV_DB_NAME) >/dev/null 2>&1; then \
		docker start $(DEV_DB_NAME) >/dev/null && echo "$(DEV_DB_NAME) is running"; \
	else \
		docker run -d --name $(DEV_DB_NAME) -e POSTGRES_PASSWORD=postgres \
			-p 127.0.0.1:$(DEV_DB_PORT):5432 $(DEV_DB_IMAGE); \
	fi
	@echo "DATABASE_URL=postgres://postgres:postgres@127.0.0.1:$(DEV_DB_PORT)/postgres?sslmode=disable"

run:
	@test -f .env || { echo "no .env: copy .env.example to .env and edit it"; exit 1; }
	set -a; . ./.env; set +a; go run ./cmd/radio $(ARGS)

version:
	@echo $(VERSION)

image:
	@$(DOCKER_BUILD) info >/dev/null 2>&1 || { echo "cannot reach the docker context '$(BUILD_CONTEXT)' (docker context ls)"; exit 1; }
	$(DOCKER_BUILD) buildx build --platform $(PLATFORM) \
		--build-arg VERSION=$(VERSION) \
		--label org.opencontainers.image.version=$(VERSION) \
		--label org.opencontainers.image.revision=$(REVISION) \
		--label org.opencontainers.image.created=$(shell date -u +%Y-%m-%dT%H:%M:%SZ) \
		--label org.opencontainers.image.licenses=AGPL-3.0-only \
		--tag $(IMAGE):$(VERSION) --load .

# Refuses to overwrite a version that is already in the registry. Every push
# also moves :latest to the new version, unless NO_LATEST is set.
push: image
	@! $(DOCKER_BUILD) manifest inspect $(IMAGE):$(VERSION) >/dev/null 2>&1 || { echo "$(IMAGE):$(VERSION) is already in the registry; wait a minute or set VERSION"; exit 1; }
	$(DOCKER_BUILD) push $(IMAGE):$(VERSION)
	@if [ -z "$(NO_LATEST)" ]; then \
		$(DOCKER_BUILD) tag $(IMAGE):$(VERSION) $(IMAGE):latest && $(DOCKER_BUILD) push $(IMAGE):latest; \
	else echo ":latest left alone (NO_LATEST is set)"; fi
	@echo "pushed $(IMAGE):$(VERSION) (revision $(REVISION))"

# The lyrics service (radio -mode=lyrics) for a faster machine; the default
# image already runs it on a CPU too. Same repository, tagged
# <version>-lyrics; :lyrics follows the newest.
lyrics-image:
	@$(DOCKER_BUILD) info >/dev/null 2>&1 || { echo "cannot reach the docker context '$(BUILD_CONTEXT)' (docker context ls)"; exit 1; }
	$(DOCKER_BUILD) buildx build --platform $(PLATFORM) --target lyrics \
		--build-arg VERSION=$(VERSION) \
		--label org.opencontainers.image.version=$(VERSION) \
		--label org.opencontainers.image.revision=$(REVISION) \
		--label org.opencontainers.image.created=$(shell date -u +%Y-%m-%dT%H:%M:%SZ) \
		--label org.opencontainers.image.licenses=AGPL-3.0-only \
		--tag $(IMAGE):$(VERSION)-lyrics --load .

push-lyrics: lyrics-image
	@! $(DOCKER_BUILD) manifest inspect $(IMAGE):$(VERSION)-lyrics >/dev/null 2>&1 || { echo "$(IMAGE):$(VERSION)-lyrics is already in the registry; set VERSION"; exit 1; }
	$(DOCKER_BUILD) push $(IMAGE):$(VERSION)-lyrics
	@if [ -z "$(NO_LATEST)" ]; then \
		$(DOCKER_BUILD) tag $(IMAGE):$(VERSION)-lyrics $(IMAGE):lyrics && $(DOCKER_BUILD) push $(IMAGE):lyrics; \
	else echo ":lyrics left alone (NO_LATEST is set)"; fi
	@echo "pushed $(IMAGE):$(VERSION)-lyrics (revision $(REVISION))"

# The lyrics service as a native Mac program, so whisper can use the GPU
# (containers on a Mac cannot). Cross-compiled here without cgo; the Go linker
# signs it ad hoc, which Apple silicon requires. Copy the bundle to the Mac and
# run its install script (deploy/lyrics/macos/README.md).
MACOS_BUNDLE ?= bin/radio-lyrics-macos-$(VERSION).tar.gz
lyrics-macos:
	@rm -rf bin/radio-lyrics-macos && mkdir -p bin/radio-lyrics-macos/bin
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build $(GOFLAGS_BUILD) -o bin/radio-lyrics-macos/bin/radio ./cmd/radio
	cp deploy/lyrics/macos/install.sh deploy/lyrics/macos/uninstall.sh deploy/lyrics/macos/README.md bin/radio-lyrics-macos/
	cp deploy/lyrics/macos/run deploy/lyrics/macos/separate bin/radio-lyrics-macos/bin/
	echo "$(VERSION) $(REVISION)" > bin/radio-lyrics-macos/VERSION
	tar -C bin -czf $(MACOS_BUNDLE) radio-lyrics-macos
	@rm -rf bin/radio-lyrics-macos
	@echo "built $(MACOS_BUNDLE) ($(VERSION), revision $(REVISION))"

clean:
	rm -rf bin web/dist
