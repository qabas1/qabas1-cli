#!/usr/bin/env bash
set -Eeuo pipefail
shopt -s inherit_errexit
umask 077
BASE=/srv/gh.runners
VERSION=2.2.0
log(){ printf '[INFO] %s\n' "$*" >&2; }
warn(){ printf '[WARN] %s\n' "$*" >&2; }
die(){ printf '[ERROR] %s\n' "$*" >&2; exit 1; }
help(){ cat <<'HELP'
Qabas Runner Manager v2.2.0
Usage: provisioning.sh COMMAND [RUNNER|all] [OPTION]
  scale api COUNT      Ensure COUNT dedicated API runners (scale up only)
  scale cli COUNT      Ensure COUNT dedicated CLI runners (scale up only)
  scale deploy COUNT   Ensure COUNT dedicated deploy runners (scale up only)
  enable-cli-deploy    Add cli,deploy labels to shared-01 and reconcile it
  plan                 Preview reconciliation (read-only)
  apply                Provision/reconcile configured runners
  list                 List desired configuration
  status               Local and remote status
  doctor               Diagnose host, permissions and registration
  docker               Grant Docker access; refresh idle services
  start NAME|all       Start managed services
  stop NAME|all        Stop services (refuse busy runners)
  restart NAME|all     Restart services (refuse busy runners)
  logs NAME [--follow] Show journal logs
  remove NAME --yes    Deregister and archive local files
  help | version
HELP
}
CMD=${1:-help}; TARGET=${2:-}; OPTION=${3:-}
case $CMD in help|-h|--help) help; exit;; version|--version) echo "$VERSION"; exit;; esac
case $CMD in scale|enable-cli-deploy|plan|apply|list|status|doctor|docker|start|stop|restart|logs|remove) ;; *) die "Unknown command: $CMD";; esac
[[ $EUID == 0 ]] || die 'Run as root'
[[ -d $BASE && ! -L $BASE && $(stat -c '%u:%a' "$BASE") == 0:755 ]] || die 'Base directory must be root-owned, mode 755'
for f in "$BASE/.env" "$BASE/runners.conf"; do
 [[ -f $f && ! -L $f && $(stat -c '%u:%a' "$f") == 0:600 ]] || die "Require root-owned mode 600: $f"
