#!/usr/bin/env bash
set -euo pipefail

deploy_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
data_dir=${BUTLER_DATA_DIR:-/data/ding-butler}

export BUTLER_ENV_FILE=${BUTLER_ENV_FILE:-$data_dir/.env}
export BUTLER_MEDIA_VOLUME=${BUTLER_MEDIA_VOLUME:-$data_dir/media}
export BUTLER_MODELS_DIR=${BUTLER_MODELS_DIR:-$data_dir/models}
export BUTLER_BIND_HOST=${BUTLER_BIND_HOST:-0.0.0.0}

if [[ -z ${BUTLER_MEDIA_BRIDGE_IP:-} ]]; then
    if bridge_ip=$(docker network inspect bridge --format '{{range .IPAM.Config}}{{println .Gateway}}{{end}}' 2>/dev/null |
        awk '/^[0-9]+(\.[0-9]+){3}$/ {print; exit}') && [[ -n $bridge_ip ]]; then
        export BUTLER_MEDIA_BRIDGE_IP=$bridge_ip
    fi
fi

if [[ -z ${BUTLER_GPU_DEVICE:-} && -e /dev/dri/by-path/pci-0000:00:02.0-render ]]; then
    export BUTLER_GPU_DEVICE
    BUTLER_GPU_DEVICE=$(readlink -f /dev/dri/by-path/pci-0000:00:02.0-render)
fi

exec docker compose --project-name ding-butler --env-file "$BUTLER_ENV_FILE" \
    -f "$deploy_dir/docker-compose.yml" -f "$deploy_dir/docker-compose.intel.yml" "$@"
