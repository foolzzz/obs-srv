#!/usr/bin/env bash
# End-to-end check of the Kubernetes manifests on a real cluster (kind in CI).
#
# Needs: kubectl, docker, go, git, curl, tar, and a cluster that KUBECONFIG
# points at. The image IMAGE (default obs-srv:e2e) must already be loaded on
# the nodes, for example:
#   docker build -f deploy/docker/Dockerfile -t obs-srv:e2e .
#   kind load docker-image obs-srv:e2e --name <cluster>
#
# It deploys the base into a fresh namespace through a temporary overlay whose
# seed (an earlier version's config: one caller with a freshly generated token)
# is imported into the empty catalog, then checks: Ready, the catalog and the
# initial admin password on the volume, write/read/search through the API, a
# git commit in the pod, persistence across a pod restart, the admin interface
# through a port-forward and a local obs-cli (first admin key made in the pod,
# admin login, import into a vault, backup bundle and archive, key add and
# revoke taking effect, spaces, the catalog backup, the catalog and its audit
# surviving a pod restart), and in-cluster access by any Service name. Only
# released binaries are involved: no make target.
# The namespace is deleted on exit. Nothing under deploy/k8s is modified.
#
# Variables: IMAGE, NS (default obs-e2e), PORT (local port-forward port,
# default 18181), ADMIN_PORT (admin port-forward, default 18182), KEEP=1 (do not delete the namespace on exit).
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
cd "$root"

IMAGE=${IMAGE:-obs-srv:e2e}
NS=${NS:-obs-e2e}
PORT=${PORT:-18181}
KEEP=${KEEP:-0}

work=$(cd "$(mktemp -d)" && pwd -P)
pf_pid=""
apf_pid=""

