#!/usr/bin/env bash
set -euo pipefail

if [[ $EUID -eq 0 ]]; then
  PATH=/usr/bin:/bin:/usr/sbin:/sbin
fi

os=$(/usr/bin/uname -s)
label=dev.the-broker.daemon
root_dir=/var/db/the-broker
run_dir=$root_dir/run
manifest=$root_dir/installed
lib_dir=/usr/local/lib/the-broker
binary=$lib_dir/the-broker
tui_dest=$lib_dir/broker-approve
plist=/Library/LaunchDaemons/$label.plist
previous_plist=$lib_dir/$label.plist.previous
etc_dir=/etc/the-broker
wrapper=/usr/local/bin/broker-umask-exec
sock=$run_dir/exec.sock
approve=$run_dir/approve.sock
rex_files=(/etc/sudoers.d/broker-rex "$lib_dir/broker-rex" "$lib_dir/broker-rex-bridge" "$lib_dir/broker-rex-adapter")
gcloud_label=dev.the-broker.gcloud-update
gcloud_update=/usr/local/sbin/broker-gcloud-update
gcloud_plist=/Library/LaunchDaemons/$gcloud_label.plist
gcloud_trees=$lib_dir/gcloud
gcloud_managed=/usr/local/bin/gcloud
gcloud_files=("$gcloud_plist" "$gcloud_update" /var/log/broker-gcloud-update.log)
start_timeout=${START_TIMEOUT:-30}
check_marker=broker-policy-check-v1

die() {
  echo "install: $*" >&2
  exit 1
}

refuse() {
  die "$* Nothing was changed."
}

usage="usage: sudo bash deploy/macos/install.sh --agent USER [--operator NAME] [--runner NAME] [--webhook NAME] [--group NAME]
       [--binary PATH] [--tui PATH] [--op PATH] [--aws PATH] [--gcloud PATH] [--gh PATH] [--example-policy]
       [--rex-user USER] [--with-gcloud] [--dry-run]
   or: sudo bash deploy/macos/install.sh --uninstall [--dry-run]"

operator=operator runner=agentrun webhook=brokerhook group=broker agent=""
source_binary="" source_tui="" dry_run="" uninstall="" example_policy="" rex_user="" with_gcloud=""
op_path=/usr/local/bin/op aws_path=/usr/local/bin/aws gcloud_path=$gcloud_managed gh_path=/usr/local/bin/gh
while (($#)); do
  case $1 in
    --dry-run) dry_run=1; shift; continue ;;
    --uninstall) uninstall=1; shift; continue ;;
    --example-policy) example_policy=1; shift; continue ;;
    --with-gcloud) with_gcloud=1; shift; continue ;;
    --accept-gcp-profiles) refuse "--accept-gcp-profiles is gone, because this daemon always uses the policy's gcp_profiles; run the same command without it." ;;
  esac
  (($# > 1)) || die "$usage"
  case $1 in
    --agent) agent=$2 ;;
    --operator) operator=$2 ;;
    --runner) runner=$2 ;;
    --webhook) webhook=$2 ;;
    --group) group=$2 ;;
    --binary) source_binary=$2 ;;
    --tui) source_tui=$2 ;;
    --op) op_path=$2 ;;
    --aws) aws_path=$2 ;;
    --gcloud) gcloud_path=$2 ;;
    --gh) gh_path=$2 ;;
    --rex-user) rex_user=$2 ;;
    *) die "$usage" ;;
  esac
  shift 2
done

[[ $os == Darwin ]] || refuse "this installer is for macOS; on Linux run deploy/install-daemon.sh."
[[ $EUID -eq 0 || -n $dry_run ]] || refuse "must run as root (sudo bash deploy/macos/install.sh), or with --dry-run."

prefix=""
[[ -z $dry_run || $EUID -eq 0 ]] || prefix=${DRY_RUN_PREFIX:-}

repo_root=$(realpath "$(dirname "$(realpath "$0")")/../..")

run() {
  if [[ -n $dry_run ]]; then
    printf '+'
    printf ' %q' "$@"
    printf '\n'
  else
    "$@"
  fi
}

uid_mode() {
  if [[ $os == Darwin ]]; then
    /usr/bin/stat -f '%u %Mp%Lp' "$1"
  else
    stat -c '%u %a' "$1"
  fi
}

owner_mode() {
  local facts
  if [[ $os != Darwin ]]; then
    stat -c '%U:%G %a' "$1"
    return
  fi
  facts=$(/usr/bin/stat -f '%Su:%Sg %Mp%Lp' "$1") || return
  echo "${facts/ 0/ }"
}

acl_grants_write() {
  local listing
  [[ $os == Darwin ]] || return 1
  listing=$(/bin/ls -lde "$1") || return 0
  grep -Eq '^ *[0-9]+: .* allow .*(write|append|add_file|add_subdirectory|delete|chown)' <<<"$listing"
}

