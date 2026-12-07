#!/usr/bin/env bash
# Sourced by the Intel publisher. Use the Docker Engine builder so FROM can
# use images in the local Engine store.
image_services=(media bff analyzer web)

image_inputs_unchanged() {
    local service=$1 input
    [[ -d $current ]] || return 1
    local -a inputs=(".dockerignore" "deploy/Dockerfile.$service")
    case $service in
        bff|media)
            inputs+=(api/gen/go go.work go.work.sum bff/go.mod bff/go.sum media/go.mod media/go.sum "$service")
            ;;
        analyzer) inputs+=(analyzer/pyproject.toml analyzer/analyzer) ;;
        web) inputs+=(web) ;;
    esac
    for input in "${inputs[@]}"; do
        diff -qr -- "$current/$input" "$release/$input" >/dev/null || return 1
    done
}

local_image_id() {
    docker image inspect --format '{{.Id}}' "$1" 2>/dev/null
}

running_image_id() {
    local container
    container=$("$compose" ps -aq "$1" </dev/null)
    [[ -n $container && $container != *$'\n'* ]] || return 1
    docker inspect --format '{{.Image}}' "$container" 2>/dev/null
}

plan_release_images() {
    local service target existing
    build_services=()
    for service in "${image_services[@]}"; do
        target=ding-butler-$service
        if [[ $refresh != 1 ]] && image_inputs_unchanged "$service"; then
            existing=$(running_image_id "$service") || existing=$(local_image_id "$target") || existing=
            if [[ -n $existing ]]; then
                if [[ $(local_image_id "$target" || true) != "$existing" ]]; then
                    docker image tag "$existing" "$target"
                fi
                printf '复用本地服务镜像 %s\n' "$service"
                continue
            fi
        fi
        build_services+=("$service")
    done
}

legacy_runtime_recipe() {
    # The runtime layers from the last Dockerfiles before runtime reuse are
    # compatible with the corresponding application-only stage.
    case $1 in
        analyzer) printf '%s\n' 069497ca4e0d21c9abe520344aaf8aeb994520a1a24779b816e80fd725df3737 ;;
        bff) printf '%s\n' 6faee3ea18d79a8eeaec7710e4989226234881b697a40a79b1626b0b083ff634 ;;
        media) printf '%s\n' 3ac53a6c6908fbd1723737765357ce44da0c64bfc736aa75a3691da9caca5efb ;;
        web) printf '%s\n' b3438e8a17f82a1afbd00614748717f81da0e912ffa0a46cb6e4da21ef0accfc ;;
    esac
}

runtime_image() {
    local service=$1 alias=$2 recipe=$3 previous active
    [[ $refresh != 1 ]] || return 1
    local_image_id "$alias" >/dev/null && return 0
    [[ -n $current && -f $current/deploy/Dockerfile.$service ]] || return 1
    previous=$(sha256sum < "$current/deploy/Dockerfile.$service")
    previous=${previous%% *}
    [[ $previous == "$recipe" || $previous == "$(legacy_runtime_recipe "$service")" ]] || return 1
    if [[ $service == analyzer ]]; then
        cmp -s "$current/analyzer/pyproject.toml" "$release/analyzer/pyproject.toml" || return 1
    fi
    active=$(running_image_id "$service") || return 1
    docker image tag "$active" "$alias"
}

