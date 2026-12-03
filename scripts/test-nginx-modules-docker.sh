#!/usr/bin/env bash
set -euo pipefail

image=$(docker image inspect "${1:?NxPanel image built with MODULE_AGENT_BUILD_TAGS=module_dev}" --format '{{.Id}}')
candidate=$(realpath -e "${2:?Directory containing candidate.json, source.tar.gz and test.mmdb}")
nonce=$(openssl rand -hex 6)
network=nxpanel-module-local-$nonce
panel=$network-panel
feed=$network-feed
work=$(mktemp -d)
cleanup() {
    status=$?
    if [[ "$status" != 0 ]]; then docker logs --tail 100 "$panel" >&2 || true; fi
    docker rm -fv "$panel" "$feed" >/dev/null 2>&1 || true
    docker network rm "$network" >/dev/null 2>&1 || true
    rm -rf -- "$work"
}
trap cleanup EXIT

"${GO:-go}" run ./cmd/nxpanel-module-catalog -input "$candidate/candidate.json" -archive "$candidate/source.tar.gz" -output "$work/fixture" fixture
mkdir -p "$work/config/sites-enabled"
cp "$candidate/test.mmdb" "$work/test.mmdb"
docker network create "$network" >/dev/null
docker run -d --name "$feed" --network "$network" --network-alias module-feed --entrypoint /bin/sh \
    --mount "type=bind,source=$work/fixture/feed,target=/feed,readonly" "$image" -ec '
    printf "pid /tmp/feed.pid; error_log stderr; events {} http { access_log /dev/stdout; server { listen 80; root /feed; } }" > /tmp/feed.conf
    exec "$NXPANEL_NGINX_BIN" -e stderr -c /tmp/feed.conf -g "daemon off;"
' >/dev/null
docker run -d --name "$panel" --network "$network" -p 127.0.0.1::18888 \
    --mount "type=bind,source=$work/config,target=/opt/nxpanel/nginx" \
    --mount "type=bind,source=$work/test.mmdb,target=/test.mmdb,readonly" \
    -e "NXPANEL_API_LOGIN_PATH=/modules-$nonce" -e "NXPANEL_AGENT_TOKEN=$(openssl rand -hex 32)" \
    -e NXPANEL_MODULE_TEST_FEED=http://module-feed/modules.json \
    -e "NXPANEL_MODULE_TEST_KEYS=$(cat "$work/fixture/trust.pub")" "$image" >/dev/null

base=https://$(docker port "$panel" 18888/tcp)
api=$base/api/v1/modules-$nonce
for attempt in {1..60}; do
    if curl -ksSf --max-time 2 "$api/auth/captcha-config" >/dev/null 2>&1; then break; fi
    sleep 1
done
credentials=$(jq -cn --arg password "Nx!$(openssl rand -hex 20)" '{username:"admin",password:$password}')
curl -ksSf --max-time 5 -H 'Content-Type: application/json' --data "$credentials" "$api/setup/admin" | jq -e .success >/dev/null
curl -ksSf --max-time 5 -c "$work/cookie" -H 'Content-Type: application/json' --data "$credentials" "$api/auth/login" | jq -e .success >/dev/null
csrf=$(awk '$6 == "csrf-token" { print $7 }' "$work/cookie")
test -n "$csrf"

api_get() { curl -ksSf --max-time 30 -b "$work/cookie" "$api/nginx/modules$1"; }
perform() {
    local action=$1 payload=$2 job result
    job=$(curl -ksSf --max-time 8 -b "$work/cookie" -H "X-CSRF-Token: $csrf" -H 'Content-Type: application/json' \
        --data "$payload" "$api/nginx/modules/$action" | jq -er '.data.id')
    for attempt in {1..490}; do
        result=$(api_get "/jobs/$job")
        if jq -e '.data.state != "pending"' <<< "$result" >/dev/null; then
            jq -c .data <<< "$result"
            return
        fi
        sleep 1
    done
    printf 'Module job did not finish: %s\n' "$result" >&2
    return 1
}

api_get '?refresh=1' | jq -e '.data.feed_state == "online"' >/dev/null
! docker logs "$feed" 2>&1 | grep -q 'GET /repos/'
tag=$(api_get '/releases?id=geoip2&page=1' | jq -er '.data.latest')
preflight=$(api_get "/preflight?id=geoip2&tag=$tag")
install=$(jq -ce '.data | select(.confirmation) | {id:"geoip2",tag,confirmation}' <<< "$preflight") || { echo "$preflight"; exit 1; }
before=$(sha256sum "$work/config/nginx.conf")
mapfile -t assets < <(find "$work/fixture/feed" -type f -name 'geoip2-source-*.tar.gz')
[[ ${#assets[@]} = 1 ]]
cp "${assets[0]}" "$work/good.tar.gz"
printf '\001' | dd of="${assets[0]}" bs=1 seek=0 conv=notrunc status=none
result=$(perform install "$install")
jq -e '.state == "failed" and (.message | contains("SHA-256"))' <<< "$result" || { echo "$result"; exit 1; }
test "$before" = "$(sha256sum "$work/config/nginx.conf")"
mv "$work/good.tar.gz" "${assets[0]}"
result=$(perform install "$install")
jq -e '.state == "success"' <<< "$result" || { echo "$result"; exit 1; }
api_get '' | jq -e '.data.modules[] | select(.id == "geoip2" and .state == "enabled")' >/dev/null

uninstall=$(api_get '' | jq -ce '.data.modules[] | select(.id == "geoip2" and .uninstall_confirmation) | {id,confirmation:.uninstall_confirmation}')
cat > "$work/config/sites-enabled/geoip-test.conf" <<'EOF'
map $host $test_ip { default 81.2.69.142; }
geoip2 /test.mmdb { $test_country source=$test_ip country iso_code; }
EOF
result=$(perform uninstall "$uninstall")
jq -e '.state == "failed" and (.message | contains("配置检查失败"))' <<< "$result" || { echo "$result"; exit 1; }
api_get '' | jq -e '.data.modules[] | select(.id == "geoip2" and .state == "enabled")' >/dev/null
rm "$work/config/sites-enabled/geoip-test.conf"
docker stop "$feed" >/dev/null
api_get '?refresh=1' | jq -e '.data.feed_state == "stale"' >/dev/null
uninstall=$(api_get '' | jq -ce '.data.modules[] | select(.id == "geoip2" and .uninstall_confirmation) | {id,confirmation:.uninstall_confirmation}')
result=$(perform uninstall "$uninstall")
jq -e '.state == "success"' <<< "$result" || { echo "$result"; exit 1; }
api_get '' | jq -e '.data.modules[] | select(.id == "geoip2" and .loaded == false)' >/dev/null
printf 'Verified: tampered source refused, local GeoIP2 install, rollback and offline unload.\n'
