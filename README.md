<p align="center">
  <strong>NxPanel — 轻量 Nginx / OpenResty 网站管理面板</strong>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Go-1.25+-00ADD8?style=flat-square&logo=go" alt="Go" />
  <img src="https://img.shields.io/badge/React-19-61DAFB?style=flat-square&logo=react&logoColor=20232A" alt="React" />
  <img src="https://img.shields.io/badge/TypeScript-5+-3178C6?style=flat-square&logo=typescript&logoColor=white" alt="TypeScript" />
  <img src="https://img.shields.io/badge/SQLite-modernc-003B57?style=flat-square&logo=sqlite" alt="SQLite" />
  <img src="https://img.shields.io/badge/Docker-Ready-2496ED?style=flat-square&logo=docker&logoColor=white" alt="Docker" />
  <img src="https://img.shields.io/badge/License-BSD--3--Clause-green?style=flat-square" alt="License" />
</p>

<p align="center">
  <a href="#项目定位">项目定位</a>
  · <a href="#界面预览">界面预览</a>
  · <a href="#功能概览">功能概览</a>
  · <a href="#快速开始">快速开始</a>
  · <a href="#文档导航">文档导航</a>
</p>

> 项目的初衷是方便接管生产环境中已有的 Nginx，避免反复手写和维护大量配置文件。因此 NxPanel 只专注于 Nginx/OpenResty 的站点、证书、日志、文件及常用运维操作，不捆绑数据库、运行环境或应用商店等传统服务器面板功能。
>
> 界面布局与交互思路参考了宝塔面板的成熟实践，感谢其优秀的产品样板；也借助 AI 辅助开发，让个人开发者能够更高效地打磨出一款契合自身需求的轻量面板。

> [!WARNING]
> 本项目包含 AI 辅助生成或修订的代码。维护者会进行人工审查，但**不保证**不存在缺陷、漏洞、兼容性或合规风险。
>
> 本项目按「现状」提供，不附带任何安全承诺、生产适用性保证或完整安全审计。若计划用于生产环境，请自行完成代码审阅、部署测试、安全加固与变更回滚预案。

## 项目定位

NxPanel 面向单机部署（后续规划支持主从管理），采用 **API + Agent 双进程权限隔离架构**：

- **API 进程**：以非 root 用户运行，负责 Web UI、认证安全、业务逻辑与 SQLite 数据存储。
- **Agent 进程**：以 root 权限运行，通过受认证的本地 Unix Socket 响应 API 请求，负责 Nginx 配置事务、证书、日志、文件管理及系统操作。
- **隐私友好**：完全本地运行，**不上传任何服务器信息**。

支持两种使用方式：

| 模式 | 适用场景 | 控制范围 | 推荐部署方式 |
|---|---|---|---|
| **完全接管** | 新服务器，或希望开箱即用、统一管理全部站点 | 面板统一管理 Nginx 主配置、站点、证书、日志与 reload | Docker 部署（首选）或二进制安装 |
| **接入已有 Nginx** | 服务器已有生产 Nginx/OpenResty 与线上站点 | 仅通过 Include 接管导入或新建的站点，未导入站点保持原样 | 二进制安装（宿主机直装） |

