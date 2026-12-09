MODULES := ./core/... ./enterprise/... ./tools/boundarycheck/...

.PHONY: all boundary vet unit integration lock-recovery core-standalone test
all: boundary vet test

boundary:
	go run ./tools/boundarycheck .

vet:
	go vet $(MODULES)
	test -z "$$(gofmt -l core enterprise tools)"

unit:
	go test -race -count=1 $(MODULES)

integration:
	go test -race -count=1 -tags integration $(MODULES)

lock-recovery:
	go test -race -count=1 -tags lockrecovery ./core/pkg/lock/... ./core/pkg/lease/... ./core/pkg/tfapply/... ./core/pkg/preflight/...

# Core must build and pass with no workspace, i.e. no access to enterprise.
core-standalone:
	cd core && GOWORK=off go test -race -count=1 ./...

test: unit integration lock-recovery core-standalone