untrusted() {
  local path=$1 uid perm
  read -r uid perm <<<"$(uid_mode "$path")"
  [[ -n $uid && -n $perm ]] || { echo "the owner and mode of $path cannot be read"; return 0; }
  perm=$((8#$perm))
  [[ $trusted_uids != *" $uid "* ]] && { echo "$path is owned by uid $uid"; return 0; }
  acl_grants_write "$path" && { echo "$path has an access control list that grants write access"; return 0; }
  if (( perm & 022 )); then
    [[ -d $path && $uid -eq 0 ]] && (( perm & 01000 )) && return 1
    echo "$path is group- or world-writable"
    return 0
  fi
  return 1
}

require_trusted() {
  local path problem
  path=$(realpath "$1")
  while :; do
    if problem=$(untrusted "$path"); then
      refuse "refusing to use $1: $problem."
    fi
    [[ $path == / ]] && break
    path=$(dirname "$path")
  done
}

nearest_existing() {
  local path=$1
  while [[ ! -e $path ]]; do path=$(dirname "$path"); done
  echo "$path"
}

loaded() {
  launchctl print "system/${1:-$label}" >/dev/null 2>&1
}

recorded() {
  [[ -f $prefix$manifest ]] && grep -qxF "$1 $2" "$prefix$manifest"
}

record() {
  recorded "$1" "$2" && return 0
  if [[ -n $dry_run ]]; then
    echo "+ record '$1 $2' in $manifest"
  else
    echo "$1 $2" >>"$manifest"
  fi
}

record_new_file() {
  [[ -e $prefix$1 ]] || record file "$1"
}

recorded_values() {
  awk -v kind="$1" '$1 == kind { sub(/^[^ ]+ /, ""); print }' "$prefix$manifest"
}

remove_if_present() {
  [[ ! -e $prefix$1 && ! -L $prefix$1 ]] || run rm -f "$1"
}

remove_if_empty() {
  [[ -d $prefix$1 ]] || return 0
  if [[ -n $dry_run ]]; then
    run rmdir "$1"
  else
    rmdir "$1" 2>/dev/null || echo "kept $1, which is not empty"
  fi
}

our_gcloud() {
  [[ -f $prefix$gcloud_managed && ! -L $prefix$gcloud_managed ]] && grep -qF "exec $gcloud_trees/" "$prefix$gcloud_managed"
}

remove_gcloud() {
  local path
  recorded tree "$gcloud_trees" || return 0
  ! loaded "$gcloud_label" || run launchctl bootout "system/$gcloud_label"
  for path in "${gcloud_files[@]}"; do
    ! recorded file "$path" || remove_if_present "$path"
  done
  ! our_gcloud || run rm -f "$gcloud_managed"
  [[ ! -d $prefix$gcloud_trees ]] || run rm -rf "$gcloud_trees"
}

remove_installed() {
  local path member shared_group
  if [[ ! -f $prefix$manifest ]]; then
    echo "install: there is no $manifest; this installer recorded nothing, so nothing is removed"
    return
  fi
  trusted_uids=" 0 "
  [[ -z $dry_run ]] || trusted_uids+="$EUID "
  require_trusted "$prefix$manifest"
  loaded && run launchctl bootout "system/$label"
  remove_gcloud
  while IFS= read -r path; do
    [[ $path != /etc/sudoers.d/* ]] || remove_if_present "$path"
  done < <(recorded_values file)
  while IFS= read -r path; do
    [[ $path == /etc/sudoers.d/* ]] || remove_if_present "$path"
  done < <(recorded_values file)
  for path in "$sock" "$approve"; do remove_if_present "$path"; done
  remove_if_empty "$run_dir/empty-cwd"
  remove_if_empty "$run_dir"
  remove_if_empty "$etc_dir/curlhome"
  remove_if_empty "$etc_dir"
  remove_if_empty "$lib_dir"
  while read -r shared_group member; do
    [[ -z $member ]] || run dseditgroup -o edit -d "$member" -t user "$shared_group"
  done < <(recorded_values member)
  while IFS= read -r path; do
    [[ ! -d $prefix$path ]] || run chown root:wheel "$path"
  done < <(recorded_values home)
  while IFS= read -r path; do
    ! dscl . -read "/Users/$path" UniqueID >/dev/null 2>&1 || run dscl . -delete "/Users/$path"
  done < <(recorded_values user)
  while IFS= read -r path; do
    ! dscl . -read "/Groups/$path" PrimaryGroupID >/dev/null 2>&1 || run dscl . -delete "/Groups/$path"
  done < <(recorded_values group)
  echo "kept, and now readable by root only:"
  recorded_values home | sed 's/^/  /'
  echo "The policy, .env, grants and audit are in the operator home and its run directory. Nothing in them was deleted."
  run rm -f "$manifest"
}

if [[ -n $uninstall ]]; then
  remove_installed
  exit 0
fi

[[ -n $agent ]] || die "$usage"
for name in "$agent" "$operator" "$runner" "$webhook" "$group"; do
  [[ $name =~ ^[a-z_][a-z0-9_-]{0,30}$ && $name != root && $name != run && $name != installed ]] || refuse "'$name' is not a usable user or group name."
done
[[ $(printf '%s\n' "$agent" "$operator" "$runner" "$webhook" | sort -u | grep -c .) == 4 ]] || refuse "the agent, operator, runner and webhook users must be four different users."

operator_home=$root_dir/$operator
runner_home=$root_dir/$runner
webhook_home=$root_dir/$webhook
policy=$operator_home/policy.yaml

trusted_uids=" 0 ${SUDO_UID:-} "
[[ -z $dry_run ]] || trusted_uids+="$EUID "
if [[ -z $source_binary ]]; then
  source_binary=$repo_root/dist/go/darwin-arm64/the-broker
fi
[[ $source_binary == /* ]] || source_binary=$PWD/$source_binary
source_rex=$repo_root/bin/broker-rex
[[ -f $source_binary ]] || refuse "there is no $source_binary; build it with tools/build-go.sh."
[[ -z $rex_user || -f $source_rex ]] || refuse "there is no $source_rex; build it with (cd rex && CGO_ENABLED=0 go build -o ../bin/broker-rex .)."
for source in "$source_binary" ${rex_user:+"$source_rex"}; do
  case $(od -An -tx1 -N4 "$source" | tr -d ' \n') in
    cffaedfe | cafebabe) ;;
    *) refuse "$source is not a macOS binary." ;;
  esac
done
if [[ -z $source_tui && -f $repo_root/bin/broker-approve ]]; then
  source_tui=$repo_root/bin/broker-approve
fi
sources=("$source_binary" "$repo_root/deploy/macos/$label.plist" "$repo_root/deploy/install-isolation.sh" "$repo_root/deploy/install-root-access.sh")
sources+=("$repo_root/deploy/the-broker-gitconfig" "$repo_root/deploy/sudoers.d/broker-sudo")
for name in broker-sudo-exec broker-umask-exec runner.py perplexity-api tailscale-api gemini-image; do
  sources+=("$repo_root/host/$name")
done
[[ ! -e $repo_root/host/nr-api ]] || sources+=("$repo_root/host/nr-api")
[[ -z $source_tui ]] || sources+=("$source_tui")
[[ -z $rex_user ]] || sources+=("$source_rex" "$repo_root/host/broker-rex-panel" "$repo_root/host/broker-rex-bridge")
[[ -z $with_gcloud ]] || sources+=("$repo_root/host/broker-gcloud-update" "$repo_root/deploy/macos/$gcloud_label.plist")
[[ -z $example_policy ]] || sources+=("$repo_root/policy.example.yaml")
for source in "${sources[@]}"; do
  [[ -f $source ]] || refuse "there is no $source."
  require_trusted "$source"
done

trusted_uids=" 0 "
[[ -z $prefix ]] || trusted_uids+="$EUID "
for directory in "$lib_dir" "$root_dir" /Library/LaunchDaemons /usr/local/bin /usr/local/sbin /etc/sudoers.d; do
  require_trusted "$(nearest_existing "$prefix$directory")"
done

trusted_uids=" 0 "
for tool in "$op_path" "$aws_path" "$gcloud_path" "$gh_path"; do
  [[ $tool =~ ^/[A-Za-z0-9._/+-]+$ ]] || refuse "'$tool' is not a plain absolute path."
done
for tool in "$op_path" "$gh_path"; do
  [[ -f $tool && -x $tool ]] || refuse "there is no $tool. Install a root-owned copy (sudo install -o root -g wheel -m 0755 <your $(basename "$tool")> $tool), or name one with --$(basename "$tool")."
done
if [[ -n $with_gcloud ]]; then
  [[ $gcloud_path == "$gcloud_managed" ]] || refuse "--with-gcloud installs $gcloud_managed, so it cannot be used with --gcloud."
  [[ ! -e $prefix$gcloud_managed && ! -L $prefix$gcloud_managed ]] || our_gcloud \
    || refuse "there is a $gcloud_managed that this installer did not make; move it away, or leave out --with-gcloud."
fi
for tool in "$op_path" "$aws_path" "$gcloud_path" "$gh_path"; do
  if [[ -n $with_gcloud && $tool == "$gcloud_managed" && ! -e $tool ]]; then
    continue
  elif [[ -e $tool ]]; then
    require_trusted "$(dirname "$tool")"
    require_trusted "$tool"
  else
    echo "note: $tool is not installed; brokered access that needs it fails until it is, root-owned"
  fi
done

users=$(dscl . -list /Users UniqueID) || refuse "the user list cannot be read."
primaries=$(dscl . -list /Users PrimaryGroupID) || refuse "the users' groups cannot be read."
groups_list=$(dscl . -list /Groups PrimaryGroupID) || refuse "the group list cannot be read."
[[ -n $users && -n $primaries && -n $groups_list ]] || refuse "the directory service listed no users or groups."

lookup() {
  awk -v key="$1" '$1 == key { print $2; exit }' <<<"$2"
}

holders() {
  awk -v value="$1" '$2 == value { print $1 }' <<<"$2" | tr '\n' ' ' | sed 's/ $//'
}

attribute() {
  local out
  out=$(dscl . -read "$1" "$2" 2>/dev/null) || return 0
  [[ $out == *"$2:"* ]] || return 0
  printf '%s' "${out#*"$2":}" | tr '\n' ' ' | sed 's/^ *//; s/ *$//'
}

is_member() {
  [[ " $(attribute "/Groups/$2" GroupMembership) " == *" $1 "* ]]
}

is_admin() {
  local answer
  answer=$(dseditgroup -o checkmember -m "$1" admin 2>/dev/null) || true
  case $answer in
    "yes "*) return 0 ;;
    "no "*) return 1 ;;
    *) refuse "it cannot be told whether $1 is an administrator." ;;
  esac
}

primary_group() {
  echo "broker-$1"
}

check_group() {
  local name=$1 allowed=" $2 " primary_holders=$3 gid member held
  gid=$(lookup "$name" "$groups_list")
  [[ -n $gid ]] || return 0
  ((gid > 0 && gid < 500)) || refuse "group $name exists with gid $gid, and one below 500 is expected."
  [[ $(holders "$gid" "$groups_list") == "$name" ]] || refuse "gid $gid of group $name is shared by: $(holders "$gid" "$groups_list")."
  [[ -z $(attribute "/Groups/$name" NestedGroups) ]] || refuse "group $name has nested groups."
  for member in $(attribute "/Groups/$name" GroupMembership); do
    [[ $allowed == *" $member "* ]] || refuse "group $name exists and has a member this installer did not expect: $member."
  done
  for held in $(holders "$gid" "$primaries"); do
    [[ $held == "$primary_holders" ]] || refuse "group $name is the primary group of $held."
  done
}

differs() {
  refuse "user $1 exists and is not what this installer makes: $2. It will not change someone else's account."
}

check_user() {
  local name=$1 home=$2 uid gid
  uid=$(lookup "$name" "$users")
  [[ -n $uid ]] || return 0
  ((uid > 0 && uid < 500)) || differs "$name" "its uid is $uid, not below 500"
  [[ $(holders "$uid" "$users") == "$name" ]] || differs "$name" "uid $uid is also used by $(holders "$uid" "$users")"
  gid=$(lookup "$(primary_group "$name")" "$groups_list")
  [[ -n $gid && $(lookup "$name" "$primaries") == "$gid" ]] || differs "$name" "its primary group is not $(primary_group "$name")"
  [[ $(attribute "/Users/$name" IsHidden) == 1 ]] || differs "$name" "it is not hidden"
  [[ $(attribute "/Users/$name" NFSHomeDirectory) == "$home" ]] || differs "$name" "its home is not $home"
  [[ $(attribute "/Users/$name" UserShell) == /usr/bin/false ]] || differs "$name" "its shell is not /usr/bin/false"
  [[ $(attribute "/Users/$name" Password) == '*' && -z $(attribute "/Users/$name" AuthenticationAuthority) ]] || differs "$name" "it can log in with a password"
  ! is_admin "$name" || differs "$name" "it is an administrator"
}

agent_uid=$(lookup "$agent" "$users")
[[ -n $agent_uid ]] || refuse "there is no user '$agent'; --agent names the existing agent user."
((agent_uid > 0)) || refuse "the agent user cannot be uid 0."
webhook_uid=$(lookup "$webhook" "$users")
if [[ -n $webhook_uid ]]; then
  for other in "$agent" "$operator" "$runner"; do
    [[ $(lookup "$other" "$users") != "$webhook_uid" ]] \
      || refuse "the webhook user $webhook has uid $webhook_uid, which is also ${other}'s; ASK_FILER_UNITS would let it file asks."
  done
fi
[[ $(holders "$agent_uid" "$users") == "$agent" ]] || refuse "the agent's uid $agent_uid is also used by: $(holders "$agent_uid" "$users")."
! is_admin "$agent" || refuse "$agent is an administrator, so it can use sudo and read every home."
if [[ -n $rex_user ]]; then
  [[ $rex_user =~ ^[a-z_][a-zA-Z0-9._-]*$ ]] || refuse "'$rex_user' is not a usable user name."
  rex_uid=$(lookup "$rex_user" "$users")
  [[ -n $rex_uid ]] && ((rex_uid >= 500)) || refuse "--rex-user names the person who approves, and '$rex_user' is not a login user."
  [[ $rex_uid != "$agent_uid" ]] || refuse "--rex-user cannot be the agent."
fi

for name in "$operator" "$runner" "$webhook"; do
  [[ $group != "$(primary_group "$name")" ]] || refuse "--group must not be a user's own group."
  check_group "$(primary_group "$name")" "$name" "$name"
done
check_group "$group" "$agent $operator $webhook" ""
check_user "$operator" "$operator_home"
check_user "$runner" "$runner_home"
check_user "$webhook" "$webhook_home"

used_ids=$(
  awk '{ print $2 }' <<<"$users"
  awk '{ print $2 }' <<<"$groups_list"
)
taken=" "

free_id() {
  local id
  for ((id = 420; id < 500; id++)); do
    if ! grep -qx "$id" <<<"$used_ids" && [[ $taken != *" $id "* ]]; then
      echo "$id"
      return
    fi
  done
  refuse "there is no free uid and gid between 420 and 499."
}

home_owner() {
  if [[ -n $prefix ]] || [[ ! -d $1 ]]; then
    return
  fi
  /usr/bin/stat -f %u "$1"
}

for name in "$operator" "$runner" "$webhook"; do
  owned_by=$(home_owner "$root_dir/$name")
  [[ -n $owned_by && $owned_by != 0 ]] || continue
  [[ $(lookup "$name" "$users") == "$owned_by" ]] || refuse "$root_dir/$name belongs to uid $owned_by; give it to root (sudo chown root:wheel $root_dir/$name) if it is this installer's."
done
for name in "$operator" "$runner" "$webhook"; do
  [[ -d $prefix$root_dir/$name && $(home_owner "$root_dir/$name") == 0 ]] || continue
  [[ -z $(find "$root_dir/$name" -type f -links +1 -print -quit) ]] || refuse "$root_dir/$name holds a file with more than one hard link, so it will not be handed back to a user."
done

operator_uid="" operator_gid="" runner_uid="" runner_gid="" webhook_gid=""
for role in operator runner webhook; do
  name=${!role}
  uid=$(lookup "$name" "$users")
  gid=$(lookup "$(primary_group "$name")" "$groups_list")
  if [[ -z $gid ]]; then
    gid=$(free_id)
    taken+="$gid "
  fi
  if [[ -z $uid ]]; then
    if grep -qx "$gid" <<<"$(awk '{ print $2 }' <<<"$users")" || [[ $taken == *" u$gid "* ]]; then
      uid=$(free_id)
    else
      uid=$gid
    fi
    taken+="$uid u$uid "
  fi
  printf -v "${role}_uid" '%s' "$uid"
  printf -v "${role}_gid" '%s' "$gid"
done
shared_gid=$(lookup "$group" "$groups_list")
if [[ -z $shared_gid ]]; then
  shared_gid=$(free_id)
  taken+="$shared_gid "
fi

[[ $webhook_uid != "$agent_uid" && $webhook_uid != "$operator_uid" && $webhook_uid != "$runner_uid" ]] \
  || refuse "the webhook uid $webhook_uid is also the agent's, operator's or runner's."

for kind in broker runner exec ${rex_user:+rex}; do
  BROKER_USER=$operator BROKER_RUNNER_USER=$runner BROKER_AGENT_USER=$agent BROKER_REX_USER=$rex_user /bin/bash "$repo_root/deploy/install-root-access.sh" "--print-$kind-sudoers" Darwin \
    | visudo -c -f - >/dev/null || refuse "visudo refuses the $kind sudoers fragment."
done

check_policy() (
  cd /
  local site=$operator_home/config/site.json
  LC_ALL=C grep -qaF -- "$check_marker" "$source_binary" || refuse "$source_binary has no policy-check command, so it was not run; build it again with tools/build-go.sh."
  if [[ $EUID -ne 0 ]]; then
    env POLICY_PATH="$prefix$policy" BROKER_SITE_CONFIG="$prefix$site" "$source_binary" policy-check "$prefix$policy" "$prefix$site"
    return
  fi
  [[ -n ${SUDO_USER:-} && $SUDO_USER != root ]] || refuse "run this with sudo from your own account: the policy check runs your build, and never as root."
  scratch=$(mktemp -d /tmp/broker-policy.XXXXXX)
  trap 'rm -rf "$scratch"' EXIT
  cp "$policy" "$scratch/policy.yaml"
  [[ ! -f $site ]] || cp "$site" "$scratch/site.json"
  chown -R "$SUDO_USER" "$scratch"
  sudo -n -H -u "$SUDO_USER" env POLICY_PATH="$scratch/policy.yaml" BROKER_SITE_CONFIG="$scratch/site.json" \
    "$source_binary" policy-check "$scratch/policy.yaml" "$scratch/site.json"
)

has_policy=""
if [[ -n $prefix$dry_run && -d $prefix$operator_home && ! -x $prefix$operator_home ]]; then
  has_policy=unknown
  echo "note: $operator_home cannot be read without root, so this dry run cannot see or check the installed policy; use sudo for that"
elif [[ -f $prefix$policy ]]; then
  has_policy=1
  echo "install: checking the installed policy before anything changes"
  status=0
  check_policy || status=$?
  [[ $status == 0 ]] || refuse "the policy check failed (exit $status)."
fi
if [[ -z $has_policy && -z $example_policy ]] && loaded; then
  refuse "$label is loaded but there is no $policy."
fi

text_of_plist() {
  sed -e "s|@OPERATOR_HOME@|$operator_home|g" -e "s|@OPERATOR@|$operator|g" -e "s|@RUNNER_HOME@|$runner_home|g" -e "s|@RUNNER@|$runner|g" \
    -e "s|@OP@|$op_path|g" -e "s|@AWS@|$aws_path|g" -e "s|@GCLOUD@|$gcloud_path|g" \
    -e "s|@WEBHOOK_UID@|$webhook_uid|g" -e "s|@AGENT_UID@|$agent_uid|g" "$repo_root/deploy/macos/$label.plist"
}

ensure_group() {
  local name=$1 gid=$2
  [[ -z $(lookup "$name" "$groups_list") ]] || return 0
  record group "$name"
  run dscl . -create "/Groups/$name"
  run dscl . -create "/Groups/$name" PrimaryGroupID "$gid"
  run dscl . -create "/Groups/$name" Password '*'
}

ensure_user() {
  local name=$1 uid=$2 gid=$3 home=$4 full=$5 key value
  record home "$home"
  [[ -z $(lookup "$name" "$users") ]] || return 0
  record user "$name"
  run dscl . -create "/Users/$name"
  for key in "UniqueID $uid" "PrimaryGroupID $gid" "UserShell /usr/bin/false" "NFSHomeDirectory $home" "IsHidden 1" "Password *"; do
    value=${key#* }
    run dscl . -create "/Users/$name" "${key%% *}" "$value"
  done
  run dscl . -create "/Users/$name" RealName "$full"
}

ensure_member() {
  is_member "$1" "$group" && return 0
  record member "$group $1"
  run dseditgroup -o edit -a "$1" -t user "$group"
}

ensure_dir() {
  local path=$1 who=$2 mode=$3
  if [[ ! -d $prefix$path ]]; then
    run install -d -o "${who%:*}" -g "${who#*:}" -m "$mode" "$path"
    return
  fi
  [[ -z $prefix && $(owner_mode "$path") != "$who ${mode#0}" ]] || return 0
  run chown "$who" "$path"
  run chmod "$mode" "$path"
}

adopt_home() {
  local path=$1 who=$2
  [[ -d $prefix$path && $(home_owner "$path") == 0 ]] || return 0
  run chown -R -h "$who" "$path"
}

contents() {
  if [[ $1 == "<plist>" ]]; then
    text_of_plist
  else
    cat "$1"
  fi
}

changed=""
put() {
  local src=$1 dest=$2 who=$3 mode=$4 facts
  if [[ -f $prefix$dest ]] && cmp -s <(contents "$src" 2>/dev/null) "$prefix$dest"; then
    if [[ -n $prefix ]]; then
      facts=$(uid_mode "$prefix$dest")
      [[ ${facts#* } != "$mode" && ${facts#* } != "${mode#0}" ]] || { echo "unchanged $dest"; return 0; }
    else
      [[ $(owner_mode "$dest") != "$who ${mode#0}" ]] || { echo "unchanged $dest"; return 0; }
    fi
  fi
  changed=1
  run install -o "${who%:*}" -g "${who#*:}" -m "$mode" "$src" "$dest.new"
  run mv -f "$dest.new" "$dest"
  if [[ -n $dry_run ]]; then
    echo "===== write $dest ($who $mode) ====="
    if [[ $src == "<plist>" ]] || LC_ALL=C grep -qI . "$src"; then
      contents "$src"
    else
      echo "(binary, $(wc -c <"$src" | tr -d ' ') bytes, sha256 $(shasum -a 256 "$src" | cut -d' ' -f1))"
    fi
    echo "===== end $dest ====="
  fi
}

ensure_dir "$root_dir" root:wheel 0755
if [[ ! -f $prefix$manifest ]]; then
  run install -o root -g wheel -m 0644 /dev/null "$manifest"
fi

ensure_group "$group" "$shared_gid"
ensure_group "$(primary_group "$operator")" "$operator_gid"
ensure_group "$(primary_group "$runner")" "$runner_gid"
ensure_group "$(primary_group "$webhook")" "$webhook_gid"
ensure_user "$operator" "$operator_uid" "$operator_gid" "$operator_home" "the-broker operator"
ensure_user "$runner" "$runner_uid" "$runner_gid" "$runner_home" "the-broker runner"
ensure_user "$webhook" "$webhook_uid" "$webhook_gid" "$webhook_home" "the-broker webhooks"
for member in "$agent" "$operator" "$webhook"; do
  ensure_member "$member"
done

for role in operator runner webhook; do
  name=${!role}
  who=$name:$(primary_group "$name")
  adopt_home "$root_dir/$name" "$who"
  ensure_dir "$root_dir/$name" "$who" 0700
done
ensure_dir "$operator_home/run" "$operator:$(primary_group "$operator")" 0700
ensure_dir "$operator_home/config" "$operator:$(primary_group "$operator")" 0700
ensure_dir "$run_dir" "$operator:$group" 0750
if ! { [[ -d $prefix$run_dir ]] && { [[ -n $prefix ]] || grep -q "user:$runner allow search" <<<"$(/bin/ls -lde "$run_dir")"; }; }; then
  run chmod +a "user:$runner allow search" "$run_dir"
fi

for path in "$etc_dir/gitconfig" "$etc_dir/curlhome/.curlrc" "$lib_dir/runner.py" "$wrapper" \
  /usr/local/bin/perplexity-api /usr/local/bin/tailscale-api /usr/local/bin/gemini-image \
  /usr/local/sbin/broker-sudo-exec /etc/sudoers.d/broker-sudo /etc/sudoers.d/broker-runner /etc/sudoers.d/broker-exec; do
  record_new_file "$path"
done
[[ ! -e $repo_root/host/nr-api ]] || record_new_file /usr/local/bin/nr-api
for path in "${rex_files[@]}"; do
  if [[ -n $rex_user ]]; then
    record_new_file "$path"
  elif recorded file "$path"; then
    remove_if_present "$path"
  fi
done
if [[ -n $with_gcloud ]]; then
  record tree "$gcloud_trees"
  for path in "${gcloud_files[@]}"; do record_new_file "$path"; done
else
  remove_gcloud
fi

DRY_RUN=$dry_run DRY_RUN_PREFIX=$prefix BROKER_RUNNER_USER=$runner GH_PATH=$gh_path /bin/bash "$repo_root/deploy/install-isolation.sh"
DRY_RUN=$dry_run DRY_RUN_PREFIX=$prefix BROKER_USER=$operator BROKER_RUNNER_USER=$runner BROKER_AGENT_USER=$agent BROKER_REX_USER=$rex_user /bin/bash "$repo_root/deploy/install-root-access.sh"

[[ -d $prefix$lib_dir ]] || run install -d -o root -g wheel -m 0755 "$lib_dir"
for path in "$binary" "$binary.previous" "$plist" "$previous_plist"; do record file "$path"; done

if [[ -n $dry_run ]]; then
  rendered="<plist>"
else
  rendered=$(mktemp /tmp/broker-plist.XXXXXX)
  trap 'rm -f "$rendered"' EXIT
  text_of_plist >"$rendered"
  plutil -lint "$rendered" >/dev/null || die "the rendered plist is not valid; the daemon was not replaced."
fi

upgrade=""
if [[ -f $prefix$binary && -f $prefix$plist ]]; then
  if ! cmp -s "$source_binary" "$prefix$binary" || ! cmp -s <(text_of_plist) "$prefix$plist"; then
    upgrade=1
    run cp -p "$binary" "$binary.previous"
    run cp -p "$plist" "$previous_plist"
  fi
fi

put "$source_binary" "$binary" root:wheel 0755
put "$rendered" "$plist" root:wheel 0644
daemon_changed=$changed
if [[ -n $source_tui ]]; then
  record_new_file "$tui_dest"
  put "$source_tui" "$tui_dest" root:wheel 0755
else
  echo "note: bin/broker-approve is not built, so no terminal approver is installed"
fi
if [[ -n $rex_user ]]; then
  put "$source_rex" "$lib_dir/broker-rex-adapter" root:wheel 0755
  put "$repo_root/host/broker-rex-bridge" "$lib_dir/broker-rex-bridge" root:wheel 0755
  put "$repo_root/host/broker-rex-panel" "$lib_dir/broker-rex" root:wheel 0755
fi

[[ -f $prefix$operator_home/run/daemon.log ]] || run install -o "$operator" -g "$(primary_group "$operator")" -m 0600 /dev/null "$operator_home/run/daemon.log"
if [[ -z $has_policy && -n $example_policy ]]; then
  run install -o "$operator" -g "$(primary_group "$operator")" -m 0600 "$repo_root/policy.example.yaml" "$policy"
  if [[ -n $dry_run ]]; then
    echo "===== write $policy ($operator:$(primary_group "$operator") 0600) ====="
    cat "$repo_root/policy.example.yaml"
    echo "===== end $policy ====="
  fi
  has_policy=1
fi

echo
echo "left out on macOS: agent-tool-update (no macOS builds to fetch)"

if [[ -z $has_policy ]]; then
  cat <<EOF

install: there is no policy, so the daemon is NOT started. Everything else is in place. Create $policy, for example
  sudo install -o $operator -g $(primary_group "$operator") -m 0600 YOUR-POLICY.yaml $policy
and run this again (or run it with --example-policy to start from policy.example.yaml).
EOF
  exit 3
fi

bootstrap() {
  local attempt
  run launchctl enable "system/$1"
  for ((attempt = 0; attempt < 20; attempt++)); do
    run launchctl bootstrap system "$2" && return 0
    sleep 0.5
  done
  return 1
}

answers() {
  local deadline=$((SECONDS + start_timeout))
  while ((SECONDS <= deadline)); do
    if [[ -S $sock ]] && curl -fsS --max-time 2 --unix-socket "$sock" -o /dev/null http://localhost/status 2>/dev/null; then
      return 0
    fi
    sleep 0.5
  done
  return 1
}

start_daemon() {
  if loaded; then
    if [[ -z $daemon_changed ]]; then
      [[ -n $dry_run ]] || answers || run launchctl kickstart -k "system/$label"
      return 0
    fi
    run launchctl bootout "system/$label"
  fi
  bootstrap "$label" "$plist"
}

started=""
if start_daemon && { [[ -n $dry_run ]] || answers; }; then
  started=1
fi
if [[ -z $started ]]; then
  if [[ -n $upgrade ]]; then
    echo "install: the new daemon did not answer; putting the previous binary and plist back" >&2
    cp -p "$binary.previous" "$binary"
    cp -p "$previous_plist" "$plist"
    daemon_changed=1
    if start_daemon && answers; then
      die "the upgrade failed and the previous daemon is running again. See $operator_home/run/daemon.log"
    fi
    die "the upgrade failed AND the previous daemon does not answer. See $operator_home/run/daemon.log"
  fi
  loaded && launchctl bootout "system/$label"
  die "the daemon did not answer on $sock within ${start_timeout}s and was unloaded. See $operator_home/run/daemon.log"
fi

failures=0
expect() {
  local want=$1 text=$2 rc=0
  shift 2
  if [[ -n $dry_run ]]; then
    run "$@"
    echo "  expects exit $want: $text"
    return
  fi
  "$@" >/dev/null 2>&1 || rc=$?
  if [[ $rc == "$want" ]] || [[ $want == nonzero && $rc != 0 ]]; then
    echo "ok    $text"
  else
    echo "FAIL  $text (exit $rc)"
    failures=$((failures + 1))
  fi
}

connect='import socket,sys; sys.exit(socket.socket(socket.AF_UNIX).connect_ex(sys.argv[1]))'
denied=13

echo
echo "verification"
cd /
expect 0 "commands can be run as $agent, so the refusals below mean something" sudo -n -u "$agent" -- /usr/bin/true
expect nonzero "$agent cannot read the operator's home" sudo -n -u "$agent" -- /bin/ls "$operator_home"
expect 0 "$agent cannot use sudo" /bin/sh -c 'LC_ALL=C sudo -n -l -U "$1" 2>&1 | grep -q "is not allowed to run sudo"' sh "$agent"
expect 0 "the operator can open approve.sock, so the probe works" sudo -n -u "$operator" -- /usr/bin/python3 -I -c "$connect" "$approve"
expect "$denied" "$agent cannot open approve.sock" sudo -n -u "$agent" -- /usr/bin/python3 -I -c "$connect" "$approve"
expect 0 "$agent can open exec.sock" sudo -n -u "$agent" -- /usr/bin/python3 -I -c "$connect" "$sock"
expect 0 "$webhook can open exec.sock" sudo -n -u "$webhook" -- /usr/bin/python3 -I -c "$connect" "$sock"
expect 0 "commands can be run as $runner" sudo -n -u "$runner" -- /usr/bin/true
expect nonzero "$runner cannot read the operator's home" sudo -n -u "$runner" -- /bin/ls "$operator_home"
expect 0 "$runner can reach the daemon's pinned empty directory" sudo -n -u "$runner" -- /bin/test -d "$run_dir/empty-cwd"
expect 0 "the operator can run the wrapper as $runner, with a passed variable and the runner's HOME" \
  sudo -n -u "$operator" -- /usr/bin/env PROBE=1 /usr/bin/sudo -n --preserve-env=PROBE -u "$runner" -- "$wrapper" /bin/sh -c 'test "$PROBE" = 1 && test "$HOME" = "$0"' "$runner_home"
pane=""
if [[ -n $rex_user ]]; then
  pane='REX_BLOCK="$REX_BLOCK" '
  expect 2 "the operator reaches rex as $rex_user only through the bridge, which refuses to type into a pane" \
    sudo -n -u "$operator" -- /usr/bin/sudo -n -u "$rex_user" -- "$lib_dir/broker-rex-bridge" agent prompt
  expect 1 "the operator can run nothing else as $rex_user" sudo -n -u "$operator" -- /usr/bin/sudo -n -u "$rex_user" -- /usr/bin/true
  list=(sudo -n -u "$operator" -- /usr/bin/env SUDO_USER="$rex_user" "$lib_dir/broker-rex" agent list)
  if [[ -n $dry_run ]]; then
    run "${list[@]}"
  elif "${list[@]}" >/dev/null 2>&1; then
    echo "ok    the panel can list the rex sessions of $rex_user"
  else
    echo "note: rex did not answer as $rex_user; the Sessions tab needs it to be running"
  fi
fi
if [[ -n $with_gcloud ]]; then
  echo "fetching gcloud and its Python, about 80 MB the first time"
  ! loaded "$gcloud_label" || run launchctl bootout "system/$gcloud_label"
  put "$repo_root/host/broker-gcloud-update" "$gcloud_update" root:wheel 0755
  put "$repo_root/deploy/macos/$gcloud_label.plist" "$gcloud_plist" root:wheel 0644
  if run "$gcloud_update"; then
    expect 0 "$runner can run gcloud" \
      sudo -n -u "$runner" -- /usr/bin/env CLOUDSDK_CONFIG=/var/empty/gcloud CLOUDSDK_CORE_DISABLE_USAGE_REPORTING=true "$gcloud_managed" version
    expect 0 "nobody but root can change gcloud or its Python" \
      /bin/sh -c 'test -z "$(find "$@" ! -type l \( ! -user root -o -perm -020 -o -perm -002 -o -perm -4000 \) -print)"' sh "$gcloud_trees" "$gcloud_managed" "$gcloud_update"
  else
    echo "note: gcloud was not updated; the nightly job tries again, or run: sudo $gcloud_update"
  fi
  bootstrap "$gcloud_label" "$gcloud_plist" || { echo "FAIL  the nightly gcloud update could not be loaded"; failures=$((failures + 1)); }
fi
((failures == 0)) || die "$failures check(s) failed. Do not give $agent this broker until they pass."

cat <<EOF

install: done.
  secrets     $operator_home/.env (create it, owner $operator, mode 0600, then: sudo launchctl kickstart -k system/$label)
  policy      $policy
  approve     sudo -H -u $operator env BROKER_APPROVE_SOCKET=$approve $pane$tui_dest
  the agent   sets BROKER_SOCKET=$sock for client/broker-run; log out and in once so it has group $group
  log         $operator_home/run/daemon.log
EOF
