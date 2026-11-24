#!/bin/sh
# Browser end-to-end test against the real compose stack, set up the way
# deploy/README.md describes (key file and data owned by uid 65532).
# Needs Docker with the compose plugin. Run it through "make e2e".
set -eu

repo=$(cd "$(dirname "$0")/.." && pwd)
port=${BECLIP_E2E_PORT:-18080}
url="http://localhost:$port"
busybox=busybox:1.37.0@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec
playwright=mcr.microsoft.com/playwright:v1.65.1-noble@sha256:1507cbfc550a63a6b7396791ca4f00df17beb56342d2447b3f106c306f525579

work=$(mktemp -d)
compose() { docker compose --project-directory "$work" --project-name beclip-e2e -f "$work/compose.yaml" "$@"; }
cleanup() {
	compose down --volumes >/dev/null 2>&1 || true
	# The data belongs to uid 65532; remove it from inside a container.
	docker run --rm -v "$work:/w" "$busybox" rm -rf /w/data /w/beclip_key >/dev/null 2>&1 || true
	rm -rf "$work"
}
trap cleanup EXIT

docker build -t beclip:e2e "$repo"

# The same compose file and setup steps as a real deployment.
cp "$repo/deploy/compose.yaml" "$work/compose.yaml"
openssl rand -base64 32 > "$work/beclip_key"
mkdir "$work/data"
docker run --rm -v "$work:/w" "$busybox" sh -c \
	'chown 65532:65532 /w/data /w/beclip_key && chmod 700 /w/data && chmod 400 /w/beclip_key'
cat > "$work/.env" <<ENV
BECLIP_IMAGE=beclip:e2e
BECLIP_BIND=127.0.0.1
BECLIP_PORT=$port
BECLIP_PUBLIC_URL=$url
ENV

compose up -d --no-build
i=0
until curl -fs "$url/readyz" >/dev/null; do
	i=$((i + 1))
	if [ "$i" -gt 50 ]; then
		compose logs
		echo "BeClip did not become ready" >&2
		exit 1
	fi
	sleep 0.2
done

link=$(compose exec -T beclip /beclip admin enroll | tail -n 1)

# Run as the calling user, so node_modules and test results stay deletable.
docker run --rm --network host --ipc=host --user "$(id -u):$(id -g)" \
	-v "$repo/e2e:/e2e" -w /e2e \
	-e ENROLL_LINK="$link" -e BECLIP_URL="$url" -e HOME=/tmp -e npm_config_cache=/tmp/npm \
	"$playwright" sh -c 'npm ci --no-audit --no-fund --silent && npx playwright test'
