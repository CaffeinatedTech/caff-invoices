# caff-invoices — build targets.
#
# `make test` and `make vet` must work offline. The Tailwind CLI is only needed
# by `make css`; the generated web/static/app.css is committed, so a clone
# builds and runs without it.

BINARY  := caff-invoices
CMD     := ./cmd/caff-invoices
VERSION ?= dev
LDFLAGS := -s -w -X main.version=$(VERSION)

TAILWIND ?= tailwindcss

.PHONY: build test vet fmt fmt-check css run clean check

## build: compile the single binary
build:
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o $(BINARY) $(CMD)

## test: run the whole test suite offline
test:
	go test ./...

## vet: go vet across all packages
vet:
	go vet ./...

## fmt: rewrite files with gofmt
fmt:
	gofmt -w .

## fmt-check: fail if any file is not gofmt-clean
fmt-check:
	@out="$$(gofmt -l .)"; \
	if [ -n "$$out" ]; then echo "not gofmt-clean:"; echo "$$out"; exit 1; fi

## css: rebuild web/static/app.css from web/input.css
css:
	$(TAILWIND) -i web/input.css -o web/static/app.css --minify

## run: start the server with the current environment
run:
	go run $(CMD) serve

## check: everything CI must pass
check: fmt-check vet test

## clean: remove build output
clean:
	rm -f $(BINARY)
