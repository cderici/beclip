.PHONY: build web test test-web e2e

WEB_SRC := $(wildcard web/src/*.ts)

# The page script, bundled by esbuild (a Go tool, so no Node is needed).
web/dist/app.js: $(WEB_SRC)
	go tool esbuild web/src/main.ts --bundle --minify --format=esm \
		--target=es2020,safari15 --outfile=web/dist/app.js --log-level=warning

# The service worker that receives shares, as a classic script.
web/dist/sw.js: $(WEB_SRC)
	go tool esbuild web/src/sw.ts --bundle --minify --format=iife \
		--target=es2020,safari15 --outfile=web/dist/sw.js --log-level=warning

web: web/dist/app.js web/dist/sw.js

build: web
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o beclip ./cmd/beclip

node_modules: package.json package-lock.json
	npm ci --no-audit --no-fund
	touch node_modules

# Type checking and unit tests of the page script (needs Node). The page
# code is checked without Node's types, so it can't use Node-only APIs;
# the service worker is checked with the worker's types.
# The test bundles go to .webtest/ (gitignored), rebuilt on each run.
test-web: node_modules
	npx tsc -p tsconfig.json
	npx tsc -p tsconfig.test.json
	npx tsc -p tsconfig.sw.json
	rm -rf .webtest
	mkdir .webtest
	for f in web/src/*.test.ts; do \
		go tool esbuild $$f --bundle --platform=node --format=esm \
			--outfile=.webtest/$$(basename $${f%.ts}).mjs --log-level=warning || exit 1; \
	done
	node --test .webtest/

test: web test-web
	go vet ./...
	go test -race ./...

# Browser end-to-end test against the compose stack (needs Docker with the
# compose plugin; Playwright runs in its own pinned image).
e2e:
	./e2e/run.sh
