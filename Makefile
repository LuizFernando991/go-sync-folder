-include .env

BIN_DIR          ?= $(HOME)/.local/bin
GOCACHE          ?= /tmp/go-build
GO               := GOCACHE=$(GOCACHE) go build -buildvcs=false

DEV_TOKEN        ?= dev-token
DEV_SERVER_PORT  ?= 3000
DEV_DAEMON_PORT  ?= 3001
DEV_SERVER_ADDR  ?= :$(DEV_SERVER_PORT)
DEV_DAEMON_ADDR  ?= 127.0.0.1:$(DEV_DAEMON_PORT)
DEV_DATA         ?= /tmp/syncdrive-data
DEV_FOLDER_A     ?= /tmp/syncdrive-folder-a
DEV_FOLDER_B     ?= /tmp/syncdrive-folder-b
DEV_CONFIG       ?= /tmp/syncdrive-daemon.json
DEV_BIN_DIR      ?= /tmp

SERVER_BIN       := $(DEV_BIN_DIR)/syncdrive-server
DAEMON_BIN       := $(DEV_BIN_DIR)/syncdrive-daemon
SERVER_PID       := /tmp/syncdrive-server.pid
DAEMON_PID       := /tmp/syncdrive-daemon.pid
SERVER_LOG       := /tmp/syncdrive-server.log
DAEMON_LOG       := /tmp/syncdrive-daemon.log

.PHONY: build install install-server uninstall uninstall-server \
        dev dev-server dev-daemon dev-logs dev-stop dev-clean env test


build:
	$(GO) ./cmd/syncdrive-server ./cmd/syncdrive-daemon


install:
	bash scripts/install-linux.sh

install-server:
	sudo bash scripts/install-server-local.sh

uninstall:
	bash scripts/uninstall-linux.sh

uninstall-server:
	sudo bash scripts/uninstall-server-local.sh


test:
	go test ./...


env:
	@echo "DEV_TOKEN        = $(DEV_TOKEN)"
	@echo "DEV_SERVER_ADDR  = $(DEV_SERVER_ADDR)"
	@echo "DEV_DAEMON_ADDR  = $(DEV_DAEMON_ADDR)"
	@echo "DEV_DATA         = $(DEV_DATA)"
	@echo "DEV_FOLDER_A     = $(DEV_FOLDER_A)"
	@echo "DEV_FOLDER_B     = $(DEV_FOLDER_B)"
	@echo "DEV_CONFIG       = $(DEV_CONFIG)"
	@echo "DEV_BIN_DIR      = $(DEV_BIN_DIR)"
	@echo "BIN_DIR          = $(BIN_DIR)"
	@echo "GOCACHE          = $(GOCACHE)"

dev: dev-server dev-daemon dev-logs
	@echo ""
	@echo "  server  → http://localhost:$(DEV_SERVER_PORT)   (token: $(DEV_TOKEN))"
	@echo "  daemon  → http://$(DEV_DAEMON_ADDR)"
	@echo "  folders → $(DEV_FOLDER_A)  $(DEV_FOLDER_B)"
	@echo ""
	@echo "  Logs:      make dev-logs"
	@echo "  Stop:      make dev-stop"

dev-logs:
	@tail -f $(SERVER_LOG) $(DAEMON_LOG)

dev-server:
	@mkdir -p $(DEV_DATA)
	@$(GO) -o $(SERVER_BIN) ./cmd/syncdrive-server
	@if [ -f $(SERVER_PID) ] && kill -0 $$(cat $(SERVER_PID)) 2>/dev/null; then \
		echo "server already running (PID $$(cat $(SERVER_PID)))"; \
	else \
		SYNC_DRIVE_TOKEN=$(DEV_TOKEN) $(SERVER_BIN) \
			-addr $(DEV_SERVER_ADDR) \
			-data $(DEV_DATA) \
			> $(SERVER_LOG) 2>&1 & \
		echo $$! > $(SERVER_PID); \
		sleep 1; \
		echo "server started on $(DEV_SERVER_ADDR) (PID $$(cat $(SERVER_PID)))"; \
	fi

dev-daemon:
	@mkdir -p $(DEV_FOLDER_A) $(DEV_FOLDER_B)
	@$(GO) -o $(DAEMON_BIN) ./cmd/syncdrive-daemon
	@printf '{\n  "server_url": "http://localhost:$(DEV_SERVER_PORT)",\n  "token": "$(DEV_TOKEN)",\n  "interval": "30s",\n  "folders": [\n    {"name":"folder-a","local_path":"$(DEV_FOLDER_A)","remote_path":"shared","mode":"two_way","enabled":true},\n    {"name":"folder-b","local_path":"$(DEV_FOLDER_B)","remote_path":"shared","mode":"two_way","enabled":true}\n  ]\n}\n' > $(DEV_CONFIG)
	@if [ -f $(DAEMON_PID) ] && kill -0 $$(cat $(DAEMON_PID)) 2>/dev/null; then \
		echo "daemon already running (PID $$(cat $(DAEMON_PID)))"; \
	else \
		SYNCDRIVE_ADMIN_ADDR=$(DEV_DAEMON_ADDR) $(DAEMON_BIN) \
			-config $(DEV_CONFIG) \
			> $(DAEMON_LOG) 2>&1 & \
		echo $$! > $(DAEMON_PID); \
		sleep 1; \
		echo "daemon started on $(DEV_DAEMON_ADDR) (PID $$(cat $(DAEMON_PID)))"; \
	fi

dev-stop:
	@for pid_file in $(SERVER_PID) $(DAEMON_PID); do \
		if [ -f $$pid_file ]; then \
			pid=$$(cat $$pid_file); \
			if kill -0 $$pid 2>/dev/null; then \
				kill $$pid && echo "stopped PID $$pid"; \
			fi; \
			rm -f $$pid_file; \
		fi; \
	done

dev-clean: dev-stop
	@rm -rf $(DEV_DATA) $(DEV_FOLDER_A) $(DEV_FOLDER_B) $(DEV_CONFIG) \
		$(SERVER_BIN) $(DAEMON_BIN) $(SERVER_LOG) $(DAEMON_LOG)
	@echo "dev environment cleaned"
