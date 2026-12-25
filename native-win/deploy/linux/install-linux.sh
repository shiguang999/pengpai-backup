#!/usr/bin/env bash
# Install the Linux management-page service (systemd) from this repository.
# Run as root: sudo ./native-win/deploy/linux/install-linux.sh
# Optional:
#   PENGPAI_BIN=/path/to/pengpai-web-linux-amd64   install a prebuilt binary
#   SKIP_BUILD=1                                  use native-win/dist-linux build
#   GO_BIN=/usr/local/go/bin/go                   choose Go compiler
set -euo pipefail

if [[ ${EUID:-$(id -u)} -ne 0 ]]; then
    echo "请使用 root 运行，例如：sudo $0" >&2
    exit 1
fi

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(cd -- "$SCRIPT_DIR/../../.." && pwd)
SERVICE_NAME=pengpai-backup.service
SERVICE_USER=pengpai-backup
INSTALL_DIR=/opt/pengpai-backup
DATA_DIR=/var/lib/pengpai-backup
BUILD_TMP=""
cleanup() {
    if [[ -n "$BUILD_TMP" ]]; then rm -f -- "$BUILD_TMP"; fi
}
trap cleanup EXIT

if ! getent group "$SERVICE_USER" >/dev/null; then
    groupadd --system "$SERVICE_USER"
fi
if ! id -u "$SERVICE_USER" >/dev/null 2>&1; then
    useradd --system --gid "$SERVICE_USER" --home-dir "$DATA_DIR" \
        --shell /usr/sbin/nologin "$SERVICE_USER"
fi

install -d -o "$SERVICE_USER" -g "$SERVICE_USER" "$DATA_DIR" "$DATA_DIR/share"
install -d -m 0755 "$INSTALL_DIR"

if [[ -n "${PENGPAI_BIN:-}" ]]; then
    BIN=$PENGPAI_BIN
    if [[ ! -f "$BIN" ]]; then echo "找不到 PENGPAI_BIN=$BIN" >&2; exit 1; fi
elif [[ "${SKIP_BUILD:-0}" == "1" ]]; then
    BIN="$REPO_ROOT/native-win/dist-linux/pengpai-web-linux-amd64"
    if [[ ! -f "$BIN" ]]; then
        echo "找不到已编译文件 $BIN；先运行 native-win/deploy/linux/build-linux.sh" >&2
        exit 1
    fi
else
    GO_BIN=${GO_BIN:-go}
    if ! command -v "$GO_BIN" >/dev/null 2>&1; then
        echo "未找到 Go（需要 >= 1.23）；可先安装 Go，或设置 PENGPAI_BIN 指向预编译 Linux 程序。" >&2
        exit 1
    fi
    BUILD_TMP=$(mktemp /tmp/pengpai-web.XXXXXX)
    (
        cd "$REPO_ROOT/native-win/src"
        CGO_ENABLED=0 GOOS=linux GOARCH="${GOARCH:-amd64}" "$GO_BIN" build \
            -trimpath -buildvcs=false -ldflags="-s -w" -o "$BUILD_TMP" .
    )
    BIN=$BUILD_TMP
fi

install -m 0755 "$BIN" "$INSTALL_DIR/pengpai-web"
install -m 0644 "$SCRIPT_DIR/pengpai-backup.service" "/etc/systemd/system/$SERVICE_NAME"
systemctl daemon-reload
systemctl enable "$SERVICE_NAME" >/dev/null
systemctl restart "$SERVICE_NAME"

echo
echo "澎湃备份 Linux 网页服务已启动："
echo "  http://127.0.0.1:8080/app/pengpai-yueqihe/"
echo "查看状态： systemctl status $SERVICE_NAME"
echo "查看日志： journalctl -u $SERVICE_NAME -f"