- **完全接管流程**：启动面板 → 访问页面初始化管理员 → 在 **Nginx 管理** 安装 Include 入口 → 创建站点并按需配置 SSL、反代、访问限制与日志。
- **接入已有 Nginx 流程**：宿主机安装面板（保持原有 Nginx 运行）→ 在 **Nginx 管理** 检测现有 Nginx 并安装 Include 入口 → 按需配置[路径白名单](docs/guide/configuration.md#路径白名单)并导入站点。导入的站点默认开放 **站点配置**、**文件管理**、**访问日志** 与 **操作记录**，以完整保留既有自定义结构。

## 界面预览

<table>
  <tr>
    <td align="center">
      <img src="docs/images/login.png" width="500" alt="登录页" />
      <br />登录页
    </td>
    <td align="center">
      <img src="docs/images/home.png" width="500" alt="仪表盘" />
      <br />仪表盘
    </td>
  </tr>
  <tr>
    <td align="center">
      <img src="docs/images/sites-nginxConfig.png" width="500" alt="网站配置" />
      <br />网站配置
    </td>
    <td align="center">
      <img src="docs/images/files.png" width="500" alt="文件管理" />
      <br />文件管理
    </td>
  </tr>
</table>

## 功能概览

| 分类 | 核心能力 |
|---|---|
| **站点与代理** | 站点创建、导入、启停与删除（支持静态站 / SPA）、默认页与 `autoindex`、自定义 403/404、多反向代理与 WebSocket、代理缓存（`proxy_cache` / `proxy_store`）、伪静态模板、完整配置编辑与 Marker 迁移 |
| **SSL 与证书** | 手动上传或复用已有 PEM 证书、证书仓库集中部署、Let's Encrypt ACME 自动申请、部署与定时续签 |
| **Nginx 与运维** | 自动检测与安装 Include 入口、`nginx -t` 校验与失败自动回滚、主配置及常用参数调优、[在线模块商店](docs/nginx-model/nginx-module-store-usage.md)（支持 GeoIP2 等动态模块）、[面板在线更新](docs/function/web-update.md)、系统指标实时监控（SSE） |
| **文件与日志** | 全局及站点级文件管理（读写、上传下载、复制移动、压缩解压、权限与属主修改）；站点访问/错误日志、服务日志、计划任务日志实时查看与自动切割；访问日志分析与异常洞察（支持 CSV 导出） |
| **安全与审计** | 随机隐藏登录入口、Session 绑定与并发上限、CSRF 防护、2FA（TOTP + 恢复码）、登录限流、Cloudflare Turnstile / hCaptcha、Basic Auth / 防盗链 / 禁止访问与地域访问限制、操作与登录审计日志 |

## 快速开始

### 方式一：Docker 部署（推荐）

容器内集成 Nginx/OpenResty、`nxpanel-agent`、`nxpanel-api` 与在线更新器，宿主机只需安装 Docker 和 Docker Compose v2。首次启动会自动在 `./data` 和 `./nginx` 生成配置，无需手动准备模板。

```bash
mkdir nxpanel && cd nxpanel

# 拉取 Compose 编排文件与环境变量模板
curl -fsSLO https://raw.githubusercontent.com/luoye663/nxpanel/main/docker-compose.yml
curl -fsSL https://raw.githubusercontent.com/luoye663/nxpanel/main/.env.example -o .env

# 生成随机 Agent Token 并写入 .env
sed -i "s|^NXPANEL_AGENT_TOKEN=.*|NXPANEL_AGENT_TOKEN=$(openssl rand -hex 32)|" .env
```

按需选择 Nginx 或 OpenResty 启动（二选一）：

```bash
# 使用 Nginx
docker compose --profile nginx up -d

# 或使用 OpenResty（需要 Lua 能力时）
docker compose --profile openresty up -d
```

启动后，从容器日志获取首次随机生成的登录入口：

```bash
docker logs nxpanel 2>&1 | grep login_path
```

浏览器访问面板并完成管理员初始化（默认使用自签名 TLS 证书，浏览器出现安全警告属正常现象）：

```text
https://<服务器IP>:18888/<随机入口路径>
```

> 需要容器内 Nginx 直接反代宿主机 `127.0.0.1` 服务（host 网络模式）或查看卸载、挂载说明，请参阅[安装与部署指南](docs/guide/installation.md#docker-进阶部署)。

### 方式二：二进制安装（宿主机直装）

适合接入宿主机已有 Nginx/OpenResty，或希望以 systemd 方式直接运行。脚本会自动从 GitHub Releases 下载并安装发行包：

```bash
# 一键安装
curl -fsSL https://raw.githubusercontent.com/luoye663/nxpanel/main/install.sh | sudo bash

# 如需卸载
curl -fsSL https://raw.githubusercontent.com/luoye663/nxpanel/main/uninstall.sh | sudo bash
```

安装完成后，按终端输出的随机入口路径访问 `https://<服务器IP>:18888/<随机入口路径>` 进行初始化。

> 如果系统中**已有 Nginx/OpenResty**，登录面板后请先进入 **Nginx 管理**，依次点击 **检测 Nginx** 与 **安装 Include 入口**。
>
> ![检测 Nginx 与安装 Include 入口](https://img.326333.xyz/i/f36433dFKiyMXiazqroHpkYAn.webp)

> 离线包安装、非交互式参数、默认目录结构，以及单独安装 Nginx/OpenResty 运行时脚本，请查阅[安装与部署指南](docs/guide/installation.md#二进制模式宿主机直装)。

### 面板在线更新与扩展模块

- **在线更新**：`v0.0.6` 起已废弃独立 `upgrade.sh`。点击面板右上角 **程序版本** 即可切换稳定版/预览版，验签暂存后由你手动确认 **重启并应用**（不重启站点 Nginx）。详见[面板在线更新指南](docs/function/web-update.md)。
- **GeoIP2 与动态模块**：如需使用国家/地区访问限制，请在面板 **Nginx 管理 → 模块管理** 安装 GeoIP2 模块（采用[声明式安装](docs/nginx-model/nginx-module-store-usage.md#什么是声明式安装)，不执行远程脚本）。详见[模块商店使用指南](docs/nginx-model/nginx-module-store-usage.md)与[访问限制说明](docs/access-policy.md#geoip2-升级与回滚)。

## 文档导航

| 主题 | 文档 |
|---|---|
| **安装与运维** | [安装与部署指南](docs/guide/installation.md) · [配置与环境变量](docs/guide/configuration.md) · [排障指南](docs/guide/troubleshooting.md) |
| **功能指南** | [面板在线更新](docs/function/web-update.md) · [Nginx 模块商店](docs/nginx-model/nginx-module-store-usage.md) · [GeoIP2 与访问限制](docs/access-policy.md) |
| **开发与发布** | [源码构建与开发](docs/dev/development.md) · [构建与 Release 流程](docs/dev/release.md) · [Nginx 模块发布与联调](docs/nginx-model/nginx-modules.md) · [模块服务部署](docs/nginx-model/nginx-module-store-deployment.md) |
| **架构与安全** | [架构与进程边界](docs/architecture.md) · [安全与资源约束](docs/security.md) · [Nginx 配置与事务](docs/nginx-config.md) · [统一计划任务](docs/scheduled-tasks.md) |
| **社区与规范** | [贡献指南](CONTRIBUTING.md) · [安全策略](SECURITY.md) |

## 技术栈

- **后端**：Go 1.25、Chi、SQLite（`modernc.org/sqlite`）、Lego（ACME）、TOTP / Cron
- **前端**：React 19、TypeScript、Vite、Mantine、Mantine React Table、TanStack Query、CodeMirror
- **容器与运维**：Docker（Nginx / OpenResty 双变体）、s6-overlay、systemd

完整直接依赖清单见 [go.mod](go.mod) 与 [webapp-react/package.json](webapp-react/package.json)。

## License

[BSD-3-Clause](LICENSE)
