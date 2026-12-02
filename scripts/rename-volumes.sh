#!/usr/bin/env bash
# One-time copy of a compose project's volumes into another project's, for a
# renamed project: scripts/rename-volumes.sh auth-api fintech-ledger
# (make rename-volumes). For each volume in docker-compose.yml that exists as
# <from>_<name>, it creates <to>_<name> with compose's labels, so compose adopts
# it, and copies the data. The source volumes are only read, never changed or
# deleted. Refuses while a container of either project exists, or if a target
# volume already holds data. Files, ownership, modes, times and extended
# attributes are copied.
set -euo pipefail
cd "$(dirname "$0")/.."
from=${1:?usage: $0 <from-project> <to-project>}
to=${2:?usage: $0 <from-project> <to-project>}
[[ "$from" != "$to" ]] || { echo "rename-volumes: from and to are the same" >&2; exit 2; }
# GNU cp: its -a keeps extended attributes, which the archive store keeps its
# bucket settings in (Object Lock). BusyBox cp -a (alpine) drops them.
image=debian:bookworm-slim

for p in "$from" "$to"; do
  if [[ -n "$(docker ps -aq --filter "label=com.docker.compose.project=$p")" ]]; then
    echo "rename-volumes: project $p still has containers; stop it first: docker compose -p $p down (without -v)" >&2
    exit 1
  fi
done

names=$(COMPOSE_PROFILES='*' docker compose config --volumes | sort)
todo=()
for n in $names; do # check every target before copying anything
  src="${from}_$n" dst="${to}_$n"
  if ! docker volume inspect "$src" >/dev/null 2>&1; then
    echo "skip  $src: doesn't exist"
    continue
  fi
  if docker volume inspect "$dst" >/dev/null 2>&1 &&
    [[ -n "$(docker run --rm -v "$dst:/to:ro" "$image" sh -c 'ls -A /to')" ]]; then
    echo "rename-volumes: $dst already holds data; nothing copied. Remove it first if it's unwanted: docker volume rm $dst" >&2
    exit 1
  fi
  todo+=("$n")
done
copied=0
for n in ${todo[@]+"${todo[@]}"}; do
  src="${from}_$n" dst="${to}_$n"
  if ! docker volume inspect "$dst" >/dev/null 2>&1; then
    docker volume create --label "com.docker.compose.project=$to" --label "com.docker.compose.volume=$n" "$dst" >/dev/null
  fi
  docker run --rm -v "$src:/from:ro" -v "$dst:/to" "$image" sh -c 'cp -a /from/. /to/'
  echo "copy  $src -> $dst ($(docker run --rm -v "$dst:/to:ro" "$image" du -sh /to | cut -f1))"
  copied=$((copied + 1))
done
echo "rename-volumes: $copied volume(s) copied; $from's volumes are unchanged"
