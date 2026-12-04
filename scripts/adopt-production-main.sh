#!/usr/bin/env bash
set -Eeuo pipefail

# One-time migration of the existing 35 and 39 installations onto origin/main.
repo=${FOREST_REPO:-/etc/forest}
service=${FOREST_SERVICE:-forest.service}
ready_url=${FOREST_READY_URL:-http://127.0.0.1:8080/readyz}
psql=${FOREST_PSQL:-/www/server/pgsql/bin/psql}
postgres_lib=${FOREST_POSTGRES_LIB:-/www/server/pgsql/lib}
base=21e4b4db2962f0dbfb2fa137a5b0b20940d48c89
first_unified=cafdf611
binary=go-api/bin/forest

cd "$repo"
repo=$(pwd -P)
git_dir=$(git rev-parse --absolute-git-dir)
exec 9>"$git_dir/forest-production-upgrade.lock"
flock -n 9
test "$(git symbolic-ref HEAD)" = refs/heads/main

production_manifest() {
    case "$1" in
        35)
            cat <<'SHA'
352504ac24e8ca9e47b3c2e9fb0c118a36dbd3add46a7c0c55c589c59b1e9b0e  admin-src/src/pages/DispatchCheckPanels.tsx
c7cbec3c855c8ed6f012b463d9e1a3a4f88a7f597861010f95aa51cc5103c785  admin-src/src/pages/DispatchInvestigationPanel.tsx
08b042e3c5a27281bc99bd43460a084da778710d11c17235bfc2284ede6f31e0  admin-src/src/pages/NodeAddressPage.tsx
bb1ffa93e19746274b4a115afed7507f8a5ee958bc0975f07f43bc78c71dc622  go-api/internal/admin/dispatch_checks.go
38bd43d3423854bd008f0f2a18bee2805865939e11a6f70bdd5f2d463fb92cb7  go-api/internal/admin/dispatch_checks_test.go
aef101223d833832815c7f604fd184d557290e2e68ea3d7d48804f9ce1c4aac9  go-api/internal/admin/dispatch_investigation.go
4cae65abb2b1b5279be3fe2dfa32c218712225dca20ce97ade960ad47bf8c316  go-api/internal/admin/dispatch_investigation_actions.go
9486a7fe974baf1934ad2e7e88116c704946321e1cea6c8c4cf0ed92e8211ed1  go-api/internal/admin/dispatch_investigation_evidence.go
d6c811f7fa21bfac9b3325625544c078c0cfa391612c8521a34cd8d43aac5474  go-api/internal/admin/dispatch_lifecycle_edit_test.go
8e304fc56f9952786951e30aefa57715fbd95a0e88099389e519dc796b2a1f84  go-api/internal/admin/node_address_group.go
0a716baf203f23b107018cdd0c9fd9853c38bfa43cdf836a257bc95345500776  go-api/internal/admin/service.go
da719f8c9009d56b1140c52f4e6fcca0a3a186fd20f38f045fc0a4bea76af111  go-api/internal/http/dispatch_delivery.go
be044816155fbe5c6d2dc7db48c4d91d34ad7d16467cd618c750d834bc625d52  go-api/internal/http/dispatch_delivery_test.go
d7c39659ceb92bf2b269361132895550081f24efcbf6d95aad6f9c0f2c4e9671  go-api/internal/http/router_node_address.go
741bfcd2d4752dd834f417d7fb7372e7a46972d8e223c963a0a3f3487fe8d4ba  go-api/internal/platform/postgres/dispatch_investigation.go
0094a67d3ec7e4c23c93361a41c4fcdb28840c6b16b5b2eabbea50ef183fed71  go-api/internal/platform/postgres/schema.go
2d606e3a76c4d955d4b924b7f430dad6253c7ad77f69bb710255a7a867222e63  go-api/internal/platform/postgres/schema_test.go
34fed1d0d0d1ab0bc15cccd82d16c670422e01bdc63e58136c126b82e7545dc2  go-api/internal/user/dispatch_entries.go
7cf1f2b6164d57ca1125ae2658f07206e9792e56ad33adf1fea4b5af0baa817c  go-api/internal/user/dispatch_entries_test.go
afe89130d77595cb74e3f80bd76acdf88647794b502aff91a84ab4033ad882a0  go-api/internal/user/dispatch_investigation.go
10ea551e3a549a6f478153b4203cd4e9d6f4444257982365f79e653ac9dd2af9  go-api/internal/user/node_address_group.go
2beb6e19217c1136bcab1ab77439496ac8270c4fb24a947d16e8c3ad2b178ec4  go-api/internal/user/server_fetch.go
cbe7a3ed695e09e1bfb8669bebc391ab523945a4efe3d43649aa56669e7e234b  go-api/internal/admin/dispatch_ordinary_delivery_test.go
39d47b6f06e61f96bf4a4e0b1d1e69381751738d1e8a78e43203f1df9fe5b342  go-api/internal/user/dispatch_ordinary_host_test.go
8c7333fdd399bda0c6bfeeb50e203b29f56f69fbdade4d81bcc30e179eba1e74  public/assets/admin-new/admin.js
15d13a7b4dcb1fa2647d1f7be8de4b98de3debb5017b30e8e77dc275551e8360  go-api/bin/forest
SHA
            ;;
        39)
            cat <<'SHA'
