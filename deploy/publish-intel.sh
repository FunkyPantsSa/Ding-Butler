#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 1 || $1 == -* ]]; then
    printf '用法：%s user@host\n' "$0" >&2
    exit 2
fi
target=$1
refresh=${BUTLER_REFRESH_BASE_IMAGES:-0}
if [[ $refresh != 0 && $refresh != 1 ]]; then
    printf 'BUTLER_REFRESH_BASE_IMAGES 必须是 0 或 1。\n' >&2
    exit 2
fi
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

"${ssh_cmd[@]}" "flock /data/ding-butler/.publish.lock bash -s -- $release $proxy_mode $refresh" <<'REMOTE'
set -euo pipefail
release=$1
proxy_mode=$2
refresh=$3
current=$(readlink -f /data/ding-butler/current || true)
cd "$release"
compose=./deploy/compose-intel.sh
source ./deploy/build-intel-images.sh
plan_release_images
build_release_images
if [[ " ${build_services[*]-} " == *" analyzer "* ]]; then
    "$compose" run --rm --no-deps --pull never -T analyzer python -m analyzer.gpu_check </dev/null
fi
"$compose" up -d --no-build --pull never --wait --wait-timeout 180 </dev/null
"$compose" exec -T web wget -qO /dev/null http://127.0.0.1/api/health </dev/null
ln -sfnT "$release" /data/ding-butler/current
"$compose" ps </dev/null
if ! "$compose" exec -T bff bff --notify-update "${release##*/}" </dev/null; then
    printf '发布已生效，QQ 更新成功通知未得到确认。\n' >&2
fi
REMOTE
