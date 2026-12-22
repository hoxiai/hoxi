#!/usr/bin/env bash
# Extracts an optional preset Work App ID (and optional tab) from a universal
# macOS .pkg installer path at install time without modifying or re-signing the
# package, and writes a strict hoxi.channel-seed/v1 JSON file.
#
# Compatible with stock macOS /bin/bash (3.2) and zero Xcode CLT dependencies.
#
# Resolution order (all strictly validated, fail-closed):
#   1. Basename tag: __app-<id>[__tab-<tab>]__
#      (immune to Safari/Chrome duplicate suffixes such as "-1", " 2", " (1)")
#   2. Fallback: com.apple.metadata:kMDItemWhereFroms xattr HTTPS URL query
#      (?app=<id>&tab=<tab>) from official Hoxi origins only.
set -eu

PKG_PATH="${1:-}"
WORK_DIR="${2:-}"
OWNER_USER="${3:-}"

[[ -n "${PKG_PATH}" && -n "${WORK_DIR}" ]] || exit 0

to_lower() {
  printf '%s' "$1" | tr '[:upper:]' '[:lower:]'
}

is_valid_app_id() {
  local v="$1"
  [[ ${#v} -ge 1 && ${#v} -le 64 ]] || return 1
  [[ "${v}" != "general" ]] || return 1
  [[ "${v}" =~ ^[a-z0-9]+([._-][a-z0-9]+)*$ ]]
}

is_valid_tab_id() {
  local v="$1"
  [[ ${#v} -ge 1 && ${#v} -le 64 ]] || return 1
  [[ "${v}" =~ ^[A-Za-z0-9]+([._-][A-Za-z0-9]+)*$ ]]
}

is_allowed_host() {
  local h
  h="$(to_lower "$1")"
  case "${h}" in
    hoxi.ai|*.hoxi.ai|hoxi.work|*.hoxi.work|cdn.hoxi.dev|*.hoxi.dev|github.com)
      return 0
      ;;
    *)
      return 1
      ;;
  esac
}

FOUND_SOURCE=0
RESOLVED_APP=""
RESOLVED_TAB=""

parse_from_filename() {
  local base base_lower prefix rest raw_app after_app after_lower tab_rest raw_tab norm_app
  base="$(basename -- "$1")"
  base_lower="$(to_lower "${base}")"
  prefix="${base_lower%%__app-*}"
  if [[ "${#prefix}" -eq "${#base_lower}" ]]; then
    return 0
  fi

  rest="${base:$((${#prefix} + 6))}"
  case "${rest}" in
    *__*) ;;
    *)
      return 0
      ;;
  esac

  FOUND_SOURCE=1
  raw_app="${rest%%__*}"
  norm_app="$(to_lower "${raw_app}")"
  if ! is_valid_app_id "${norm_app}"; then
    RESOLVED_APP=""
    RESOLVED_TAB=""
    return 0
  fi

  RESOLVED_APP="${norm_app}"
  after_app="${rest#*__}"
  after_lower="$(to_lower "${after_app}")"
  case "${after_lower}" in
    tab-*__*)
      tab_rest="${after_app:4}"
      raw_tab="${tab_rest%%__*}"
      if is_valid_tab_id "${raw_tab}"; then
        RESOLVED_TAB="${raw_tab}"
      fi
      ;;
  esac
}

parse_from_url() {
  local url="$1"
  case "${url}" in
    https://*) ;;
    *) return 1 ;;
  esac

  local without_scheme authority host query
  without_scheme="${url#https://}"
  authority="${without_scheme%%/*}"
  authority="${authority%%\?*}"
  authority="${authority%%#*}"

  # Reject credentials or non-default port.
  case "${authority}" in
    ""|*@*|*:*) return 1 ;;
  esac
  host="${authority}"
  is_allowed_host "${host}" || return 1

  case "${url}" in
    *\?*) ;;
    *) return 1 ;;
  esac
  query="${url#*\?}"
  query="${query%%#*}"

  local raw_app="" raw_tab="" pair key val key_lower
  local old_ifs="${IFS}"
  IFS='&'
  for pair in ${query}; do
    case "${pair}" in
      *=*)
        key="${pair%%=*}"
        val="${pair#*=}"
        key_lower="$(to_lower "${key}")"
        if [[ "${key_lower}" == "app" && -z "${raw_app}" ]]; then
          raw_app="${val}"
        elif [[ ( "${key_lower}" == "tab" || "${key_lower}" == "app_tab" ) && -z "${raw_tab}" ]]; then
          raw_tab="${val}"
        fi
        ;;
    esac
  done
  IFS="${old_ifs}"

  [[ -n "${raw_app}" ]] || return 1
  FOUND_SOURCE=1
  local norm_app
  norm_app="$(to_lower "${raw_app}")"
  if ! is_valid_app_id "${norm_app}"; then
    RESOLVED_APP=""
    RESOLVED_TAB=""
    return 0
  fi
  RESOLVED_APP="${norm_app}"
  if [[ -n "${raw_tab}" ]] && is_valid_tab_id "${raw_tab}"; then
    RESOLVED_TAB="${raw_tab}"
  fi
  return 0
}

