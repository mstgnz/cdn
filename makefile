include .env

.PHONY: build up up_build down clean ci e2e
.DEFAULT_GOAL:= up

# The GitHub workflow replayed locally, then an end-to-end run of the image it
# built. The scripts never read .env; both need Docker, e2e also curl and python3.
ci:
	sh scripts/ci-local.sh
	bash scripts/e2e-local.sh

e2e:
	bash scripts/e2e-local.sh

# The documentation standard's linter. Run at the end of a task, never on commit or in CI.
.PHONY: docs-check
docs-check:
	@./scripts/check-docs.sh

# Bucket-scoped tokens, edited with the rules boot applies (cmd/tokens):
#   make tokens ARGS="add -bucket tedarik -label 'supply app'"
#   make tokens ARGS="rotate -bucket tedarik"     make tokens ARGS=list
# The api service mounts config/ read-only; only this one-off container writes it.
# Restart the api afterwards: the file is read at boot. `@` and -T keep stdout to
# the credential line alone: no echoed recipe, no TTY turning \n into \r\n.
.PHONY: tokens
tokens:
	@docker compose run --rm --no-deps -T -v "$(CURDIR)/config:/work" --entrypoint ./tokens api -file /work/tokens.json $(ARGS)

build:
	docker-compose build

up:
	docker-compose up -d

up_build:
	docker-compose down
	docker-compose up --build -d

down:
	docker-compose down

clean:
	docker rmi $(docker images -f "dangling=true" -q)

build_api:
	docker build -t cdn-golang .

run_api: build_api create_volume create_network
	docker run -d \
		--restart=always \
		--name cdn-golang \
		--log-driver none \
		--network=$(APP_NAME) \
		--env-file .env \
		-p $(APP_PORT):$(APP_PORT) \
		cdn-golang

run_minio: create_network
	docker run -d \
		-p 9000:9000 \
		-p 9001:9001 \
		--name cdn-minio \
		--restart always \
		--network=$(APP_NAME) \
		--volume=minio:/var/lib/minio \
		-e MINIO_ROOT_USER='$(MINIO_ROOT_USER)' \
		-e MINIO_ROOT_PASSWORD='$(MINIO_ROOT_PASSWORD)' \
		quay.io/minio/minio server --console-address ":9001" /var/lib/minio

create_network:
	@if ! docker network inspect $(APP_NAME) >/dev/null 2>&1; then \
		docker network create $(APP_NAME); \
	else \
		echo "Network '$(APP_NAME)' already exists, using existing network."; \
	fi

create_volume:
	@if ! docker volume inspect $(APP_NAME) >/dev/null 2>&1; then \
		docker volume create $(APP_NAME); \
	else \
		echo "Volume '$(APP_NAME)' already exists, skipping creation."; \
	fi

redis-cli:
	docker exec -it cdn-redis redis-cli
redis-logs:
	docker logs -f cdn-redis
redis-restart:
	docker restart cdn-redis
redis-clear:
	docker exec cdn-redis redis-cli FLUSHALL
cdn-exec:
	docker exec -it cdn-golang bash
cdn-logs:
	docker logs -f cdn-golang
cdn-restart:
	docker restart cdn-golang