# 安装与部署指南

本文补充 [README](../../README.md) 中未展开的部署细节，包含 Docker 进阶配置、二进制模式全部参数、可选的 Nginx/OpenResty 运行时安装脚本以及卸载方式。

## Docker 进阶部署

默认 Docker 部署使用 `bridge` 网络，容器内同时运行 Nginx/OpenResty、`nxpanel-agent`、`nxpanel-api` 与在线更新器。

### 持久化目录

首次启动会自动初始化以下目录：

- `./data`：SQLite 数据库、面板配置文件 `config.yaml`、API 自签 TLS 证书与运行日志
- `./nginx`：Nginx 主配置、站点配置、SSL 证书与备份
- `./wwwroot`：网站静态与业务文件目录
- `./wwwlogs`：站点访问日志与错误日志

### 让容器内 Nginx 访问宿主机服务

默认 `bridge` 网络下，容器内 Nginx/OpenResty 的 `127.0.0.1` 指向容器自身。若反向代理其他容器，建议加入同一 Docker 网络并通过服务名访问（例如 `http://app:8080`）。

若希望沿用宿主机 Nginx 的反代习惯，直接代理宿主机 `127.0.0.1:8080`，可使用 Linux 下的 `host` 网络覆盖文件：

```bash
curl -fsSLO https://raw.githubusercontent.com/luoye663/nxpanel/main/docker-compose.host.yml

docker compose -f docker-compose.yml -f docker-compose.host.yml --profile nginx up -d
```

> `host` 网络模式下不会使用 `ports` 端口映射，容器将直接占用宿主机的 `80`、`443`、`18888` 端口。

### 重建与卸载容器

停止并移除容器（保留本地挂载目录数据）：

```bash
docker compose --profile nginx down
# 或
docker compose --profile openresty down
```

> 删除并重建容器时，面板版本会恢复为所选镜像自带版本，且通过模块商店在线安装的动态模块不会随容器重建保留。重建前请先参考[面板在线更新](../function/web-update.md#docker-安装)与[模块商店使用指南](../nginx-model/nginx-module-store-usage.md#卸载升级和排查)。

---

## 二进制模式（宿主机直装）

适合接入宿主机已有的 Nginx/OpenResty，或在裸机环境以 systemd 方式运行 NxPanel。

### 离线包或自定义参数安装

除了在线一键脚本，也可以下载 GitHub Releases 压缩包后本地安装：

```bash
tar -xzf nxpanel-linux-amd64.tar.gz
cd nxpanel
sudo ./install.sh
```

常用参数：

```bash
# 非交互式安装
sudo ./install.sh --non-interactive

# 指定 Agent Token
sudo ./install.sh --token "$(openssl rand -base64 32)" --non-interactive

# 指定 API 监听地址
sudo ./install.sh --api-listen 0.0.0.0:18888 --non-interactive

# 指定安装目录和数据目录
sudo ./install.sh --install-dir /usr/local/nxpanel --data-dir /opt/nxpanel --non-interactive

# 使用本地 tarball
sudo ./install.sh --local ./nxpanel-linux-amd64.tar.gz

# 使用已解压目录
sudo ./install.sh --source-dir ./nxpanel

# 安装 NxPanel 时顺带安装 Nginx
sudo ./install.sh --non-interactive --install-nginx

# 指定版本或仓库来源
sudo ./install.sh --version v1.2.0 --repo luoye663/nxpanel --non-interactive
```

### 安装脚本执行内容

`install.sh` 会自动完成以下操作：

1. 检测 Linux 发行版、包管理器及现有 Nginx/OpenResty 状态。
2. 创建运行用户、数据目录、面板 Nginx 管理目录与 systemd 运行目录。
3. 生成或写入 `agent.token`。
4. 安装二进制文件、前端资源、配置模板与 systemd 服务单元。
5. 启动 `nxpanel-agent`、`nxpanel-api` 与 `nxpanel-updater`。

### 默认目录结构

```text
/usr/local/nxpanel/
  bin/
    nxpanel-api
    nxpanel-agent
    nxpanel-updater
  web/
    index.html
    assets/
  configs/
    config.yaml
    config.example.yaml
    templates/
    nginx/
  scripts/

/opt/nxpanel/
  data/
    panel.db
    logs/
    tls/
  nginx/
    sites-available/
    sites-enabled/
    rewrite/
    access-limit/
    ssl/
    backups/
```

### 接入已有 Nginx/OpenResty

宿主机已有 Nginx/OpenResty 和线上站点时：

1. 安装完 NxPanel 后，进入面板 **Nginx 管理**，依次点击 **检测 Nginx** 和 **安装 Include 入口**（在 `nginx.conf` 中写入面板管理的 include 入口）。
2. 在站点管理中导入已有站点；导入前请留意[路径白名单配置](configuration.md#路径白名单)和界面导入提示。
3. 未导入的站点仍按原有方式维护，面板不会覆盖其配置。

> 通过「导入」接入的已有站点，站点详情页当前仅开放 **站点配置**、**文件管理**、**访问日志** 和 **操作记录**，以保留原配置结构，避免结构化表单误改自定义指令。

---

## 可选：安装 Nginx / OpenResty 运行时

若宿主机尚未安装 Nginx 或 OpenResty，可使用仓库内置脚本从官方源安装，并自动初始化 `/opt/nxpanel/nginx`、`/www/wwwroot`、`/www/wwwlogs` 及 systemd 服务。

当前脚本聚焦支持的发行版：

- **APT**：Debian 12 / 13，Ubuntu 22.04 / 24.04 / 26.04
- **DNF**：AlmaLinux 8 / 9，Alibaba Cloud Linux 3，Rocky Linux 9，Oracle Linux 8 / 9，OpenCloudOS 9
- **YUM**：CentOS 7

安装 Nginx：

```bash
sudo bash scripts/nginx-install/install.sh --nginx --non-interactive
```

安装 OpenResty：

```bash
sudo bash scripts/nginx-install/install.sh --openresty --non-interactive
```

注意事项：

- 脚本会覆盖 Nginx 主配置，覆盖前会自动备份为 `nginx.conf.bak.YYYYMMDDHHMMSS`。
- 该脚本仅安装并校验 Nginx/OpenResty 运行时，不等同于安装完整 NxPanel。
- Debian 13 安装 OpenResty 若遇到 SHA-1 签名策略拦截，需显式添加 `--insecure-relax-sha1`。

---

## 升级与卸载

- **推荐升级方式**：`v0.0.6` 起已废弃独立 `upgrade.sh`，请直接使用面板右上角 **程序版本** 进行在线更新，详见[面板在线更新指南](../function/web-update.md)。
- **宿主机卸载**：

```bash
curl -fsSL https://raw.githubusercontent.com/luoye663/nxpanel/main/uninstall.sh | sudo bash
```
