CWD=$(shell pwd)

GOMOD=$(shell test -f "go.work" && echo "readonly" || echo "vendor")
LDFLAGS=-s -w

GO_EMBEDDINGS ?= ../go-embeddings
SWIFT_MOBILECLIP ?= ../swift-mobileclip

RUN_DIR ?= work/services
LOG_DIR ?= work/logs

SIGLIP_VENV ?= .venv/siglip
PYTHON ?= python3
SIGLIP_PYTHON ?= $(SIGLIP_VENV)/bin/python
SIGLIP_PIP ?= $(SIGLIP_VENV)/bin/pip
SIGLIP_REQUIREMENTS ?= torch transformers pillow protobuf SentencePiece fastapi uvicorn huggingface_hub
SIGLIP_HOST ?= 127.0.0.1
SIGLIP_NAFLEX_PORT ?= 5001
SIGLIP_PATCH384_PORT ?= 5002
SIGLIP_NAFLEX_MODEL ?= google/siglip2-so400m-patch16-naflex
SIGLIP_PATCH384_MODEL ?= google/siglip2-so400m-patch14-384
SIGLIP_PATCH384_LEGACY_MODEL ?= google/siglip2-so400m-patch16-patch14-384

MOBILECLIP_HOST ?= 127.0.0.1
MOBILECLIP_PORT ?= 8080
MOBILECLIP_MODELS ?= $(CWD)/work/mobileclip
MOBILECLIP_COMMAND ?= swift run -c release --package-path $(SWIFT_MOBILECLIP) embeddings-grpcd serve
COREMLCOMPILER ?= coremlcompiler
HUGGINGFACE_CLI ?= $(SIGLIP_VENV)/bin/hf

ACMI_EMBEDDINGS_CLIENT_URI = route://?client-uri=siglip-client%3A%2F%2F%3Fserver-uri%3Dhttp%3A%2F%2F$(SIGLIP_HOST)%3A$(SIGLIP_NAFLEX_PORT)...$(SIGLIP_NAFLEX_MODEL)&client-uri=siglip-client%3A%2F%2F%3Fserver-uri%3Dhttp%3A%2F%2F$(SIGLIP_HOST)%3A$(SIGLIP_PATCH384_PORT)...$(SIGLIP_PATCH384_MODEL)&client-uri=siglip-client%3A%2F%2F%3Fserver-uri%3Dhttp%3A%2F%2F$(SIGLIP_HOST)%3A$(SIGLIP_PATCH384_PORT)...$(SIGLIP_PATCH384_LEGACY_MODEL)&client-uri=mobileclip%3A%2F%2F%3Fclient-uri%3Dgrpc%3A%2F%2F$(MOBILECLIP_HOST)%3A$(MOBILECLIP_PORT)...s2

.PHONY: vuln cli embeddings-services embeddings-services-stop embeddings-services-status embeddings-services-uri embeddings-python-venv mobileclip-compile-tools mobileclip-models siglip-naflex siglip-patch384 mobileclip stop-siglip-naflex stop-siglip-patch384 stop-mobileclip stop-service

vuln:
	govulncheck -show verbose ./...

cli:
	go build -mod $(GOMOD) -ldflags="$(LDFLAGS)" -o bin/harvest-flickr-embeddings cmd/harvest-flickr-embeddings/main.go
	go build -mod $(GOMOD) -ldflags="$(LDFLAGS)" -o bin/harvest-acmi-embeddings cmd/harvest-acmi-embeddings/main.go
	go build -mod $(GOMOD) -ldflags="$(LDFLAGS)" -o bin/harvest-nga-embeddings cmd/harvest-nga-embeddings/main.go
	go build -mod $(GOMOD) -ldflags="$(LDFLAGS)" -o bin/harvest-moma-embeddings cmd/harvest-moma-embeddings/main.go
	go build -mod $(GOMOD) -ldflags="$(LDFLAGS)" -o bin/harvest-sfomuseum-media-embeddings cmd/harvest-sfomuseum-media-embeddings/main.go
	go build -mod $(GOMOD) -ldflags="$(LDFLAGS)" -o bin/harvest-sfomuseum-media-collection-embeddings cmd/harvest-sfomuseum-media-collection-embeddings/main.go
	go build -mod $(GOMOD) -ldflags="$(LDFLAGS)" -o bin/harvest-sfomuseum-instagram-embeddings cmd/harvest-sfomuseum-instagram-embeddings/main.go

embeddings-services: siglip-naflex siglip-patch384 mobileclip
	@$(MAKE) embeddings-services-uri

embeddings-python-venv:
	@if test ! -x $(SIGLIP_PYTHON); then \
		echo "Creating Python virtualenv in $(SIGLIP_VENV)"; \
		$(PYTHON) -m venv $(SIGLIP_VENV); \
	fi
	@echo "Installing SigLIP Python dependencies in $(SIGLIP_VENV)"
	@$(SIGLIP_PIP) install $(SIGLIP_REQUIREMENTS)

siglip-naflex: embeddings-python-venv
	@mkdir -p $(RUN_DIR) $(LOG_DIR)
	@if test -f $(RUN_DIR)/siglip-naflex.pid && kill -0 $$(cat $(RUN_DIR)/siglip-naflex.pid) 2>/dev/null; then \
		echo "SigLIP naflex already running: PID $$(cat $(RUN_DIR)/siglip-naflex.pid)"; \
	else \
		echo "Starting SigLIP naflex on http://$(SIGLIP_HOST):$(SIGLIP_NAFLEX_PORT)"; \
		nohup $(SIGLIP_PYTHON) $(GO_EMBEDDINGS)/siglip_server_py.txt \
			--model_name $(SIGLIP_NAFLEX_MODEL) \
			--host $(SIGLIP_HOST) \
			--port $(SIGLIP_NAFLEX_PORT) \
			> $(LOG_DIR)/siglip-naflex.log 2>&1 & \
		echo $$! > $(RUN_DIR)/siglip-naflex.pid; \
		echo "PID $$(cat $(RUN_DIR)/siglip-naflex.pid), log $(LOG_DIR)/siglip-naflex.log"; \
	fi

