.PHONY: build start check docker
build:
	go build -trimpath -o bin/supersleep .
	@if [ "$$(uname -s)" = Darwin ] && command -v swiftc >/dev/null; then swiftc -O scripts/extract.swift -o bin/supersleep-extract || echo "未启用可选的本地文字提取"; fi

start: build
	./bin/supersleep

check:
	go vet ./...
	go test ./...
	@for file in web/*.js web/extension/*.js scripts/*.cjs; do node --input-type=module --check < "$$file" || exit 1; done

docker:
	mkdir -p "$${DATA_DIR:-./data}"
	LOCAL_UID=$$(id -u) LOCAL_GID=$$(id -g) docker compose up --build -d

.PHONY: demo
demo: build
	./scripts/demo.command

.PHONY: benchmark
benchmark:
	python3 benchmark/run.py $(BENCH_ARGS)