adce3bf16d8d4fe620584c8b057049f98964b517bb066445cb088653725f08a7  go-api/internal/platform/postgres/schema.go
7f6e7c2711dbfd42a24df6b80f839813816ff1ac372cd291b5fd6406e69d7587  go-api/internal/platform/postgres/schema_test.go
603e84ce302465d01ee425acef522869dca2886389c3a6554a8e06ee4402d79c  go-api/internal/user/dispatch_entries.go
9e0f43409b617821d73099bc6fc22c6e2b1206423510a827f2eca48804f3a4d8  go-api/internal/user/dispatch_entries_test.go
8b48526e388480d6d29a6a68ce2b24a57d33c441b0fcf9d6e83471ad426a4f9b  go-api/internal/user/server_fetch.go
8c5eeac9c05b896743032679915c8d5c71c5a20b6e3bdd980ea9a18d1b97482d  go-api/internal/user/server_independent_entry_test.go
f884a2462d6ddb6d5b393d6a1f841bc06176fa32c4d5907f6436f3eae939cef1  go-api/bin/forest
fb62ddae4da12fe3e49b5dcf5ca98f6ea372345ce9c8e5dbf94f01a4c94700be  public/assets/admin-new/admin.js
SHA
            ;;
    esac
}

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

schema_ready() {
    local present
    present=$(runuser -u postgres -- env LD_LIBRARY_PATH="$postgres_lib" "$psql" -X -At -v ON_ERROR_STOP=1 -d "$database" -c "
        SELECT to_regclass('v2_dispatch_investigation_ordinary_delivery') IS NOT NULL
           AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema()
             AND table_name='v2_server_v2node' AND column_name='independent_entry')
           AND EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid='v2_dispatch_investigation_group'::regclass
             AND tgname='investigation_ordinary_entry_revision' AND tgenabled IN ('O','A'));") || return 1
    test "$present" = t
}

restore() {
    local target current
    target=$(<"$backup/target")
    current=$(git rev-parse HEAD)
    [[ "$current" == "$base" || "$current" == "$target" ]] || return 1
    mapfile -d '' -t paths <"$backup/paths"
    git restore --source="$base" --staged --worktree -- "${paths[@]}" &&
        tar -xf "$backup/source.tar" &&
        replace_binary "$backup/forest" &&
        git update-ref refs/heads/main "$base" "$current" &&
        systemctl restart "$service" &&
        wait_ready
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
    mapfile -d '' -t paths <"$backup/paths"
    git diff --quiet HEAD -- "${paths[@]}" && git diff --cached --quiet || {
        printf '升级文件已有新的改动，请先备份再回退。\n' >&2
        exit 1
    }
    restore
    printf '已回退，服务就绪。\n'
    exit
fi

case "${1:-}:$#" in
    35:1) database=${FOREST_DATABASE:-maomao} ;;
    39:1) database=${FOREST_DATABASE:-gearflow} ;;
    *) printf '用法：adopt-production-main.sh 35|39 或 rollback 备份目录\n' >&2; exit 2 ;;
esac

target=$(git rev-parse --verify refs/remotes/origin/main^{commit})
if [[ $(git rev-parse HEAD) != "$base" ]] || ! git diff --cached --quiet ||
    [[ $(git rev-parse --symbolic-full-name '@{upstream}') != refs/remotes/origin/main ]]; then
    printf '当前提交、跟踪分支或暂存区与生产升级基线不符。\n' >&2
    exit 1
fi
git merge-base --is-ancestor "$first_unified" "$target"

manifest=$(production_manifest "$1")
printf '%s\n' "$manifest" | sha256sum --check --quiet
mapfile -d '' -t paths < <(git diff --name-only -z "$base" "$target")
present=()
for path in "${paths[@]}"; do
    if [[ -L "$path" ]]; then
        printf '升级路径已有本地链接：%s\n' "$path" >&2
        exit 1
    fi
    if [[ -f "$path" ]]; then
        present+=("$path")
    fi
    if [[ "$manifest" == *"  $path"$'\n'* || "$manifest" == *"  $path" ]]; then
        continue
    fi
    if git cat-file -e "$base:$path" 2>/dev/null; then
        git diff --quiet HEAD -- "$path" || {
            printf '升级路径有未纳入的本地改动：%s\n' "$path" >&2
            exit 1
        }
    elif [[ -e "$path" ]]; then
        printf '新版文件的位置已有本地文件：%s\n' "$path" >&2
        exit 1
    fi
done
systemctl is-active --quiet "$service"
curl -fsS --max-time 5 "$ready_url" >/dev/null

go_cmd=${FOREST_GO:-"$repo/.local/go/bin/go"}
if [[ ! -x "$go_cmd" ]]; then
    go_cmd=$(command -v go)
fi
export GOMODCACHE=${GOMODCACHE:-"$repo/.local/gomodcache"}
export GOCACHE=${GOCACHE:-"$repo/.local/gocache"}
stage=$(mktemp -d "$git_dir/forest-build.XXXXXX")
trap 'rm -rf -- "$stage"' EXIT
git archive "$target" | tar -x -C "$stage"
(cd "$stage/go-api" && CGO_ENABLED=0 "$go_cmd" build -trimpath -o "$stage/forest" ./cmd/server)

backup=$(mktemp -d "$git_dir/forest-upgrade.XXXXXX")
printf '%s\n' "$repo" >"$backup/repo"
printf '%s\n' "$target" >"$backup/target"
printf '%s\0' "${paths[@]}" >"$backup/paths"
tar -cf "$backup/source.tar" -- "${present[@]}"
cp -p -- "$binary" "$backup/forest"
printf '升级备份 %s\n' "$backup"

trap recover ERR
trap 'false' INT TERM
git restore --source="$target" --staged --worktree -- "${paths[@]}"
replace_binary "$stage/forest"
systemctl restart "$service"
wait_ready
schema_ready
git update-ref refs/heads/main "$target" "$base"
trap - ERR INT TERM
printf '已升级到 GitHub main %s，服务就绪。备份 %s\n' "${target:0:12}" "$backup"
