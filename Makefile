VERSION ?= dev
export VERSION
.PHONY: web build demo test release
web:
	cd web && npm ci && npm run build
build: web
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/rackpilot ./cmd/controller
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/rackpilot-agent ./cmd/agent
	CGO_ENABLED=0 go build -trimpath -o bin/rackpilot-nut-helper ./cmd/nut-helper
demo: build
	@dir=$$(mktemp -d) || exit 1; trap 'rm -rf "$$dir"' EXIT; bin/rackpilot -data "$$dir" -demo -listen 127.0.0.1:8787
test: web
	go vet ./...
	go test ./...
	shellcheck packaging/*.sh packaging/vmtest/*.sh internal/fleet/install/unix.sh
	python3 -B -m unittest discover -s tests -p '*_test.py'
	bash packaging/test.sh
release: web
	bash packaging/release.sh
