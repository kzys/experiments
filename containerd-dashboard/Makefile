# What CI runs. Go tracks what needs rebuilding, so every target is phony.
.PHONY: all test vet fmt-check fmt

all: fmt-check vet test

test:
	go test ./...

vet:
	go vet ./...

fmt-check:
	@files=$$(gofmt -l .); if [ -n "$$files" ]; then echo "not formatted:" $$files; exit 1; fi

fmt:
	gofmt -w .
