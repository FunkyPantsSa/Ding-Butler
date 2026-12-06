#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 1 || $1 == -* ]]; then
    printf '用法：%s user@host\n' "$0" >&2
    exit 2
fi
target=$1
project_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
socket_dir=$(mktemp -d /tmp/ding-publish.XXXXXX)
socket=$socket_dir/ssh
ssh_cmd=(ssh -S "$socket" "$target")

cleanup() {
    ssh -S "$socket" -O exit "$target" >/dev/null 2>&1 || true
    rmdir "$socket_dir" 2>/dev/null || true
}
trap cleanup EXIT

forward=()
proxy_mode=direct
if [[ -n ${BUTLER_LOCAL_PROXY_PORT:-} ]]; then
    if [[ ! $BUTLER_LOCAL_PROXY_PORT =~ ^[0-9]{1,5}$ ]]; then
        printf 'BUTLER_LOCAL_PROXY_PORT 必须是本机 HTTP 代理端口。\n' >&2
        exit 2
    fi
    forward=(-R "127.0.0.1:28431:127.0.0.1:$BUTLER_LOCAL_PROXY_PORT")
    proxy_mode=tunnel
fi
ssh -fNT -M -S "$socket" -o ExitOnForwardFailure=yes ${forward[@]+"${forward[@]}"} "$target"

release=$("${ssh_cmd[@]}" 'test -r /data/ding-butler/.env && mktemp -d /data/ding-butler/releases/release.XXXXXXXX')
if [[ ! $release =~ ^/data/ding-butler/releases/release\.[A-Za-z0-9]+$ ]]; then
    printf '服务器未返回有效的发布目录。\n' >&2
    exit 1
fi

cd "$project_dir"
git ls-files -z --cached --others --exclude-standard -- .dockerignore go.work go.work.sum deploy bff media analyzer api web |
    COPYFILE_DISABLE=1 LC_ALL=C tar --format ustar --null -cf - -T - |
    "${ssh_cmd[@]}" "tar -xf - -C $release"

"${ssh_cmd[@]}" "flock /data/ding-butler/.publish.lock bash -s -- $release $proxy_mode" <<'REMOTE'
set -euo pipefail
release=$1
cd "$release"
compose=./deploy/compose-intel.sh
build_args=()
if [[ $2 == tunnel ]]; then
    proxy_url=http://127.0.0.1:28431
    export HTTP_PROXY=$proxy_url HTTPS_PROXY=$proxy_url
    export BUTLER_GOPROXY=https://proxy.golang.org,direct
    if ! docker buildx inspect ding-butler-proxy >/dev/null 2>&1; then
        docker buildx create --name ding-butler-proxy --driver docker-container --driver-opt network=host \
            --driver-opt "env.HTTP_PROXY=$proxy_url" --driver-opt "env.HTTPS_PROXY=$proxy_url" >/dev/null
    fi
    build_args=(--builder ding-butler-proxy --build-arg "HTTP_PROXY=$proxy_url" --build-arg "HTTPS_PROXY=$proxy_url")
elif docker buildx inspect ding-butler >/dev/null 2>&1; then
    build_args=(--builder ding-butler)
fi

"$compose" --progress plain build "${build_args[@]}" </dev/null
"$compose" run --rm --no-deps -T analyzer python -m analyzer.gpu_check </dev/null
"$compose" up -d --no-build --wait --wait-timeout 180 </dev/null
ln -sfnT "$release" /data/ding-butler/current
"$compose" ps
REMOTE
