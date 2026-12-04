#!/usr/bin/env bash
set -Eeuo pipefail

# Adopt the production routing patches into the site35 GitHub branch once.
# Subsequent upgrades use the project's normal update.sh on that branch.
repo=${FOREST_REPO:-/etc/forest}
service=${FOREST_SERVICE:-forest.service}
ready_url=${FOREST_READY_URL:-http://127.0.0.1:8080/readyz}
psql=${FOREST_PSQL:-/www/server/pgsql/bin/psql}
postgres_lib=${FOREST_POSTGRES_LIB:-/www/server/pgsql/lib}
database=${FOREST_DATABASE:-maomao}
base=21e4b4db2962f0dbfb2fa137a5b0b20940d48c89
production_source=0cd28db9489261b7a434f17c8c48c41003e52247
asset=public/assets/admin-new/admin.js
binary=go-api/bin/forest
branch=refs/heads/site35

cd "$repo"
repo=$(pwd -P)
git_dir=$(git rev-parse --absolute-git-dir)
exec 9>"$git_dir/forest35-upgrade.lock"
flock -n 9

wait_ready() {
    local attempt
    for ((attempt=0; attempt<30; attempt++)); do
        if systemctl is-active --quiet "$service" &&
            curl -fsS --max-time 2 "$ready_url" >/dev/null 2>&1; then
            return 0
        fi
        sleep 1
    done
    return 1
}

replace_binary() {
    local temporary
    temporary=$(mktemp "$binary.upgrade.XXXXXX")
    if install -m755 -- "$1" "$temporary" && mv -fT -- "$temporary" "$binary"; then
        return 0
    fi
    rm -f -- "$temporary"
    return 1
}

receipt_schema_ready() {
    local present
    present=$(runuser -u postgres -- env LD_LIBRARY_PATH="$postgres_lib" "$psql" -X -At -v ON_ERROR_STOP=1 -d "$database" -c "
        SELECT to_regclass('v2_dispatch_investigation_ordinary_delivery') IS NOT NULL
           AND EXISTS (
               SELECT 1 FROM pg_trigger
               WHERE tgrelid = 'v2_dispatch_investigation_group'::regclass
                 AND tgname = 'investigation_ordinary_entry_revision'
                 AND tgenabled IN ('O','A')
           );") || return 1
    test "$present" = t
}

restore() {
    local target
    target=$(<"$backup/target")
    mapfile -d '' -t paths <"$backup/paths"
    git restore --source="$base" --staged --worktree -- "${paths[@]}" &&
        tar -xf "$backup/source.tar" &&
        replace_binary "$backup/forest" &&
        git symbolic-ref HEAD "$(cat "$backup/old_branch")" &&
        delete_upgrade_branch "$target" &&
        systemctl restart "$service" &&
        wait_ready
}

delete_upgrade_branch() {
    if git show-ref --verify --quiet "$branch"; then
        git update-ref -d "$branch" "$1" || return 1
    fi
    if git config --get-regexp '^branch\.site35\.' >/dev/null; then
        git config --remove-section branch.site35 || return 1
    fi
    return 0
}

recover() {
    local status=$?
    trap - ERR INT TERM
    if restore; then
        printf '升级中止，已恢复旧程序和源文件。备份 %s\n' "$backup" >&2
    else
        printf '升级中止，自动回退出错。备份 %s\n' "$backup" >&2
    fi
    exit "$status"
}

if [[ ${1:-} == rollback && $# == 2 ]]; then
    backup=$(cd -- "$2" && pwd -P)
    test "$(cat "$backup/repo")" = "$repo"
    test "$(git rev-parse HEAD)" = "$(cat "$backup/target")"
    test "$(git symbolic-ref HEAD)" = "$branch"
    mapfile -d '' -t paths <"$backup/paths"
    git diff --quiet HEAD -- "${paths[@]}" && git diff --cached --quiet || {
        printf '升级文件已有新的改动，请先备份再回退。\n' >&2
        exit 1
    }
    restore
    printf '35 站已回退，服务就绪。\n'
    exit
elif [[ $# != 0 ]]; then
    printf '用法：upgrade-site35.sh [rollback 备份目录]\n' >&2
    exit 2
fi

target=$(git rev-parse --verify refs/remotes/origin/site35^{commit})
old_branch=$(git symbolic-ref HEAD)
if [[ $(git rev-parse HEAD) != "$base" || "$old_branch" != refs/heads/main ]] ||
    git show-ref --verify --quiet "$branch" ||
    git config --get-regexp '^branch\.site35\.' >/dev/null ||
    ! git diff --cached --quiet; then
    printf '当前分支、版本或暂存区与 35 站升级基线不符。\n' >&2
    exit 1
fi
git merge-base --is-ancestor "$production_source" "$target"

mapfile -d '' -t paths < <(git diff --name-only -z "$base" "$target")
present=()
for path in "${paths[@]}"; do
    if [[ "$path" == "$asset" ]]; then
        printf '%s  %s\n' 8c7333fdd399bda0c6bfeeb50e203b29f56f69fbdade4d81bcc30e179eba1e74 "$path" |
            sha256sum --check --quiet
    elif expected=$(git rev-parse --verify "$production_source:$path" 2>/dev/null); then
        if [[ ! -f "$path" || -L "$path" || $(git hash-object --no-filters -- "$path") != "$expected" ]]; then
            printf '生产文件与已验证的基线不同：%s\n' "$path" >&2
            exit 1
        fi
    elif [[ -e "$path" || -L "$path" ]]; then
        printf '新版文件的位置已有本地文件：%s\n' "$path" >&2
        exit 1
    fi
    if [[ -f "$path" ]]; then
        present+=("$path")
    fi
done
printf '%s  %s\n' 15d13a7b4dcb1fa2647d1f7be8de4b98de3debb5017b30e8e77dc275551e8360 "$binary" |
    sha256sum --check --quiet
systemctl is-active --quiet "$service"
curl -fsS --max-time 5 "$ready_url" >/dev/null

go_cmd=${FOREST_GO:-"$repo/.local/go/bin/go"}
if [[ ! -x "$go_cmd" ]]; then
    go_cmd=$(command -v go)
fi
export GOMODCACHE=${GOMODCACHE:-"$repo/.local/gomodcache"}
export GOCACHE=${GOCACHE:-"$repo/.local/gocache"}
stage=$(mktemp -d "$git_dir/forest35-build.XXXXXX")
trap 'rm -rf -- "$stage"' EXIT
git archive "$target" | tar -x -C "$stage"
(cd "$stage/go-api" && CGO_ENABLED=0 "$go_cmd" build -trimpath -o "$stage/forest" ./cmd/server)

backup=$(mktemp -d "$git_dir/forest35-upgrade.XXXXXX")
printf '%s\n' "$repo" >"$backup/repo"
printf '%s\n' "$old_branch" >"$backup/old_branch"
printf '%s\n' "$target" >"$backup/target"
printf '%s\0' "${paths[@]}" >"$backup/paths"
tar -cf "$backup/source.tar" -- "${present[@]}"
cp -p -- "$binary" "$backup/forest"
printf '升级备份 %s\n' "$backup"

git restore --source="$target" --staged --worktree -- "${paths[@]}"
trap recover ERR
trap 'false' INT TERM
replace_binary "$stage/forest"
systemctl restart "$service"
wait_ready
receipt_schema_ready
git config branch.site35.remote origin
git config branch.site35.merge refs/heads/site35
git update-ref "$branch" "$target" 0000000000000000000000000000000000000000
git symbolic-ref HEAD "$branch"
trap - ERR INT TERM
printf '35 站已升级到 GitHub site35 %s，服务就绪。备份 %s\n' "${target:0:12}" "$backup"
