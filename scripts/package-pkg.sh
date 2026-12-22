#!/usr/bin/env bash
set -euo pipefail

# Packages a single universal macOS installer (.pkg) from an already signed
# Hoxi.app without recompiling Go or frontend assets.
#
# At install time, postinstall:
#   1. Installs or upgrades /Applications/Hoxi.app (never downgrading a newer
#      installed Hoxi, preserving all code signatures via ditto).
#   2. Inspects the .pkg filename ($1) for an optional preset app tag
#      (__app-<id>[__tab-<tab>]__, with kMDItemWhereFroms fallback) and writes
#      ~/.hoxi/work/channel-seed.json for the installing console user.
#
# Because the binary payload and Installer signature never depend on the external
# filename, a single signed & notarized .pkg serves all preset apps via HTTP
# Content-Disposition filename rewriting.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PRESET_HELPER="${SCRIPT_DIR}/macos-preset-seed.sh"

APP_PATH="${1:-}"
PKG_PATH="${2:-}"
PKG_VERSION="${3:-}"
INSTALLER_IDENTITY="${4:--}"

if [[ -z "${APP_PATH}" || -z "${PKG_PATH}" ]]; then
  echo "Usage: $0 <path-to-Hoxi.app> <output-pkg-path> [version] [installer-signing-identity]" >&2
  exit 1
fi

if [[ ! -d "${APP_PATH}" || ! -f "${APP_PATH}/Contents/Info.plist" ]]; then
  echo "❌ Error: Valid Hoxi.app not found at '${APP_PATH}'" >&2
  exit 1
fi

if [[ ! -f "${PRESET_HELPER}" ]]; then
  echo "❌ Error: Missing preset helper at '${PRESET_HELPER}'" >&2
  exit 1
fi

if [[ -z "${PKG_VERSION}" ]]; then
  PKG_VERSION="$(/usr/libexec/PlistBuddy -c 'Print :CFBundleShortVersionString' "${APP_PATH}/Contents/Info.plist" 2>/dev/null || echo "1.0.0")"
fi

STAGE_DIR="$(mktemp -d "${TMPDIR:-/tmp}/hoxi-pkg.XXXXXX")"
trap 'rm -rf "${STAGE_DIR}"' EXIT

PAYLOAD_ROOT="${STAGE_DIR}/payload"
SCRIPTS_DIR="${STAGE_DIR}/scripts"
INSTALLER_STAGE="/Library/Application Support/Hoxi/installer-staging"
mkdir -p "${PAYLOAD_ROOT}${INSTALLER_STAGE}" "${SCRIPTS_DIR}"

# Copy pre-signed Hoxi.app preserving code signatures, symlinks, and extended attributes.
ditto "${APP_PATH}" "${PAYLOAD_ROOT}${INSTALLER_STAGE}/Hoxi.app"
cp "${PRESET_HELPER}" "${SCRIPTS_DIR}/macos-preset-seed.sh"
chmod 0755 "${SCRIPTS_DIR}/macos-preset-seed.sh"

cat > "${SCRIPTS_DIR}/postinstall" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

PKG_FILE="${1:-}"
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
STAGE_DIR="/Library/Application Support/Hoxi/installer-staging"
TARGET_APP="/Applications/Hoxi.app"

cleanup() {
  rm -rf "${STAGE_DIR}"
}
trap cleanup EXIT

read_bundle_ver() {
  /usr/libexec/PlistBuddy -c 'Print :CFBundleVersion' "$1/Contents/Info.plist" 2>/dev/null || echo "0"
}

if [[ -d "${STAGE_DIR}/Hoxi.app" ]]; then
  NEW_VER="$(read_bundle_ver "${STAGE_DIR}/Hoxi.app")"
  CUR_VER="0"
  if [[ -d "${TARGET_APP}" ]]; then
    CUR_VER="$(read_bundle_ver "${TARGET_APP}")"
  fi
  if [[ ! -d "${TARGET_APP}" ]] || [[ "${NEW_VER}" =~ ^[0-9]+$ && "${CUR_VER}" =~ ^[0-9]+$ && "${NEW_VER}" -ge "${CUR_VER}" ]]; then
    rm -rf "${TARGET_APP}"
    ditto "${STAGE_DIR}/Hoxi.app" "${TARGET_APP}"
  fi
fi

CONSOLE_USER="$(stat -f '%Su' /dev/console 2>/dev/null || echo "${USER:-}")"
if [[ -n "${CONSOLE_USER}" && "${CONSOLE_USER}" != "root" && "${CONSOLE_USER}" != "loginwindow" ]]; then
  USER_HOME="$(dscl . -read "/Users/${CONSOLE_USER}" NFSHomeDirectory 2>/dev/null | awk '{print $2}' || eval echo "~${CONSOLE_USER}")"
  if [[ -n "${USER_HOME}" && -d "${USER_HOME}" ]]; then
    "${SCRIPT_DIR}/macos-preset-seed.sh" "${PKG_FILE}" "${USER_HOME}/.hoxi/work" "${CONSOLE_USER}" || true
  fi
fi

exit 0
EOF
chmod 0755 "${SCRIPTS_DIR}/postinstall"

mkdir -p "$(dirname "${PKG_PATH}")"
RAW_PKG="${STAGE_DIR}/unsigned.pkg"
COMPONENTS_PLIST="${STAGE_DIR}/components.plist"

pkgbuild --analyze --root "${PAYLOAD_ROOT}" "${COMPONENTS_PLIST}" >/dev/null
# Disable bundle relocation on every discovered bundle so Installer.app always extracts cleanly.
comp_idx=0
while /usr/libexec/PlistBuddy -c "Print :${comp_idx}:BundleIsRelocatable" "${COMPONENTS_PLIST}" >/dev/null 2>&1; do
  /usr/libexec/PlistBuddy -c "Set :${comp_idx}:BundleIsRelocatable false" "${COMPONENTS_PLIST}"
  comp_idx=$((comp_idx + 1))
done

pkgbuild \
  --root "${PAYLOAD_ROOT}" \
  --component-plist "${COMPONENTS_PLIST}" \
  --scripts "${SCRIPTS_DIR}" \
  --identifier "ai.hoxi.desktop.installer" \
  --version "${PKG_VERSION}" \
  --install-location "/" \
  "${RAW_PKG}"

if [[ -n "${INSTALLER_IDENTITY}" && "${INSTALLER_IDENTITY}" != "-" ]]; then
  echo "🔏 Signing PKG with identity: ${INSTALLER_IDENTITY}..."
  productsign --timestamp --sign "${INSTALLER_IDENTITY}" "${RAW_PKG}" "${PKG_PATH}"
  pkgutil --check-signature "${PKG_PATH}" >/dev/null
  echo "✅ Signed PKG successfully."
else
  mv -f "${RAW_PKG}" "${PKG_PATH}"
fi

echo "✅ Generated universal macOS PKG: ${PKG_PATH}"
