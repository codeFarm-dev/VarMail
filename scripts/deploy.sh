#!/usr/bin/env bash
# =====================================================================
# Varmail（万脉邮箱）Linux 一键部署脚本
#
# 用法：把本脚本与 varmail 二进制放在同一目录，在服务器上执行：
#   sudo bash deploy.sh
#
# 功能：安装二进制、配置 systemd 开机自启、放行防火墙端口。
# 可重复执行用于升级（数据目录不受影响）。
# =====================================================================
set -euo pipefail

APP_NAME="varmail"
INSTALL_DIR="/opt/varmail"
DATA_DIR="/var/lib/varmail"
PORT=8947
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
BIN_SRC="$SCRIPT_DIR/varmail"
BIN_DST="$INSTALL_DIR/varmail"
SERVICE="/etc/systemd/system/${APP_NAME}.service"

# ---- 前置检查 ----
[ "$(id -u)" -eq 0 ] || { echo "请用 root 运行：sudo bash $0"; exit 1; }
[ -f "$BIN_SRC" ] || { echo "未找到 varmail 二进制，它应与本脚本放在同一目录"; exit 1; }

# ---- 安装二进制 ----
echo "==> 安装二进制到 $INSTALL_DIR，数据目录 $DATA_DIR"
# 先停旧服务，避免覆盖运行中的二进制时报 Text file busy
systemctl stop "$APP_NAME" 2>/dev/null || true
install -d -m 755 "$INSTALL_DIR" "$DATA_DIR"
install -m 755 "$BIN_SRC" "$BIN_DST"

# ---- systemd 服务 ----
if command -v systemctl >/dev/null 2>&1; then
  echo "==> 写入 systemd 服务 $SERVICE"
  cat > "$SERVICE" <<EOF
[Unit]
Description=Varmail 万脉邮箱
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=$BIN_DST -data-dir $DATA_DIR
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable --now "$APP_NAME"
  sleep 1
  if systemctl is-active --quiet "$APP_NAME"; then
    echo "==> 服务已启动并设为开机自启"
  else
    echo "!! 服务启动失败，请查看日志：journalctl -u $APP_NAME -n 50"
    exit 1
  fi
else
  echo "!! 未检测到 systemd，改为前台启动（Ctrl+C 停止）"
  echo "   以后手动运行：$BIN_DST -data-dir $DATA_DIR"
  exec "$BIN_DST" -data-dir "$DATA_DIR"
fi

# ---- 防火墙放行（存在才处理，失败不影响部署）----
if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q "Status: active"; then
  echo "==> ufw 放行 $PORT/tcp"
  ufw allow "$PORT/tcp" >/dev/null || true
fi
if command -v firewall-cmd >/dev/null 2>&1 && firewall-cmd --state >/dev/null 2>&1; then
  echo "==> firewalld 放行 $PORT/tcp"
  firewall-cmd --add-port="$PORT/tcp" --permanent >/dev/null 2>&1 || true
  firewall-cmd --reload >/dev/null 2>&1 || true
fi

# ---- 完成提示 ----
IP="$(hostname -I 2>/dev/null | awk '{print $1}')"
echo
echo "=============================================="
echo " Varmail 部署完成"
echo "   访问地址：http://${IP:-<服务器IP>}:$PORT"
echo "   数据目录：$DATA_DIR（含 varmail.db 与 key.secret）"
echo "   查看日志：journalctl -u $APP_NAME -f"
echo "   升级方法：替换 varmail 二进制后重新运行本脚本"
echo "=============================================="