configure_image_build() {
    local settings
    # Read Compose's resolved settings without exporting the deployment .env.
    settings=$("$compose" config --environment </dev/null | awk '/^BUTLER_(DOCKERHUB|GHCR)_MIRROR=/{print}')
    dockerhub_mirror=docker.1ms.run
    ghcr_mirror=
    while IFS='=' read -r name value; do
        case $name in
            BUTLER_DOCKERHUB_MIRROR) dockerhub_mirror=$value ;;
            BUTLER_GHCR_MIRROR) ghcr_mirror=$value ;;
        esac
    done <<< "$settings"
    dockerhub_mirror=${dockerhub_mirror#https://}
    dockerhub_mirror=${dockerhub_mirror%/}
    ghcr_mirror=${ghcr_mirror#https://}
    ghcr_mirror=${ghcr_mirror%/}
    local mirror
    for mirror in "$dockerhub_mirror" "$ghcr_mirror"; do
        if [[ -n $mirror && ! $mirror =~ ^[a-zA-Z0-9.-]+(:[0-9]+)?(/[a-zA-Z0-9._-]+)*$ ]]; then
            printf '镜像加速器必须是 HTTPS 仓库域名，可带路径前缀。\n' >&2
            return 1
        fi
    done

    build_options=(--builder default)
    if [[ $proxy_mode == tunnel ]]; then
        proxy_url=http://127.0.0.1:28431
        export HTTP_PROXY=$proxy_url HTTPS_PROXY=$proxy_url
        export BUTLER_BUILD_NETWORK=host
        build_options+=(--build-arg "HTTP_PROXY=$proxy_url" --build-arg "HTTPS_PROXY=$proxy_url")
    fi
}

base_image_alias() {
    local hash
    hash=$(printf '%s' "$1" | sha256sum)
    printf 'localhost/ding-butler-base:%s\n' "${hash%% *}"
}

ensure_base_image() {
    local ref=$1 alias=$2 digest= mirror= repository pinned image actual
    if [[ $refresh != 1 ]]; then
        local_image_id "$alias" >/dev/null && return 0
        if local_image_id "$ref" >/dev/null; then
            docker image tag "$ref" "$alias"
            return
        fi
        digest=$(awk -v ref="$ref" '$1 == ref {print $2; exit}' "$release/deploy/base-image-digests.txt")
    fi
    repository=${ref%:*}
    if [[ $ref == *@sha256:* ]]; then
        repository=${ref%@*}
        digest=${ref##*@}
    elif [[ -z $digest ]]; then
        digest=$(docker buildx imagetools inspect "$ref" --format '{{.Manifest.Digest}}' </dev/null) || return 1
    fi
    if [[ ! $digest =~ ^sha256:[a-f0-9]{64}$ ]]; then
        printf '无法确认基础镜像摘要：%s\n' "$ref" >&2
        return 1
    fi
    pinned=$repository@$digest
    if local_image_id "$pinned" >/dev/null; then
        docker image tag "$pinned" "$alias"
        return
    fi
    case $repository in
        docker.io/*) mirror=$dockerhub_mirror; actual=${repository#docker.io/} ;;
        ghcr.io/*) mirror=$ghcr_mirror; actual=${repository#ghcr.io/} ;;
    esac
    if [[ -n $mirror ]]; then
        image=$mirror/$actual@$digest
        if local_image_id "$image" >/dev/null || timeout 120 docker pull "$image" </dev/null >&2; then
            docker image tag "$image" "$alias"
            return
        fi
        printf '镜像加速器未返回固定摘要 %s，尝试原仓库。\n' "$digest" >&2
    fi
    if [[ $proxy_mode == tunnel ]]; then
        if ! docker buildx inspect ding-butler-proxy >/dev/null 2>&1; then
            docker buildx create --name ding-butler-proxy --driver docker-container --driver-opt network=host \
                --driver-opt "env.HTTP_PROXY=$proxy_url" --driver-opt "env.HTTPS_PROXY=$proxy_url" >/dev/null || return 1
        fi
        printf 'FROM %s\n' "$pinned" | docker buildx build --builder ding-butler-proxy --load -t "$alias" -
    else
        docker pull "$pinned" </dev/null && docker image tag "$pinned" "$alias"
    fi
}

build_release_images() {
    local service recipe key runtime runtime_arg arg ref alias
    local -a args
    local reuse_runtime
    [[ -n ${build_services[*]-} ]] || return 0
    configure_image_build
    for service in "${build_services[@]}"; do
        recipe=$(sha256sum < "$release/deploy/Dockerfile.$service")
        recipe=${recipe%% *}
        key=$recipe
        if [[ $service == analyzer ]]; then
            key=$( { printf '%s\n' "$recipe"; cat "$release/analyzer/pyproject.toml"; } | sha256sum)
            key=${key%% *}
        fi
        runtime=localhost/ding-butler-runtime-$service:$key
        args=("${build_options[@]}")
        reuse_runtime=0
        if runtime_image "$service" "$runtime" "$recipe"; then
            reuse_runtime=1
            runtime_arg=$(printf '%s' "$service" | tr '[:lower:]' '[:upper:]')
            args+=(--build-arg "${runtime_arg}_RUNTIME_IMAGE=$runtime")
            printf '用本地 %s 运行镜像打包新应用\n' "$service"
        fi
        while IFS='=' read -r arg ref; do
            if (( reuse_runtime )) && [[ $arg != GO_BASE_IMAGE && $arg != NODE_BASE_IMAGE ]]; then
                continue
            fi
            alias=$(base_image_alias "$ref")
            ensure_base_image "$ref" "$alias"
            args+=(--build-arg "$arg=$alias")
        done < <(sed -n 's/^ARG \([A-Z0-9_]*_BASE_IMAGE\)=\([^ ]*\)$/\1=\2/p' "$release/deploy/Dockerfile.$service")
        "$compose" --progress plain build "${args[@]}" "$service" </dev/null
        if (( ! reuse_runtime )); then
            docker image tag "ding-butler-$service" "$runtime"
        fi
    done
}
