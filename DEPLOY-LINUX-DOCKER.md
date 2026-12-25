# Linux / Docker 部署

本项目提供两种 Linux 网页版部署方式：**Docker Compose（推荐）**和**原生 Linux
systemd**。两种方式都使用同一个纯 Go 后端与内嵌的重设计页面，启动后访问：

**http://127.0.0.1:8080/app/pengpai-yueqihe/**

> 按当前需求，Linux/Docker 版只提供本机管理页面与基础后端 API，不包含 Windows
> 桌面 EXE、系统托盘、防火墙确认弹窗、小米手机登录/备份协议和 SMB 助手。需要手机
> 备份与跨设备还原时，请使用 Windows 桌面版。

## 方式一：Docker Compose（推荐）

需要已安装并启动 Docker Engine 或 Docker Desktop（Linux 容器模式）。在仓库根目录：

```bash
docker compose up -d --build
```

打开：

```text
http://127.0.0.1:8080/app/pengpai-yueqihe/
```

常用命令：

```bash
docker compose ps                 # 查看状态（应为 healthy）
docker compose logs -f web        # 查看日志
docker compose restart web        # 重启
docker compose down               # 停止并保留数据卷
docker compose down -v            # 停止并删除数据卷（会清空容器内数据）
```

### 端口和持久化

- `docker-compose.yml` 把容器 `8080` 映射到宿主机 **`127.0.0.1:8080`**，只允许本机
  访问。**不需要**在防火墙对公网/局域网放行 8080。
- 数据保存在命名卷 `pengpai-data` 的 `/data`；其中 `/data/share` 是网页文件管理
  看到的目录，`/data/ui-settings.json` 保存页面设置。重启/重建容器不会丢失该卷。
- 如 8080 被占用，可改 `docker-compose.yml` 的宿主机端口，例如
  `"127.0.0.1:18080:8080"`，页面地址相应变成 `http://127.0.0.1:18080/app/pengpai-yueqihe/`。
- 如需给其他设备访问，只在可信局域网把 ports 改成 `"8080:8080"`，并自行考虑
  `--access-token` 等访问控制；不要把端口直接映射到公网。

### 镜像内容

根目录 `Dockerfile` 为多阶段构建：

1. `golang:1.27-bookworm` 中把 `native-win/src` 交叉编译为 Linux 静态 Go 程序
   `pengpai-web`（`CGO_ENABLED=0`）；
2. `debian:bookworm-slim` 中只安装运行所需的最小包，以非 root 用户 `pengpai`
   运行，根文件系统只读，只开放 `/data` 数据卷和 `/tmp`。

镜像不下载 npm、Node、Chromium，也不需要 Windows 运行时；页面与 CSS/JS 已通过 Go
`embed` 编进可执行文件。构建阶段需要拉取 Docker Hub 基础镜像和 Debian 安全更新，
因此首次构建需要网络。

## 方式二：原生 Linux（Go 二进制 + systemd）

### 1. 构建

Linux 主机需要 Go >= 1.23（本项目使用 Go 1.27 验证；没有第三方 Go 依赖）：

```bash
./native-win/deploy/linux/build-linux.sh
```

默认输出：`native-win/dist-linux/pengpai-web-linux-amd64`。也可以在 Windows 上交叉
编译得到同一个 Linux 文件：

```powershell
$env:CGO_ENABLED='0'; $env:GOOS='linux'; $env:GOARCH='amd64'
Push-Location native-win\src
go build -trimpath -buildvcs=false -ldflags="-s -w" -o ..\dist-linux\pengpai-web-linux-amd64 .
Pop-Location
```

### 2. 直接运行（先验证）

把二进制复制到 Linux 主机后：

```bash
PENGPAI_SMB=off ./pengpai-web-linux-amd64 \
  --data-dir ./pengpai-data \
  --share-dir ./pengpai-data/share \
  --listen 127.0.0.1:8080 \
  --no-browser
```

然后访问 `http://127.0.0.1:8080/app/pengpai-yueqihe/`。

可用 `curl -fsS http://127.0.0.1:8080/healthz` 检查，返回
`"version":"1.1.36-native.6"` 与 `"platform":"linux"`。

### 3. 安装为 systemd 服务

仓库提供安装脚本，默认构建 Linux amd64 二进制并以专用用户 `pengpai-backup`
运行在 `127.0.0.1:8080`：

```bash
sudo ./native-win/deploy/linux/install-linux.sh
```

脚本会：

- 创建系统用户 `pengpai-backup` 与数据目录 `/var/lib/pengpai-backup`；
- 安装程序到 `/opt/pengpai-backup/pengpai-web`；
- 安装并启动 `/etc/systemd/system/pengpai-backup.service`。

不想在服务器上安装 Go 时，可以提前带好二进制：

```bash
sudo PENGPAI_BIN=/path/to/pengpai-web-linux-amd64 \
  ./native-win/deploy/linux/install-linux.sh
```

或先运行构建脚本，再 `sudo SKIP_BUILD=1 ./native-win/deploy/linux/install-linux.sh`。

常用命令：

```bash
systemctl status pengpai-backup
journalctl -u pengpai-backup -f
sudo systemctl restart pengpai-backup
```

卸载：

```bash
sudo systemctl disable --now pengpai-backup
sudo rm -f /etc/systemd/system/pengpai-backup.service
sudo systemctl daemon-reload
sudo rm -rf /opt/pengpai-backup
# 数据位于 /var/lib/pengpai-backup，确认不需要后再删除
```

## 常见问题

- **打开白屏/404？** 确认访问的是 `/app/pengpai-yueqihe/`，完整路径末尾建议带 `/`。
  根路径 `/` 会重定向到该地址。
- **页面提示协议不可用 / 登录不可用？** 这是预期：Linux 网页版按需求只提供页面和
  基础后端，不包含 Windows 手机协议。其余本地文件页、备份位置显示、设置等由 Go
  后端直接提供。
- **端口被占用？** 改 Compose 的宿主机端口或直接运行时的 `--listen`。容器内必须
  保持 `0.0.0.0:8080`，否则 Docker 端口映射无法到达容器进程。
- **如何备份/迁移容器数据？**
  ```bash
  docker run --rm -v pengpai-backup_pengpai-data:/data -v "$PWD":/backup \
    busybox tar czf /backup/pengpai-data.tgz -C /data .
  ```
  卷名前缀可能与你的 Compose 项目名有关，用 `docker volume ls` 确认。

## 本机验证记录

- Linux Go 二进制由 Windows 上 `CGO_ENABLED=0 GOOS=linux GOARCH=amd64` 交叉编译；
- 在 Ubuntu 24.04 WSL2 实际启动（受测时 WSL 的 8080 被其他进程占用，因此测试参数
  使用回环端口 18080）：`/healthz` 返回 `"os":"linux"`、`/app/pengpai-yueqihe/`
  返回 HTTP 200（61,351 字节 HTML，包含新界面标题/导航），`capabilities` API 正常，
  测试进程已优雅结束；
- `docker compose config --quiet` 解析通过；Docker Desktop daemon 当时未运行，所以
  `docker build` 没有在本机实际执行，首次构建需 Docker 可用并联网拉取基础镜像。
