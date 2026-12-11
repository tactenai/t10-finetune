.PHONY: build test lint seed image image-test ontology
build:
	go build -o bin/ft ./cmd/ft
test:
	go test ./...
lint:
	go vet ./...
seed: build
	./scripts/seed-demo.sh

# The t10 module image (docs/t10-module.md).
IMAGE ?= t10-tune:dev
image:
	docker build -t $(IMAGE) .

# The module's unit gate, as a t10 project runs it for a module built in the project: the
# image's test stage (gofmt, vet, every package's tests) beside a throwaway Postgres 17, with
# TEST_DATABASE_URL set, so the store's tests also run on Postgres. The Postgres container is
# started with --rm, so stopping it removes it.
TEST_NET := t10-tune-image-test
image-test:
	@docker build -q --target test -t $(IMAGE)-test . >/dev/null
	@docker network create $(TEST_NET) >/dev/null
	@docker run -d --rm --name $(TEST_NET)-pg --network $(TEST_NET) -e POSTGRES_PASSWORD=test -e POSTGRES_DB=tune_test postgres:17-alpine >/dev/null
	@for i in $$(seq 1 30); do docker exec $(TEST_NET)-pg pg_isready -U postgres -d tune_test >/dev/null 2>&1 && break; sleep 1; done
	@docker run --rm --network $(TEST_NET) -e TEST_DATABASE_URL="postgres://postgres:test@$(TEST_NET)-pg:5432/tune_test?sslmode=disable" $(IMAGE)-test; \
	s=$$?; docker stop $(TEST_NET)-pg >/dev/null; docker network rm $(TEST_NET) >/dev/null; exit $$s

# Write module/ontology.json again from the code (after changing an object or action type).
ontology:
	UPDATE_ONTOLOGY=1 go test ./internal/tunemodule -run TestOntologyIsPinned -count=1
