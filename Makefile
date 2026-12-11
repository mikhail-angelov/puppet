.DEFAULT_GOAL := install

.PHONY: install deploy
install:
	mkdir -p -m 700 tunnels
	@if [ ! -f .env ]; then \
		umask 077; set -C; \
		token=$$(openssl rand -hex 32) && printf 'PUPPET_TOKEN=%s\n' "$$token" > .env; \
	fi

deploy: install
	docker compose up -d --build
