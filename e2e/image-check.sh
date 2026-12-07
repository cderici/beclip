#!/bin/sh
# Starts a BeClip image the way the compose file does (read-only, no
# capabilities, key file and data owned by uid 65532) and checks that it
# serves the page and runs its admin commands. CI runs it on the release
# snapshot's image:
#   e2e/image-check.sh ghcr.io/cderici/beclip:<version>-amd64
set -eu

image=$1
port=${BECLIP_E2E_PORT:-18080}
url="http://localhost:$port"
busybox=busybox:1.37.0@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec

work=$(mktemp -d)
name=beclip-image-check-$$
cleanup() {
	docker rm -f "$name" >/dev/null 2>&1 || true
	rm -rf "$work"
}
trap cleanup EXIT

openssl rand -base64 32 > "$work/beclip_key"
docker run --rm -v "$work:/w" "$busybox" sh -c 'chown 65532:65532 /w/beclip_key && chmod 400 /w/beclip_key'
docker run -d --name "$name" --read-only --cap-drop ALL \
	--security-opt no-new-privileges -p "127.0.0.1:$port:8080" \
	-e BECLIP_PUBLIC_URL="$url" \
	-v "$work/beclip_key:/run/secrets/beclip_key:ro" \
	--tmpfs /data:uid=65532,gid=65532,mode=0700 \
	"$image" >/dev/null

i=0
until curl -fs "$url/readyz" >/dev/null; do
	i=$((i + 1))
	if [ "$i" -gt 50 ]; then
		docker logs "$name"
		echo "BeClip did not become ready" >&2
		exit 1
	fi
	sleep 0.2
done

for path in /readyz / /app.js /sw.js /manifest.webmanifest; do
	code=$(curl -s -o /dev/null -w '%{http_code}' "$url$path")
	if [ "$code" != 200 ]; then
		echo "GET $path answered $code, want 200" >&2
		exit 1
	fi
done

uid=$(docker top "$name" -o pid,uid | awk 'NR > 1 { print $2 }')
if [ "$uid" != 65532 ]; then
	echo "BeClip runs as uid $uid, want 65532" >&2
	exit 1
fi

if ! docker exec "$name" /beclip admin enroll | tail -n 1 | grep -q "^$url/enroll#t="; then
	echo "admin enroll printed no enrollment link" >&2
	exit 1
fi
echo "$image works"
