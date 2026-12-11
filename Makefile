BINARY  := aws-use
VERSION := $(shell cat VERSION)
PKG     := github.com/dbaggott/aws-use/internal/cli
LDFLAGS := -s -w -X $(PKG).Version=$(VERSION)
PREFIX  ?= $(HOME)/.local

.PHONY: build install uninstall test vulncheck lint shellcheck shelltest fmt clean help

help:
	@echo "Targets: build install uninstall test vulncheck lint shellcheck shelltest fmt clean"
	@echo "  install honors PREFIX (default: $(HOME)/.local) -> PREFIX/bin/$(BINARY)"

build:
	go build -ldflags '$(LDFLAGS)' -o $(BINARY) .

install: build
	@install -d "$(PREFIX)/bin"
	@install -m 0755 $(BINARY) "$(PREFIX)/bin/$(BINARY)"
	@echo "Installed $(PREFIX)/bin/$(BINARY)"

uninstall:
	@rm -f "$(PREFIX)/bin/$(BINARY)"
	@echo "Removed $(PREFIX)/bin/$(BINARY)"

test:
	go test -race -cover ./...

# Reports only vulnerabilities the code can reach, in the stdlib of the Go
# running it — CI runs it on the same Go the release builds with.
vulncheck:
	go tool govulncheck ./...

lint:
	golangci-lint run ./...
	@test -z "$$(gofmt -l .)" || { echo "gofmt needed:"; gofmt -l .; exit 1; }

# Lint the shell we ship: the test harness and the generated shellenv hook (the
# trickiest, generated shell code in the project).
shellcheck: build
	shellcheck test/shell_hook.sh test/install/tamper/curl test/install/old-gh/gh dev.sh install.sh
	shellcheck .github/release-lib.sh .github/release-plan.sh .github/changelog-check.sh .github/release-notes.sh .github/release-ci-commit.sh .github/release-ci-covered.sh .github/release-merge.sh .github/test-release-scripts.sh .github/release.conf
	./$(BINARY) shellenv | shellcheck -s bash -

# Exercise the shellenv hook under every shell we support (bash 3.2 + zsh).
shelltest: build
	bash test/shell_hook.sh ./$(BINARY)
	@if command -v zsh >/dev/null; then zsh test/shell_hook.sh ./$(BINARY); else echo "(zsh not present, skipping)"; fi

fmt:
	gofmt -w .

clean:
	rm -f $(BINARY)
	rm -rf dist
