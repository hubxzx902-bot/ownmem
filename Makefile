.PHONY: build start check test-race docker demo benchmark cloud-status cloud-logs cloud-deploy cloud-backup
build:
	go build -trimpath -o bin/verblore ./cmd/verblore
	@if [ "$$(uname -s)" = Darwin ] && command -v swiftc >/dev/null; then swiftc -O scripts/extract.swift -o bin/verblore-extract || echo "未启用可选的本地文字提取"; fi

start: build
	./bin/verblore

check:
	go vet ./...
	go test ./...
	@for file in web/*.js web/extension/*.js scripts/*.cjs; do node --input-type=module --check < "$$file" || exit 1; done

test-race:
	go test -race -count=1 ./...

docker:
	mkdir -p "$${DATA_DIR:-./data}"
	LOCAL_UID=$$(id -u) LOCAL_GID=$$(id -g) docker compose up --build -d

demo: build
	./scripts/demo.command

benchmark:
	python3 benchmark/run.py $(BENCH_ARGS)

cloud-status:
	./scripts/cloud_ops.sh status

cloud-logs:
	./scripts/cloud_ops.sh logs

cloud-deploy:
	./scripts/cloud_ops.sh deploy --from-head

cloud-backup:
	./scripts/cloud_ops.sh backup