siglip-patch384: embeddings-python-venv
	@mkdir -p $(RUN_DIR) $(LOG_DIR)
	@if test -f $(RUN_DIR)/siglip-patch384.pid && kill -0 $$(cat $(RUN_DIR)/siglip-patch384.pid) 2>/dev/null; then \
		echo "SigLIP patch384 already running: PID $$(cat $(RUN_DIR)/siglip-patch384.pid)"; \
	else \
		echo "Starting SigLIP patch384 on http://$(SIGLIP_HOST):$(SIGLIP_PATCH384_PORT)"; \
		nohup $(SIGLIP_PYTHON) $(GO_EMBEDDINGS)/siglip_server_py.txt \
			--model_name $(SIGLIP_PATCH384_MODEL) \
			--host $(SIGLIP_HOST) \
			--port $(SIGLIP_PATCH384_PORT) \
			> $(LOG_DIR)/siglip-patch384.log 2>&1 & \
		echo $$! > $(RUN_DIR)/siglip-patch384.pid; \
		echo "PID $$(cat $(RUN_DIR)/siglip-patch384.pid), log $(LOG_DIR)/siglip-patch384.log"; \
	fi

mobileclip-compile-tools:
	@if ! xcrun --find $(COREMLCOMPILER) >/dev/null 2>&1; then \
		echo "xcrun can not find $(COREMLCOMPILER). Install full Xcode and run:"; \
		echo "  sudo xcode-select -s /Applications/Xcode.app/Contents/Developer"; \
		echo "Then retry: make mobileclip-models"; \
		exit 1; \
	fi

mobileclip-models: embeddings-python-venv mobileclip-compile-tools
	@mkdir -p $(MOBILECLIP_MODELS)
	@if ! command -v $(HUGGINGFACE_CLI) >/dev/null 2>&1; then \
		echo "$(HUGGINGFACE_CLI) is not installed. Install it with: $(SIGLIP_PIP) install huggingface_hub"; \
		exit 1; \
	fi
	@if ! test -d $(MOBILECLIP_MODELS)/mobileclip_s2_image.mlmodelc || ! test -d $(MOBILECLIP_MODELS)/mobileclip_s2_text.mlmodelc; then \
		echo "Downloading MobileCLIP models to $(MOBILECLIP_MODELS)"; \
		$(HUGGINGFACE_CLI) download apple/coreml-mobileclip --local-dir $(MOBILECLIP_MODELS) && \
		echo "Compiling MobileCLIP models in $(MOBILECLIP_MODELS)" && \
		make -C $(SWIFT_MOBILECLIP) compile MODEL=s2 SOURCE=$(MOBILECLIP_MODELS) TARGET=$(MOBILECLIP_MODELS); \
	else \
		echo "MobileCLIP compiled models already present in $(MOBILECLIP_MODELS)"; \
	fi

mobileclip: mobileclip-models
	@mkdir -p $(RUN_DIR) $(LOG_DIR)
	@if test -f $(RUN_DIR)/mobileclip.pid && kill -0 $$(cat $(RUN_DIR)/mobileclip.pid) 2>/dev/null; then \
		echo "MobileCLIP already running: PID $$(cat $(RUN_DIR)/mobileclip.pid)"; \
	else \
		echo "Starting MobileCLIP on grpc://$(MOBILECLIP_HOST):$(MOBILECLIP_PORT)"; \
		nohup $(MOBILECLIP_COMMAND) \
			--models $(MOBILECLIP_MODELS) \
			--host $(MOBILECLIP_HOST) \
			--port $(MOBILECLIP_PORT) \
			> $(LOG_DIR)/mobileclip.log 2>&1 & \
		echo $$! > $(RUN_DIR)/mobileclip.pid; \
		echo "PID $$(cat $(RUN_DIR)/mobileclip.pid), log $(LOG_DIR)/mobileclip.log"; \
	fi

embeddings-services-uri:
	@echo "$(ACMI_EMBEDDINGS_CLIENT_URI)"

embeddings-services-status:
	@for svc in siglip-naflex siglip-patch384 mobileclip; do \
		if test -f $(RUN_DIR)/$$svc.pid && kill -0 $$(cat $(RUN_DIR)/$$svc.pid) 2>/dev/null; then \
			echo "$$svc running: PID $$(cat $(RUN_DIR)/$$svc.pid)"; \
		else \
			echo "$$svc stopped"; \
		fi; \
	done

embeddings-services-stop: stop-siglip-naflex stop-siglip-patch384 stop-mobileclip

stop-siglip-naflex:
	@$(MAKE) stop-service SERVICE=siglip-naflex

stop-siglip-patch384:
	@$(MAKE) stop-service SERVICE=siglip-patch384

stop-mobileclip:
	@$(MAKE) stop-service SERVICE=mobileclip

stop-service:
	@if test -f $(RUN_DIR)/$(SERVICE).pid && kill -0 $$(cat $(RUN_DIR)/$(SERVICE).pid) 2>/dev/null; then \
		echo "Stopping $(SERVICE): PID $$(cat $(RUN_DIR)/$(SERVICE).pid)"; \
		kill $$(cat $(RUN_DIR)/$(SERVICE).pid); \
	else \
		echo "$(SERVICE) not running"; \
	fi
	@rm -f $(RUN_DIR)/$(SERVICE).pid
