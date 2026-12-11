# Tacten Tune's t10 module image: the t10-tune service (and, run as `t10-tune worker`, its job
# worker), with the module pack at /module. A t10 project builds it from modules/tune/src/, this
# repo's checkout, or pins the image CI publishes (docs/t10-module.md).
FROM golang:1.27.4-alpine AS build
WORKDIR /src
ENV CGO_ENABLED=0
# git lets go fetch a tag from its repository when Go's proxy hasn't got it yet; go.sum still
# pins every module's hash.
RUN apk add --no-cache git
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
	go build -trimpath -ldflags="-s -w" -o /out/t10-tune ./cmd/t10-tune

# `make test MODULE=tune` builds this stage, then runs it beside a throwaway Postgres with
# TEST_DATABASE_URL set (the label says it's to be run). Building it checks gofmt and vet and
# compiles each package's tests; python3 runs the River adapter's tests against its mocked
# client. The run prints what didn't pass and how many tests skipped.
FROM build AS test
LABEL t10.test=run
RUN apk add --no-cache python3
RUN test -z "$(gofmt -l .)" || { echo "not gofmt'd:"; gofmt -l .; exit 1; }
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
	go vet ./... && \
	go list -f '{{if or .TestGoFiles .XTestGoFiles}}{{.Dir}}{{end}}' ./... >/tests && \
	while read -r dir; do go test -c -o "$dir/.t10.test" "$dir" || exit 1; done </tests
COPY <<'SCRIPT' /usr/local/bin/t10-test
#!/bin/sh
s=0 skipped=0
while read -r dir; do
	if (cd "$dir" && ./.t10.test -test.v >/tmp/out 2>&1); then r=ok; else r=FAIL; s=1; fi
	grep -vE '^(=== (RUN|PAUSE|CONT)|[[:space:]]*--- PASS|PASS$)' /tmp/out
	skipped=$((skipped + $(grep -cE '^[[:space:]]*--- SKIP' /tmp/out)))
	echo "$r	.${dir#/src}"
done </tests
echo "$skipped skipped"
exit $s
SCRIPT
RUN chmod +x /usr/local/bin/t10-test
CMD ["t10-test"]

# River's client for the worker, in a virtualenv of its own. Debian, not Alpine: river-client
# has wheels for glibc only, and on musl it builds from source with Rust.
FROM python:3.12-slim AS river
ARG RIVER_CLIENT_VERSION=0.24.0
RUN python -m venv /opt/river && \
	/opt/river/bin/pip install --no-cache-dir "river-client==${RIVER_CLIENT_VERSION}"

FROM python:3.12-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates tzdata wget && rm -rf /var/lib/apt/lists/*
COPY --from=river /opt/river /opt/river
COPY --from=build /out/t10-tune /usr/local/bin/t10-tune
# The module pack: how a project plugs this module into the foundation.
COPY module/ /module/
# The artifact volume (dataset versions, runs, the registry); a project mounts a volume here.
RUN mkdir -p /var/lib/t10-tune && chown 65534:65534 /var/lib/t10-tune
# Models go through the foundation's gateway unless FT_LLM_BASE_URL and FT_LLM_API_KEY name a direct endpoint.
ENV FT_RIVER_PYTHON=/opt/river/bin/python PYTHONDONTWRITEBYTECODE=1 TUNE_ARTIFACT_ROOT=/var/lib/t10-tune \
	TUNE_LLM_URL=http://ai-gateway-llm:18080/v1
USER 65534:65534
EXPOSE 18120
ENTRYPOINT ["/usr/local/bin/t10-tune"]
