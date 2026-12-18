# Build en local (jamais sur le VPS), déploiement via le tailnet.
VPS      ?= admin@my-vps
SSH_PORT ?= 22
BIN      := dist/vps-monitor

.PHONY: build test run deploy-manual clean

build:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o $(BIN) .

test:
	go vet ./...
	go test -race -count=1 ./...

# Debug local sans Tailscale (loopback uniquement).
run:
	REQUIRE_TAILSCALE_HEADER=false LISTEN_ADDR=127.0.0.1:9100 go run .

# SECOURS uniquement (CI en panne) : build local non signé, sudo interactif.
# Le chemin normal est `git push` sur main -> CI signée (.github/workflows/deploy.yml).
deploy-manual: test build
	ssh -p $(SSH_PORT) $(VPS) 'rm -rf /tmp/vps-monitor && mkdir -p /tmp/vps-monitor/deploy'
	scp -P $(SSH_PORT) $(BIN) $(VPS):/tmp/vps-monitor/vps-monitor
	scp -P $(SSH_PORT) deploy/install.sh deploy/vps-monitor.service deploy/config.env.example $(wildcard deploy/config.env) $(VPS):/tmp/vps-monitor/deploy/
	ssh -t -p $(SSH_PORT) $(VPS) 'sudo bash /tmp/vps-monitor/deploy/install.sh && rm -rf /tmp/vps-monitor'

clean:
	rm -rf dist
