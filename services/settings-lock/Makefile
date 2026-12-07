# settings-lock: built on the Mac (linux/arm64), pushed to the Pi's registry.
# Deploy: set the printed sha tag in the media server stacks on the Pi, then
# `docker compose up -d`.

REGISTRY_URL ?= 192.168.0.110:5000
IMAGE        := $(REGISTRY_URL)/settings-lock
GIT_SHA      := $(shell git rev-parse --short=7 HEAD 2>/dev/null)

.PHONY: test release-sha

test:
	go vet ./...
	go test ./...

# Immutable <sha> tag plus latest. Refuses a dirty tree so the tag matches
# the code.
release-sha:
	@if [ -n "$$(git status --porcelain -- .)" ]; then echo "Error: uncommitted changes in services/settings-lock"; exit 1; fi
	docker buildx build --platform linux/arm64 -t $(IMAGE):$(GIT_SHA) -t $(IMAGE):latest --push .
	@echo "--> Pushed $(IMAGE):$(GIT_SHA)"