log() { printf '\n== %s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

cleanup() {
	rc=$?
	if [ -n "$pf_pid" ]; then kill "$pf_pid" 2>/dev/null || true; fi
	if [ -n "$apf_pid" ]; then kill "$apf_pid" 2>/dev/null || true; fi
	if [ "$rc" -ne 0 ]; then
		echo "--- diagnostics (exit $rc)" >&2
		kubectl -n "$NS" get all,pvc 2>&1 | tail -30 >&2 || true
		kubectl -n "$NS" describe pod obs-srv-0 2>&1 | tail -30 >&2 || true
		kubectl -n "$NS" logs obs-srv-0 --tail=40 2>&1 >&2 || true
	fi
	if [ "$KEEP" != "1" ]; then
		kubectl delete namespace "$NS" --ignore-not-found --wait=false >/dev/null 2>&1 || true
	fi
	rm -rf "$work"
	exit "$rc"
}
# git_log_has SUBJECT LABEL: the pod's `git log --oneline` must contain SUBJECT.
# A failing `kubectl exec` (dial error, container not found right after Ready,
# stream reset) says nothing about the history, so it is retried; only a
# successful exec that lacks the subject is a failure, and then the repository
# state is dumped.
git_log_has() {
	local subject=$1 label=$2 out rc attempt
	for attempt in 1 2 3 4 5; do
		set +e
		out=$(kubectl -n "$NS" exec obs-srv-0 -- git -C /data/vaults/default log --oneline 2>"$work/exec.err")
		rc=$?
		set -e
		if [ "$rc" -eq 0 ]; then
			printf '%s\n' "$out" | grep -q -- "$subject" && return 0
			diag_git
			fail "$label"
		fi
		echo "exec attempt $attempt rc=$rc: $(cat "$work/exec.err")" >&2
		sleep 2
	done
	fail "$label (kubectl exec kept failing)"
}

diag_git() {
	echo "--- git state in the pod" >&2
	kubectl -n "$NS" exec obs-srv-0 -- sh -c 'id; git -C /data/vaults/default log --oneline; echo "log rc=$?"; git -C /data/vaults/default rev-parse --show-toplevel HEAD; git -C /data/vaults/default reflog -5; git -C /data/vaults/default status --porcelain | head; ls -ln /data /data/vaults /data/vaults/default/.git | head -40' >&2 2>&1 || true
	kubectl -n "$NS" logs obs-srv-0 --tail=60 >&2 2>&1 || true
}

trap cleanup EXIT

: "${KUBECONFIG:?set KUBECONFIG to the test cluster}"
kubectl cluster-info >/dev/null || fail "cluster not reachable"
docker image inspect "$IMAGE" >/dev/null 2>&1 || fail "image $IMAGE not found locally; build and load it first"

# --- client and test material -------------------------------------------
log "build obs-cli"
go build -o "$work/obs-cli" ./cmd/obs-cli

# gen-token prints "token:  <t>" and "sha256: <h>".
gen=$(docker run --rm "$IMAGE" gen-token)
token=$(printf '%s\n' "$gen" | awk '/^token:/ {print $2}')
hash=$(printf '%s\n' "$gen" | awk '/^sha256:/ {print $2}')
[ -n "$token" ] && [ -n "$hash" ] || fail "could not parse gen-token output"

# --- overlay -------------------------------------------------------------
overlay="$work/overlay"
mkdir -p "$overlay"
# kustomize rejects an absolute base path, so point at it relatively.
base=$(python3 -c 'import os,sys; print(os.path.relpath(sys.argv[1], sys.argv[2]))' "$root/deploy/k8s/base" "$overlay")
cat >"$overlay/config.yaml" <<EOF
vaults:
  - name: default
callers:
  - name: e2e
    token_sha256: "$hash"
EOF
cat >"$overlay/kustomization.yaml" <<EOF
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - $base
images:
  - name: obs-srv
    newName: ${IMAGE%:*}
    newTag: ${IMAGE##*:}
secretGenerator:
  - name: obs-srv-config
    behavior: replace
    files:
      - config.yaml
EOF

# --- 1. deploy -----------------------------------------------------------
log "1. deploy into namespace $NS"
kubectl create namespace "$NS"
kubectl -n "$NS" apply -k "$overlay"
kubectl -n "$NS" rollout status statefulset/obs-srv --timeout=240s
kubectl -n "$NS" wait --for=condition=Ready pod/obs-srv-0 --timeout=60s
phase=$(kubectl -n "$NS" get pvc data-obs-srv-0 -o jsonpath='{.status.phase}')
[ "$phase" = Bound ] || fail "PVC phase is $phase"

# --- 2. API through port-forward ----------------------------------------
log "2. write, read, search, git commit"
kubectl -n "$NS" port-forward svc/obs-srv "$PORT:8080" >"$work/pf.log" 2>&1 &
pf_pid=$!
for _ in $(seq 1 30); do
	curl -fsS --max-time 2 "http://127.0.0.1:$PORT/healthz" >/dev/null 2>&1 && break
	sleep 1
done
curl -fsS --max-time 2 "http://127.0.0.1:$PORT/healthz" >/dev/null || fail "port-forward not serving"

export OBS_URL="http://127.0.0.1:$PORT" OBS_API_KEY="$token"
cli="$work/obs-cli"

printf 'k8s e2e marker zebra-quartz-42\n' | "$cli" write codex-mem/e2e-note.md --new -m "e2e write" >/dev/null
"$cli" read codex-mem/e2e-note.md | grep -q 'zebra-quartz-42' || fail "read-back did not return the note"
"$cli" search zebra-quartz-42 | grep -q 'codex-mem/e2e-note.md' || fail "search did not find the note"
git_log_has "e2e write" "no commit for the write in the pod"
kubectl -n "$NS" exec obs-srv-0 -- test -f /data/obs-srv.db || fail "no catalog on the volume"
mode=$(kubectl -n "$NS" exec obs-srv-0 -- stat -c %a /data/obs-srv.db)
[ "$mode" = 600 ] || fail "the catalog has mode $mode, want 600"
# The seed had no admin credential and the admin listener is on: an initial
# account admin, its random password in a private file on the volume.
mode=$(kubectl -n "$NS" exec obs-srv-0 -- stat -c %a /data/initial-admin-password)
[ "$mode" = 600 ] || fail "the initial admin password file has mode $mode, want 600"
kubectl -n "$NS" logs obs-srv-0 | grep -q 'catalog seeded' || fail "the server log does not report the seed import"

# --- 3. persistence ------------------------------------------------------
log "3. persistence across pod restart"
kill "$pf_pid" 2>/dev/null || true
wait "$pf_pid" 2>/dev/null || true
pf_pid=""
kubectl -n "$NS" delete pod obs-srv-0 --wait=true
kubectl -n "$NS" rollout status statefulset/obs-srv --timeout=240s
kubectl -n "$NS" wait --for=condition=Ready pod/obs-srv-0 --timeout=60s
kubectl -n "$NS" port-forward svc/obs-srv "$PORT:8080" >"$work/pf.log" 2>&1 &
pf_pid=$!
for _ in $(seq 1 30); do
	curl -fsS --max-time 2 "http://127.0.0.1:$PORT/healthz" >/dev/null 2>&1 && break
	sleep 1
done
"$cli" read codex-mem/e2e-note.md | grep -q 'zebra-quartz-42' || fail "note lost after restart"
git_log_has "e2e write" "history lost after restart"

# A few more write and restart rounds, so a real durability problem would
# show up here and not only as a one-off.
for n in 1 2 3 4 5; do
	printf 'round %s\n' "$n" | "$cli" write "codex-mem/round-$n.md" --new -m "round write $n" >/dev/null
	git_log_has "round write $n" "round $n: commit missing right after the write"
	kill "$pf_pid" 2>/dev/null || true
	wait "$pf_pid" 2>/dev/null || true
	kubectl -n "$NS" delete pod obs-srv-0 --wait=true >/dev/null
	kubectl -n "$NS" rollout status statefulset/obs-srv --timeout=240s >/dev/null
	kubectl -n "$NS" wait --for=condition=Ready pod/obs-srv-0 --timeout=60s >/dev/null
	kubectl -n "$NS" port-forward svc/obs-srv "$PORT:8080" >"$work/pf.log" 2>&1 &
	pf_pid=$!
	for _ in $(seq 1 30); do
		curl -fsS --max-time 2 "http://127.0.0.1:$PORT/healthz" >/dev/null 2>&1 && break
		sleep 1
	done
	git_log_has "round write $n" "round $n: history lost after restart"
done

# --- 4. admin login ------------------------------------------------------
log "4. admin key and login through a port-forward"
# The admin interface is reached the way a user reaches it: a port-forward to
# the pod's loopback and a local obs-cli. obs-cli gets a private HOME so its
# config (admin login) never touches the real one.
ADMIN_PORT=${ADMIN_PORT:-18182}
export OBS_ADMIN_URL="http://127.0.0.1:$ADMIN_PORT"
adm() { HOME="$work/home" XDG_CONFIG_HOME="$work/xdg" "$cli" admin "$@"; }
admin_forward() {
	kubectl -n "$NS" port-forward pod/obs-srv-0 "$ADMIN_PORT:6066" >"$work/apf.log" 2>&1 &
	apf_pid=$!
	for _ in $(seq 1 30); do
		code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 "$OBS_ADMIN_URL/admin/v1/whoami" 2>/dev/null || true)
		[ "$code" = 401 ] && return 0
		sleep 1
	done
	fail "the admin port-forward does not answer"
}
# The first admin key is created in the pod (the admin interface cannot do it).
out=$(kubectl -n "$NS" exec obs-srv-0 -- obs-srv admin-key gen --name e2e-admin --expires 30d)
adminkey=$(printf '%s\n' "$out" | awk '/^key:/ {print $2}')
[ -n "$adminkey" ] || fail "no admin key printed"
# The server notices the local command's change within about a second. Wait
# it out: failed attempts count toward the admin rate limit.
sleep 3
admin_forward
# login verifies the key with the admin whoami call, then saves it in the config (0600).
printf '%s\n' "$adminkey" | adm login --url "$OBS_ADMIN_URL" --api-key-stdin >/dev/null || fail "admin login failed"
cfgfile="$work/xdg/obs-cli/config.yaml"
[ "$(stat -c %a "$cfgfile" 2>/dev/null || stat -f %Lp "$cfgfile")" = 600 ] || fail "the obs-cli config is not mode 0600"
grep -q 'api_key:' "$cfgfile" || fail "admin login did not save the key in the config"
[ ! -e "$work/xdg/obs-cli/.admin.key" ] || fail "admin login created a key file"
unset OBS_ADMIN_URL

# --- 5. import -----------------------------------------------------------
log "5. import over the admin API"
src="$work/src"
cp -R testdata/vault "$src"
git -C "$src" init -q
git -C "$src" add -A
git -C "$src" -c user.name=e2e -c user.email=e2e@example.invalid commit -q -m "e2e imported tree"
# The server skips notes under hidden directories (.obsidian, .git), so does the count.
want=$(find "$src" -name '.?*' -prune -o -name '*.md' -type f -print | wc -l | tr -d ' ')

# The vault already has the notes written in step 2, so without --force the
# import is refused and changes nothing.
if adm import --vault default "$src" >"$work/refuse.log" 2>&1; then fail "import into a non-empty vault should refuse without --force"; fi
grep -q 'force' "$work/refuse.log" || fail "the refusal does not mention --force"
git_log_has "e2e write" "a refused import changed the vault"
adm import --vault default --force "$src" >"$work/import.log" || { cat "$work/import.log" >&2; fail "admin import failed"; }
grep -q 'kept on the server' "$work/import.log" || fail "the import did not report where the replaced content is"
kubectl -n "$NS" exec obs-srv-0 -- test -d /data/vaults/default/.git || fail ".git did not arrive"
kubectl -n "$NS" exec obs-srv-0 -- test -f /data/obs-srv.db || fail "the import removed the catalog"
kept=$(kubectl -n "$NS" exec obs-srv-0 -- sh -c 'ls -d /data/vaults/.default.replaced-*' | head -n 1)
[ -n "$kept" ] || fail "the replaced content was not kept next to the vault"
kubectl -n "$NS" exec obs-srv-0 -- test -f "$kept/codex-mem/e2e-note.md" || fail "the kept directory lacks the old note"
git_log_has "e2e imported tree" "imported commit not in pod history"
got=$("$cli" --json status | python3 -c 'import json,sys; print(json.load(sys.stdin)["notes"])')
[ "$got" = "$want" ] || fail "note count: API says $got, local tree has $want"
echo "imported notes: $got"
status_out=$(adm vault list)
grep -q 'default' <<<"$status_out" && grep -q 'ready' <<<"$status_out" || fail "vault list shows no status"

# --- 5b. backup ----------------------------------------------------------
log "5b. backup bundle and archive over the admin API"
adm backup --vault default -o "$work/vault.bundle" >/dev/null || fail "admin backup failed"
git clone -q "$work/vault.bundle" "$work/restored"
git -C "$work/restored" log --oneline | grep -q 'e2e imported tree' || fail "bundle clone lacks the imported commit"
adm archive --vault default -o "$work/vault.tar.gz" >/dev/null || fail "admin archive failed"
mkdir "$work/unpacked"
tar -C "$work/unpacked" -xzf "$work/vault.tar.gz"
[ -d "$work/unpacked/.git" ] || fail "archive has no .git"
unpacked=$(find "$work/unpacked" -name '.?*' -prune -o -name '*.md' -type f -print | wc -l | tr -d ' ')
[ "$unpacked" = "$want" ] || fail "archive has $unpacked notes, want $want"
if adm backup --vault nosuchspace -o "$work/none.bundle" >/dev/null 2>&1; then fail "backup of an unknown vault succeeded"; fi
[ ! -e "$work/none.bundle" ] || fail "a failed backup left a file"

# --- 6. in-cluster access by any Host ------------------------------------------
log "6. in-cluster access by Service name"
curl_img=${CURL_IMAGE:-curlimages/curl:8.11.1}
# curl sends the Host header from the URL, so each call exercises one DNS name.
# The first call pulls the curl image on a fresh cluster and can come back
# empty or 000 (no answer yet); only a real HTTP status counts, so it retries.
code() { # code <service-dns-name>
	local out attempt
	for attempt in 1 2 3; do
		out=$(kubectl -n "$NS" run "curl-$RANDOM" --rm -i --restart=Never --quiet \
			--image="$curl_img" --command -- \
			curl -s -o /dev/null -w '%{http_code}' --max-time 10 \
			-H "Authorization: Bearer $token" \
			"http://$1:8080/v1/status" 2>/dev/null || true)
		case "$out" in 000|"") sleep 3 ;; *) break ;; esac
	done
	printf '%s' "$out"
}
# No allowed_hosts is configured, so every name that reaches the Service works.
# Rejection of an unlisted Host when allowed_hosts is set is covered by
# TestHostCheck in internal/server.
[ "$(code "obs-srv.$NS.svc")" = 200 ] || fail "obs-srv.$NS.svc should get 200"
[ "$(code obs-srv)" = 200 ] || fail "short name obs-srv should get 200"
[ "$(code "obs-srv.$NS.svc.cluster.local")" = 200 ] || fail "obs-srv.$NS.svc.cluster.local should get 200"

