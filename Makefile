.PHONY: proto tidy build build-cross test dev dev-check web-build mi-login clean init-env release-check install-hooks

GOPATH_BIN := $(shell go env GOPATH)/bin
PYTHON := analyzer/.venv/bin/python

proto:
	@mkdir -p api/gen/go analyzer/analyzer/pb
	@PATH="$(GOPATH_BIN):$(PATH)" $(PYTHON) -m grpc_tools.protoc \
		-I api/proto \
		--go_out=api/gen/go --go_opt=paths=source_relative \
		--go-grpc_out=api/gen/go --go-grpc_opt=paths=source_relative \
		--python_out=analyzer/analyzer/pb \
		--grpc_python_out=analyzer/analyzer/pb \
		api/proto/common/v1/types.proto \
		api/proto/analyzer/v1/analyzer.proto \
		api/proto/media/v1/media.proto
	@touch analyzer/analyzer/pb/__init__.py
	@touch analyzer/analyzer/pb/common/__init__.py analyzer/analyzer/pb/common/v1/__init__.py
	@touch analyzer/analyzer/pb/analyzer/__init__.py analyzer/analyzer/pb/analyzer/v1/__init__.py
	@touch analyzer/analyzer/pb/media/__init__.py analyzer/analyzer/pb/media/v1/__init__.py
	@$(PYTHON) scripts/fix_py_proto_imports.py

tidy:
	cd api/gen/go && go mod tidy
	cd media && go mod tidy
	cd bff && go mod tidy

build:
	@mkdir -p bin
	cd media && CGO_ENABLED=0 go build -o ../bin/media ./cmd/media
	cd bff && CGO_ENABLED=0 go build -o ../bin/bff ./cmd/bff

build-cross:
	@bash scripts/build_cross.sh

web-build:
	cd web && npm ci && npm run build

test:
	cd media && go test ./...
	cd bff && go test ./...
	$(PYTHON) -m pytest analyzer/tests -v
	cd web && npm test
	python3 -m unittest discover -s scripts/tests -v

init-env:
	python3 scripts/init_env.py

release-check:
	python3 scripts/check_release.py

install-hooks:
	git config --local core.hooksPath .githooks

dev:
	$(PYTHON) scripts/dev_up.py

dev-check:
	$(PYTHON) scripts/dev_up.py --check

mi-login:
	$(PYTHON) scripts/mi_login.py

clean:
	rm -rf dist web/dist
	rm -f bin/bff bin/media bin/bff.exe bin/media.exe