done
# .env is trusted root-owned Bash configuration, not arbitrary dotenv input.
unset GITHUB_PAT GITHUB_OWNER RUNNER_USER RUNNER_GROUP ENABLE_DOCKER
source "$BASE/.env"
: "${GITHUB_OWNER:=qabas1}" "${RUNNER_USER:=ghrunner}" "${RUNNER_GROUP:=qabas-ci}" "${ENABLE_DOCKER:=true}"
[[ $GITHUB_OWNER =~ ^[A-Za-z0-9-]+$ && $RUNNER_GROUP =~ ^[A-Za-z0-9_-]+$ && $RUNNER_USER =~ ^[a-z_][a-z0-9_-]*$ && $RUNNER_USER != root ]] || die 'Invalid configuration'
[[ $ENABLE_DOCKER == true || $ENABLE_DOCKER == false ]] || die 'ENABLE_DOCKER must be true or false'
export -n GITHUB_PAT 2>/dev/null || true
ORG="orgs/$GITHUB_OWNER/actions"; URL="https://github.com/$GITHUB_OWNER"
case $CMD in scale|enable-cli-deploy|apply|docker|start|stop|restart|remove) exec 9>/run/lock/qabas-runner-provision.lock; flock -n 9 || die 'Another management operation is running';; esac
declare -a NAMES=(); declare -A LABELS=()
while read -r n labels extra || [[ -n ${n:-} ]]; do
 [[ -z $n || $n == \#* ]] && continue
 [[ $n =~ ^[A-Za-z0-9_-]+$ && $n != all && ${labels:-} =~ ^[A-Za-z0-9_-]+(,[A-Za-z0-9_-]+)*$ && -z ${extra:-} ]] || die "Invalid config row: $n"
 [[ ! ${LABELS[$n]+yes} ]] || die "Duplicate runner: $n"
 NAMES+=("$n"); LABELS[$n]=$labels
done < "$BASE/runners.conf"
((${#NAMES[@]})) || die 'Empty configuration'
if [[ $CMD == list ]]; then for n in "${NAMES[@]}"; do printf '%s\t%s\n' "$n" "${LABELS[$n]}"; done; exit; fi
# Lock only mutations; children explicitly close fd 9 when invoking runner scripts.

if [[ $CMD == apply || $CMD == scale || $CMD == enable-cli-deploy ]]; then
 missing=(); for p in curl jq tar gzip git ca-certificates coreutils util-linux; do dpkg-query -W -f='${Status}' "$p" 2>/dev/null | grep -qx 'install ok installed' || missing+=("$p"); done
 if ((${#missing[@]})); then apt-get update; DEBIAN_FRONTEND=noninteractive apt-get install -y "${missing[@]}"; fi
fi
for c in jq curl systemctl stat; do command -v "$c" >/dev/null || die "Missing dependency: $c"; done
api(){
 local method=$1 endpoint=$2 body=${3:-}; local -a args=(--config - -sS --fail-with-body --connect-timeout 15 --max-time 90 -X "$method" -H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2026-03-10')
 [[ ${GITHUB_PAT:-} =~ ^[A-Za-z0-9_]+$ ]] || die 'Valid GITHUB_PAT required in .env'
 [[ -z $body ]] || args+=(-H 'Content-Type: application/json' --data "$body")
 printf 'header = "Authorization: Bearer %s"\n' "$GITHUB_PAT" | curl "${args[@]}" "https://api.github.com/$endpoint"
}
# Page through list endpoints; never assume a single page is complete.
collect(){
 local endpoint=$1 key=$2 page=1 data count result='[]'
 while :; do
  data=$(api GET "$endpoint?per_page=100&page=$page") || return 1
  count=$(jq -er --arg k "$key" '.[$k] | if type=="array" then length else error("invalid list") end' <<<"$data") || return 1
  result=$(jq -c --argjson old "$result" --arg k "$key" '$old + .[$k]' <<<"$data") || return 1
  ((count == 100)) || break
  ((page+=1))
 done
 printf '%s\n' "$result"
}
validate_group(){
 local groups group repos expected
 groups=$(collect "$ORG/runner-groups" runner_groups) || die 'Cannot list runner groups'
 group=$(jq -ce --arg n "$RUNNER_GROUP" '[.[]|select(.name==$n)] | if length==1 then .[0] else error("group missing or ambiguous") end' <<<"$groups") || die 'Create the configured runner group first'
 jq -e '.visibility=="selected" and .allows_public_repositories==false and .restricted_to_workflows==false' <<<"$group" >/dev/null || die 'Unsafe or incompatible runner group policy'
 GROUP_ID=$(jq -er '.id' <<<"$group")
 repos=$(collect "$ORG/runner-groups/$GROUP_ID/repositories" repositories) || die 'Cannot inspect group repository access'
 expected=$(jq -cn --arg o "$GITHUB_OWNER" '["qabas1-api","qabas1-dash","qabas1-app","qabas1-siraj_app","qabas1-cli","qabas1-deploy"]|map($o+"/"+.)|sort')
 jq -e --argjson expected "$expected" 'all(.[];.private==true) and ([.[].full_name]|sort)==$expected' <<<"$repos" >/dev/null || die 'Group must allow exactly the six private Qabas repositories'
}
enable_group_repositories(){
 local groups group id repo data repo_id
 groups=$(collect "$ORG/runner-groups" runner_groups) || die 'Cannot list runner groups'
 group=$(jq -ce --arg n "$RUNNER_GROUP" '[.[]|select(.name==$n)] | if length==1 then .[0] else error("group missing or ambiguous") end' <<<"$groups") || die 'Create the configured runner group first'
 jq -e '.visibility=="selected" and .allows_public_repositories==false and .restricted_to_workflows==false' <<<"$group" >/dev/null || die 'Unsafe or incompatible runner group policy'
 id=$(jq -er '.id' <<<"$group")
 for repo in qabas1-cli qabas1-deploy; do
  data=$(api GET "repos/$GITHUB_OWNER/$repo") || die "Cannot inspect $repo"
  jq -e --arg name "$GITHUB_OWNER/$repo" '.full_name==$name and .private==true' <<<"$data" >/dev/null || die "$repo must be the expected private repository"
  repo_id=$(jq -er '.id' <<<"$data")
  api PUT "$ORG/runner-groups/$id/repositories/$repo_id" >/dev/null || die "Cannot add $repo to runner group"
 done
}
enable_cli_deploy(){
 [[ -z $TARGET && -z $OPTION ]] || die 'Usage: enable-cli-deploy'
 [[ ${LABELS[shared-01]+yes} ]] || die 'shared-01 must be present in runners.conf'
 [[ ,${LABELS[shared-01]}, == *,qabas,* ]] || die 'shared-01 must have the qabas label'
 local_state shared-01
 [[ $STATE == registered ]] || die 'shared-01 must already be registered'
 local labels=${LABELS[shared-01]} label tmp
 for label in cli deploy; do
  [[ ,$labels, == *,$label,* ]] || labels+=",$label"
 done
 enable_group_repositories
 validate_group
 if [[ $labels != "${LABELS[shared-01]}" ]]; then
  tmp=$(mktemp "$BASE/.runners.conf.XXXXXXXX")
  # Preserve comments and ordering while replacing only the verified runner row.
  awk -v labels="$labels" '$1=="shared-01" && $2!="" {print "shared-01 " labels; next} {print}' "$BASE/runners.conf" > "$tmp"
  chmod 600 "$tmp"; mv -T "$tmp" "$BASE/runners.conf"
  LABELS[shared-01]=$labels
 fi
 reconcile shared-01
 log 'shared-01 now supports qabas1-cli and qabas1-deploy'
}
local_dir(){ [[ $1 =~ ^[A-Za-z0-9_-]+$ && $1 != all ]] || die 'Invalid runner name'; D="$BASE/$1"; [[ ! -L $D ]] || die "Symlink refused: $D"; }
local_state(){
 local_dir "$1"; ID=''; SVC=''; STATE=absent
 if [[ -f $D/.runner ]]; then
  [[ ! -L $D/.runner ]] || die 'Symlinked runner metadata refused'
  ID=$(jq -er '.agentId' "$D/.runner") || die "Invalid metadata: $D"
  [[ $ID =~ ^[0-9]+$ ]] || die 'Invalid runner ID'
  if ! jq -e --arg n "$1" --arg u "$URL" '.agentName==$n and (.gitHubUrl|rtrimstr("/"))==$u' "$D/.runner" >/dev/null; then STATE=conflict; return; fi
  STATE=registered
  if [[ -f $D/.service ]]; then
   SVC=$(cat "$D/.service")
   [[ $SVC =~ ^actions\.runner\.[A-Za-z0-9_.\\-]+\.service$ ]] || die 'Invalid service name'
   # Ensure the marker refers to a unit for this exact directory/user.
   [[ $(systemctl show -p WorkingDirectory --value "$SVC") == "$D" && $(systemctl show -p User --value "$SVC") == "$RUNNER_USER" ]] || { STATE=conflict; return; }
  fi
 elif [[ -d $D && -n $(ls -A "$D") ]]; then STATE=partial; fi
 if [[ -e /etc/systemd/system/gh-runner-$1.service ]]; then STATE=conflict; fi
}
remote(){ api GET "$ORG/runners/$1"; }
verify_remote(){
 REMOTE=$(remote "$ID") || die "Cannot verify remote runner $1 (ID $ID)"
 jq -e --arg n "$1" '.name==$n' <<<"$REMOTE" >/dev/null || die 'Remote identity mismatch'
}
idle(){ verify_remote "$1"; jq -e '.busy==false' <<<"$REMOTE" >/dev/null || die "$1 is busy; retry when idle"; }
check_member(){ local members; members=$(collect "$ORG/runner-groups/$GROUP_ID/runners" runners) || die 'Cannot inspect group membership'; jq -e --argjson id "$ID" 'any(.[];.id==$id)' <<<"$members" >/dev/null || die 'Runner is not in the intended group'; }
ensure_user(){
 id "$RUNNER_USER" >/dev/null 2>&1 || useradd --system --create-home --user-group --shell /bin/bash "$RUNNER_USER"
 [[ $(id -u "$RUNNER_USER") != 0 ]] || die 'Runner UID must not be zero'
}
ensure_docker(){
 command -v docker >/dev/null || die 'Docker is not installed'
 getent group docker >/dev/null || die 'Docker group missing'
 systemctl is-active --quiet docker.service || die 'Docker daemon is not active'
 if ! id -nG "$RUNNER_USER" | tr ' ' '\n' | grep -qx docker; then usermod -aG docker "$RUNNER_USER"; fi
 runuser -u "$RUNNER_USER" -- docker info >/dev/null || die 'Docker access failed for runner user'
}
# Detect the actual running systemd process group membership, not just /etc/group.
stale_docker(){
 local pid gid
 pid=$(systemctl show -p MainPID --value "$SVC"); [[ $pid =~ ^[1-9][0-9]*$ && -r /proc/$pid/status ]] || return 1
 gid=$(getent group docker | cut -d: -f3); [[ -n $gid ]] || return 1
 ! awk -v gid="$gid" '/^Groups:/{for(i=2;i<=NF;i++) if($i==gid) found=1} END{exit !found}' "/proc/$pid/status"
}
start_service(){
 local n=$1
 if [[ -z $SVC ]]; then
  [[ -f $D/svc.sh && ! -L $D/svc.sh ]] || die 'Missing official svc.sh'
  (cd "$D"; ./svc.sh install "$RUNNER_USER" </dev/null 9>&-)
  local_state "$n"; [[ $STATE == registered && -n $SVC ]] || die 'Cannot verify installed service'
 fi
 systemctl enable "$SVC" >/dev/null
 systemctl start "$SVC" || { journalctl -u "$SVC" -n 40 --no-pager >&2; die "Cannot start $SVC"; }
 sleep 2
 systemctl is-active --quiet "$SVC" || { journalctl -u "$SVC" -n 40 --no-pager >&2; die "Service not active: $SVC"; }
}
CACHE=''; PACKAGE=''; DEPS=false
trap '[[ -z ${CACHE:-} ]] || rm -rf -- "$CACHE"; unset GITHUB_PAT' EXIT
prepare_package(){
 [[ -z $PACKAGE ]] || return 0
 local arch metadata filename checksum download response
 case $(uname -m) in x86_64) arch=x64;; aarch64) arch=arm64;; *) die 'Unsupported architecture';; esac
 response=$(api GET "$ORG/runners/downloads") || die 'Runner download discovery failed'
 metadata=$(jq -ce --arg a "$arch" '[.[]|select(.os=="linux" and .architecture==$a)][0] // error("No compatible package")' <<<"$response") || die 'No compatible package'
 filename=$(jq -er '.filename' <<<"$metadata"); checksum=$(jq -er '.sha256_checksum' <<<"$metadata"); download=$(jq -er '.download_url' <<<"$metadata")
 [[ $filename =~ ^actions-runner-linux-[A-Za-z0-9._-]+\.tar\.gz$ && $checksum =~ ^[A-Fa-f0-9]{64}$ && $download == https://github.com/* ]] || die 'Invalid package metadata'
 CACHE=$(mktemp -d); PACKAGE="$CACHE/$filename"
 curl -fsSL --proto '=https' --proto-redir '=https' --retry 3 --connect-timeout 15 -o "$PACKAGE" "$download" || die 'Download failed'
 printf '%s  %s\n' "$checksum" "$PACKAGE" | sha256sum -c --status || die 'SHA-256 mismatch'
}
new_runner(){
 local n=$1 token response existing
 existing=$(collect "$ORG/runners" runners) || die 'Cannot check existing names'
 jq -e --arg n "$n" 'all(.[];.name!=$n)' <<<"$existing" >/dev/null || die "Remote name already exists: $n (no automatic replacement)"
 prepare_package
 mkdir -p "$D"; tar -xzf "$PACKAGE" --no-same-owner -C "$D"
 if [[ $DEPS == false ]]; then DEBIAN_FRONTEND=noninteractive bash "$D/bin/installdependencies.sh" </dev/null 9>&-; DEPS=true; fi
 chown -R "$RUNNER_USER:$(id -gn "$RUNNER_USER")" "$D"; chmod 700 "$D"
 response=$(api POST "$ORG/runners/registration-token") || die 'Registration token request failed'
 token=$(jq -er '.token' <<<"$response") || die 'Missing registration token'
 (cd "$D"; runuser -u "$RUNNER_USER" -- ./config.sh --unattended --url "$URL" --token "$token" --runnergroup "$RUNNER_GROUP" --name "$n" --labels "${LABELS[$n]}" --work _work </dev/null 9>&-)
 unset token response
 local_state "$n"; [[ $STATE == registered ]] || die 'Registration incomplete'
}
reconcile(){
 local n=$1 desired actual payload info
 local_state "$n"
 case $STATE in absent) new_runner "$n";; registered) ;; *) die "$n: $STATE; manual inspection required";; esac
 verify_remote "$n"; check_member
 desired=$(jq -cn --arg s "${LABELS[$n]}" '$s|split(",")|map(ascii_downcase)|unique')
 actual=$(jq -c '[.labels[]|select(.type=="custom")|.name|ascii_downcase]|unique' <<<"$REMOTE")
 if [[ $desired != "$actual" ]]; then
  idle "$n"; payload=$(jq -cn --argjson labels "$desired" '{labels:$labels}'); api PUT "$ORG/runners/$ID/labels" "$payload" >/dev/null || die 'Label synchronization failed'
 fi
 start_service "$n"
 if [[ $ENABLE_DOCKER == true ]] && stale_docker; then
  if info=$(remote "$ID") && jq -e '.busy==false' <<<"$info" >/dev/null; then systemctl restart "$SVC"; else warn "$n: Docker permission refresh deferred (busy or unavailable)"; fi
 fi
 log "$n reconciled"
}
select_targets(){
 if [[ $TARGET == all ]]; then SELECTED=("${NAMES[@]}"); else [[ -n $TARGET && ${LABELS[$TARGET]+yes} ]] || die 'Specify configured runner name or all'; SELECTED=("$TARGET"); fi
}
status(){
 local n info active
 for n in "${NAMES[@]}"; do
  local_state "$n"; active='-'; info='-'
  if [[ -n $SVC ]]; then active=$(systemctl is-active "$SVC" || true); fi
  if [[ $STATE == registered ]]; then
   if info=$(remote "$ID"); then info=$(jq -r '[.status,(.busy|tostring),([.labels[].name]|join(","))]|@tsv' <<<"$info"); else info='API unavailable'; fi
  fi
  printf '%s\t%s\t%s\t%s\n' "$n" "$STATE" "$active" "$info"
 done
}
scale_runners(){
 [[ $TARGET == api || $TARGET == cli || $TARGET == deploy ]] && [[ $OPTION =~ ^[1-9][0-9]?$ ]] || die 'Usage: scale api|cli|deploy COUNT (1-99)'
 local count=$((10#$OPTION)) n i=1 current=0 tmp
 local -a dedicated=()
 for n in "${NAMES[@]}"; do
  if [[ $n =~ ^${TARGET}-[0-9]+$ && ${LABELS[$n]} == qabas,$TARGET ]]; then
   dedicated+=("$n"); ((current+=1))
  fi
 done
 ((count >= current)) || die "Scale-down is not automatic ($current configured); use explicit removal instead"
 validate_group; ensure_user
 [[ $ENABLE_DOCKER == false ]] || ensure_docker
 # Preserve current configuration and reserve new names before provisioning.
 # A failed registration leaves the desired state available for retry.
 while ((current < count)); do
  printf -v n '%s-%02d' "$TARGET" "$i"; ((i+=1))
  [[ ! ${LABELS[$n]+yes} && ! -e $BASE/$n && ! -L $BASE/$n && ! -e /etc/systemd/system/gh-runner-$n.service ]] || continue
  tmp=$(mktemp "$BASE/.runners.conf.XXXXXXXX")
  if ! { cat "$BASE/runners.conf"; printf '\n%s %s\n' "$n" "qabas,$TARGET"; } > "$tmp"; then rm -f "$tmp"; die 'Cannot update configuration'; fi
  chmod 600 "$tmp"; mv -T "$tmp" "$BASE/runners.conf"
  LABELS[$n]="qabas,$TARGET"; NAMES+=("$n"); dedicated+=("$n"); ((current+=1))
  log "Added desired runner: $n"
 done
 # Reconcile only the selected dedicated runners. Existing healthy services are not restarted.
 for n in "${dedicated[@]}"; do reconcile "$n"; done
 log "Configured $current dedicated $TARGET runners; shared capacity unchanged"
}
case $CMD in
 scale) scale_runners;;
 enable-cli-deploy) enable_cli_deploy;;
 plan)
  validate_group
  for n in "${NAMES[@]}"; do
   local_state "$n"
   case $STATE in absent) echo "$n: install (subject to remote-name check)";; registered) verify_remote "$n"; check_member; echo "$n: reconcile labels/service/Docker permissions; busy=$(jq -r .busy <<<"$REMOTE")";; *) echo "$n: BLOCKED ($STATE)";; esac
  done;;
 apply)
  validate_group; ensure_user
  [[ $ENABLE_DOCKER == false ]] || ensure_docker
  for n in "${NAMES[@]}"; do reconcile "$n"; done
  status;;
 status) printf 'NAME\tLOCAL\tSERVICE\tGITHUB_STATUS\tBUSY\tLABELS\n'; status;;
 doctor)
  uname -a; free -h; df -h "$BASE"; df -i "$BASE"
  if id "$RUNNER_USER"; then
   if command -v docker >/dev/null; then runuser -u "$RUNNER_USER" -- docker info --format '{{.ServerVersion}}' || warn 'Docker access failed'; fi
  else warn 'Runner user missing'; fi
  validate_group; status;;
 docker)
  ensure_user; ensure_docker
  for n in "${NAMES[@]}"; do
   local_state "$n"; [[ $STATE == registered && -n $SVC ]] || continue
   if systemctl is-active --quiet "$SVC" && stale_docker; then
    if info=$(remote "$ID") && jq -e --arg n "$n" '.name==$n and .busy==false' <<<"$info" >/dev/null; then systemctl restart "$SVC"; log "Refreshed Docker groups: $n"; else warn "$n: refresh deferred (busy or unavailable)"; fi
   fi
  done;;
 start|stop|restart)
  select_targets
  for n in "${SELECTED[@]}"; do
   local_state "$n"; [[ $STATE == registered && -n $SVC ]] || die "No verified service for $n"
   if [[ $CMD != start ]]; then idle "$n"; fi
   systemctl "$CMD" "$SVC"
  done;;
 logs)
  [[ -n $TARGET && $TARGET != all ]] || die 'Specify one runner'
  local_state "$TARGET"; [[ $STATE == registered && -n $SVC ]] || die 'No verified service'
  if [[ $OPTION == --follow ]]; then journalctl -u "$SVC" -n 100 -f; else journalctl -u "$SVC" -n 100 --no-pager; fi;;
 remove)
  [[ -n $TARGET && $TARGET != all && $OPTION == --yes ]] || die 'Usage: remove NAME --yes'
  local_state "$TARGET"; [[ $STATE == registered ]] || die 'Only verified organization registrations can be removed'
  idle "$TARGET"
  if [[ -n $SVC ]]; then (cd "$D"; ./svc.sh stop 9>&-; ./svc.sh uninstall 9>&-); fi
  response=$(api POST "$ORG/runners/remove-token") || die 'Cannot request removal token'
  token=$(jq -er '.token' <<<"$response")
  (cd "$D"; runuser -u "$RUNNER_USER" -- ./config.sh remove --unattended --token "$token" </dev/null 9>&-)
  unset token response
  mkdir -p "$BASE/.archive"; chmod 700 "$BASE/.archive"
  mv -T "$D" "$BASE/.archive/$TARGET.$(date +%Y%m%d%H%M%S).$$"
  log "Removed $TARGET; files archived. Remove its runners.conf entry to prevent reinstallation.";;
esac