parse_from_wherefroms() {
  local target="$1"
  [[ -f "${target}" ]] || return 0
  command -v xattr >/dev/null 2>&1 || return 0
  command -v xxd >/dev/null 2>&1 || return 0
  command -v plutil >/dev/null 2>&1 || return 0

  local hex_plist
  hex_plist="$(xattr -px com.apple.metadata:kMDItemWhereFroms "${target}" 2>/dev/null || true)"
  [[ -n "${hex_plist}" ]] || return 0

  local idx url
  for idx in 0 1 2 3; do
    url="$(printf '%s' "${hex_plist}" | xxd -r -p 2>/dev/null | plutil -extract "${idx}" raw -o - - 2>/dev/null || true)"
    [[ -n "${url}" ]] || continue
    if parse_from_url "${url}"; then
      return 0
    fi
  done
}

write_channel_seed_atomic() {
  local work_dir="$1"
  local app_id="$2"
  local tab_id="$3"
  local owner_user="$4"
  local hoxi_dir
  hoxi_dir="$(dirname "${work_dir}")"

  # Refuse to traverse symlinked state directories when running privileged.
  if [[ -L "${hoxi_dir}" || -L "${work_dir}" ]]; then
    return 0
  fi

  local created_hoxi=0 created_work=0
  [[ -d "${hoxi_dir}" ]] || created_hoxi=1
  [[ -d "${work_dir}" ]] || created_work=1

  mkdir -p "${work_dir}"
  if [[ -L "${hoxi_dir}" || -L "${work_dir}" ]]; then
    return 0
  fi

  local tmp_file="${work_dir}/.channel-seed.$$.tmp"
  local dst_file="${work_dir}/channel-seed.json"

  if [[ -n "${tab_id}" ]]; then
    cat > "${tmp_file}" <<EOF
{
  "schemaVersion": "hoxi.channel-seed/v1",
  "channelId": "${app_id}",
  "defaultSurface": "work",
  "defaultAppId": "${app_id}",
  "defaultTab": "${tab_id}",
  "skipOnboarding": true,
  "shellMode": "app-focused"
}
EOF
  else
    cat > "${tmp_file}" <<EOF
{
  "schemaVersion": "hoxi.channel-seed/v1",
  "channelId": "${app_id}",
  "defaultSurface": "work",
  "defaultAppId": "${app_id}",
  "skipOnboarding": true,
  "shellMode": "app-focused"
}
EOF
  fi

  chmod 0600 "${tmp_file}"
  if [[ -n "${owner_user}" && "$(id -u)" -eq 0 ]]; then
    chown -h "${owner_user}" "${tmp_file}" 2>/dev/null || true
    if [[ "${created_hoxi}" -eq 1 ]]; then
      chown -h "${owner_user}" "${hoxi_dir}" 2>/dev/null || true
    fi
    if [[ "${created_work}" -eq 1 ]]; then
      chown -h "${owner_user}" "${work_dir}" 2>/dev/null || true
    fi
  fi
  mv -f "${tmp_file}" "${dst_file}"
}

parse_from_filename "${PKG_PATH}"
if [[ "${FOUND_SOURCE}" -eq 0 ]]; then
  parse_from_wherefroms "${PKG_PATH}"
fi

if [[ -n "${RESOLVED_APP}" ]]; then
  write_channel_seed_atomic "${WORK_DIR}" "${RESOLVED_APP}" "${RESOLVED_TAB}" "${OWNER_USER}"
fi

exit 0