# The admin port is the pod's loopback: the Service does not carry it.
adm=$(kubectl -n "$NS" run "curl-$RANDOM" --rm -i --restart=Never --quiet \
	--image="$curl_img" --command -- \
	curl -s -o /dev/null -w '%{http_code}' --max-time 5 "http://obs-srv:6066/admin/v1/vaults" 2>/dev/null || true)
[ "$adm" != 200 ] && [ "$adm" != 401 ] || fail "the admin port answered through the Service (HTTP $adm)"

# --- 7. admin interface ---------------------------------------------------
log "7. admin interface"
whoami_out=$(adm whoami)
grep -q 'e2e-admin' <<<"$whoami_out" || fail "admin whoami does not name the key"
adm user add e2e-bot >/dev/null
newkey=$(adm key add --user e2e-bot --name k1 --vault default | awk '/^key:/ {print $2}')
[ -n "$newkey" ] || fail "key add printed no key"
# Used over the main port at once, with no restart.
st=$(OBS_API_KEY="$newkey" "$cli" status)
grep -q 'e2e-bot' <<<"$st" || fail "the new key does not work"
# The tree imported into the vault "default" is readable through a key bound to it.
note=$(OBS_API_KEY="$newkey" "$cli" read codex-mem/cooking/sourdough.md)
grep -q 'sourdough' <<<"$note" || fail "the imported note is not readable through the new key"
list=$(adm key list)
grep -q 'e2e-bot' <<<"$list" || fail "key list lacks the new key"
if grep -qF "$newkey" <<<"$list"; then fail "key list shows the key"; fi
# An admin key is no API key, and an API key is no admin key.
if OBS_API_KEY="$adminkey" "$cli" status >/dev/null 2>&1; then fail "an admin key worked on the main port"; fi
if OBS_ADMIN_KEY="$newkey" adm key list >/dev/null 2>&1; then fail "an API key worked on the admin interface"; fi
adm key revoke --user e2e-bot --name k1 >/dev/null
revoked=""
for _ in $(seq 1 10); do
	if ! OBS_API_KEY="$newkey" "$cli" status >/dev/null 2>&1; then revoked=1; break; fi
	sleep 1
