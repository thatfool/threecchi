# threecchi developer tasks. Unit tests run with plain `go test`; the
# clienttest targets drive real clients through podman (phase 8).

.PHONY: test race vet build clienttest clienttest-aws clienttest-tofu clienttest-rclone clienttest-boto3 clienttest-curl clienttest-up clienttest-down

test:
	go test ./...

coverage:
	go test -coverpkg=./... -coverprofile=./.coverage.out ./...
	go tool cover -func=./.coverage.out

# Concurrency check: the suite under the race detector, with the concurrency
# scenarios repeated to shake out probabilistic races and lock violations.
race:
	go test -race -count=5 ./...

statictest:
	go vet ./...
	staticcheck ./...

build:
	go build -o threecchi ./cmd/threecchi

# Full container-based client run: bring up, run the aws cli suite, tear down.
clienttest:
	-@./clienttest/run.sh
	@./clienttest/down.sh

# Run only the aws cli suite
clienttest-aws:
	@./clienttest/up.sh
	-@./clienttest/aws.sh
	@./clienttest/down.sh

# Run only the OpenTofu suite
clienttest-tofu:
	@./clienttest/up.sh
	-@./clienttest/tofu.sh
	@./clienttest/down.sh

# Run only the rclone suite
clienttest-rclone:
	@./clienttest/up.sh
	-@./clienttest/rclone.sh
	@./clienttest/down.sh

# Run only the boto3 suite
clienttest-boto3:
	@./clienttest/up.sh
	-@./clienttest/boto3.sh
	@./clienttest/down.sh

# Run only the curl (raw HTTP) suite
clienttest-curl:
	@./clienttest/up.sh
	-@./clienttest/curl.sh
	@./clienttest/down.sh

# Bring the harness up and leave it running for manual exploration.
clienttest-up:
	@./clienttest/up.sh

clienttest-down:
	@./clienttest/down.sh
