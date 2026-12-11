---
title: Testing Guide
audience: public
status: active
owner: mesut
updated: 2026-09-25
lang: en
---

# Testing Guide

## Prerequisites

The project uses cgo bindings to ImageMagick, so `go test` needs cgo +
ImageMagick + pkg-config. Tests that need infrastructure (MinIO/Redis/AWS) skip
cleanly when it is absent; start MinIO/Redis first to exercise them:

```bash
docker compose up -d minio redis
```

On macOS the build needs these environment variables (adjust paths to your
install):

```bash
export PKG_CONFIG_PATH="/opt/homebrew/opt/imagemagick/lib/pkgconfig"
export CGO_ENABLED=1
export CGO_CFLAGS_ALLOW='-Xpreprocessor'
```

## The CI pipeline, locally

`make ci` replays `.github/workflows/go.yml` in Docker, so it needs no cgo or
ImageMagick on the host: it builds the toolchain stage, runs `go vet` and
`go test ./...` inside it with per-package and total coverage, builds the runtime image, checks the ImageMagick
policy is active and that png, jpeg, webp, gif and tiff decode while PDF stays
blocked, scans the runtime image for libraries `ldd` cannot resolve, and builds
the hostwatch image. It then runs `make e2e`.

`make e2e` starts the image it built against its own MinIO and Redis, with
generated credentials and no AWS settings, and exercises the calls consumers
make: upload of each accepted image type plus pdf and heic (expecting exactly
201), byte-for-byte read back, resize by path and by query, `POST /resize`,
batch upload and batch delete, delete, and the refusals for `.php` and a missing
token. The script never reads `.env` (the makefile's `include .env` still
requires the file to exist) and removes its containers on exit. Needs Docker,
curl, openssl and python3; override the port with `E2E_PORT` (it also uses the
next two ports).

It then runs the contract probes in `scripts/e2e-probe.py`: about 190 requests
covering every endpoint except the AWS ones (which are probed only up to their
auth gate), on three api containers (the normal one, one with `RATE_LIMIT=5` and
`UPLOAD_RATE_LIMIT=3` on its own Redis database, one with every `DISABLE_*`
switch on). Each response is compared with its file in `scripts/e2e-golden/`:
the status line, every header except `Date`, and the body. Values that change
between runs are normalised in the file itself and nowhere else: UUIDs,
timestamps, `Last-Modified`, rate-limit counters and seconds, the length of a
response that carries a timestamp, the bytes of PNGs ImageMagick writes (their
dimensions and length stay), `/monitor` and `/ws` numbers, and the order of
batch results and of the allowed-formats list. Image fixtures live in
`scripts/e2e-fixtures/` so an ImageMagick upgrade cannot change them.

The golden files are the HTTP contract, recorded from the running service. A
change that is meant to alter a response re-records them with
`E2E_RECORD=1 make e2e` and the diff of `scripts/e2e-golden/` is reviewed like
code. A change that is not meant to, such as a framework swap, must pass without
touching them.

Run it before tagging a release. A cached layer can hide a broken `apt` step, as
it did in September 2026, so the first build after a base image change is the
one to trust.

## Running Tests

```bash
# Run all tests
go test ./... -v

# Run specific package tests
go test ./pkg/worker -v
go test ./service -v
go test ./handler -v

# Race detector (recommended for the concurrent paths)
go test -race ./handler/... ./service/...
```

### Integration tests

These run against a live stack and skip cleanly when one is not there, so
`go test ./...` stays green without them.

```bash
docker compose up -d
export CDN_TEST_TOKEN=$(grep '^TOKEN=' .env | cut -d= -f2-)
go test ./test/integration/... -count=1
```

Two things about the environment they need:

- **Raise the rate limits.** The suite uploads far more often in a minute than a
  production deployment should, so the shipped `UPLOAD_RATE_LIMIT=50` turns it
  into a wall of `429`s that looks like a product failure. Set both `RATE_LIMIT`
  and `UPLOAD_RATE_LIMIT` high in `.env` and recreate the API containers.
- **Turn the archive off** (`ARCHIVE_ENABLED=false`) unless you specifically mean
  to exercise it. With real AWS credentials in `.env` an ordinary test run will
  otherwise make real calls against a real account.

`TestBucketScopedTokenIsolation` additionally needs `CDN_TEST_BUCKET` and
`CDN_TEST_BUCKET_TOKEN`, from an entry in `config/tokens.json`; it skips without
them.

Run with coverage:

```bash
go test ./... -coverprofile=coverage.out
go tool cover -html=coverage.out -o coverage.html
```

## Test Environment

The test container includes:

- ImageMagick (latest version, dynamically managed)
- Redis for caching and rate limiting tests
- MinIO for storage tests
- Mock AWS services
- k6 for load testing

## Test Coverage

- Unit tests with minimum 80% coverage
- Integration tests for all endpoints
- Performance tests using k6
- Load testing scenarios
- Automated API testing

## Load Testing

```bash
# Run basic load test
k6 run test/performance/load_test.js

# Run stress test
k6 run --vus 50 --duration 5m test/performance/load_test.js

# Run spike test
k6 run --vus 100 --duration 10s test/performance/spike_test.js
```