done
[ -n "$revoked" ] || fail "the revoked key still works after 10s"
audit=$(adm audit)
grep -q 'key.revoke' <<<"$audit" || fail "audit lacks the revoke"
grep -q 'vault.backup' <<<"$audit" || fail "audit lacks the backup"
grep -q 'vault.archive' <<<"$audit" || fail "audit lacks the archive"
grep -q 'vault.import' <<<"$audit" || fail "audit lacks the import"
grep -q 'seed' <<<"$audit" || fail "audit lacks the seed import"
# Spaces of a vault change at once.
adm space add --vault default imports --prefix imports/ --untrusted --git=false --search-default=false >/dev/null
spaces=$(adm space list --vault default)
grep -q 'imports/' <<<"$spaces" && grep -q 'untrusted' <<<"$spaces" || fail "space list lacks the new space"
# The catalog backup is a SQLite file.
adm catalog-backup -o "$work/catalog.db" >/dev/null || fail "catalog backup failed"
[ "$(head -c 15 "$work/catalog.db")" = "SQLite format 3" ] || fail "the catalog backup is not a SQLite file"
adm key add --user e2e-bot --name k2 --vault default >/dev/null
# The catalog lives on the volume: a restart keeps it and the seed does not overwrite it.
kill "$apf_pid" 2>/dev/null || true
wait "$apf_pid" 2>/dev/null || true
apf_pid=""
kill "$pf_pid" 2>/dev/null || true
wait "$pf_pid" 2>/dev/null || true
pf_pid=""
kubectl -n "$NS" delete pod obs-srv-0 --wait=true
kubectl -n "$NS" rollout status statefulset/obs-srv --timeout=240s
kubectl -n "$NS" wait --for=condition=Ready pod/obs-srv-0 --timeout=60s
export OBS_ADMIN_URL="http://127.0.0.1:$ADMIN_PORT"
admin_forward
unset OBS_ADMIN_URL
list=$(adm key list)
grep -q 'e2e-bot' <<<"$list" || fail "the admin change was lost across a pod restart"
audit=$(adm audit)
grep -q 'key.add' <<<"$audit" || fail "the audit was lost across a pod restart"
grep -q 'catalog.backup' <<<"$audit" || fail "the audit lacks the catalog backup"
spaces=$(adm space list --vault default)
grep -q 'imports/' <<<"$spaces" || fail "the space was lost across a pod restart"
adm logout >/dev/null || fail "admin logout failed"
! grep -q 'api_key:' "$work/xdg/obs-cli/config.yaml" || fail "logout left the admin key in the config"

log "all checks passed"
