# threecchi developer tasks. Unit tests run with plain `go test`; the
# clienttest targets drive real clients through podman (phase 8).

.PHONY: test vet build clienttest clienttest-up clienttest-down

test:
	go test ./...

vet:
	go vet ./...

build:
	go build -o threecchi .

# Full container-based client run: bring up, run the aws cli suite, tear down.
clienttest:
	./clienttest/run.sh

# Bring the harness up and leave it running for manual exploration.
clienttest-up:
	./clienttest/up.sh

clienttest-down:
	./clienttest/down.sh
