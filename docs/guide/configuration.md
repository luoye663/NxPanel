# 配置说明

默认配置模板位于 [configs/config.example.yaml](../../configs/config.example.yaml)。

## 配置文件位置

- **二进制（宿主机）安装**：默认位于 `/usr/local/nxpanel/configs/config.yaml`
- **Docker 部署**：持久化于宿主机的 `./data/config.yaml`（容器内路径为 `/opt/nxpanel/data/config.yaml`）

配置加载优先级：

```text
环境变量 > YAML 配置文件 > 程序默认值
```

## 路径白名单

当接入已有 Nginx 或希望限制 Agent 的文件系统访问范围时，可在 `config.yaml` 中配置以下白名单字段（或通过对应环境变量追加）：

- `agent.allowed_roots`：允许文件管理与 Agent 操作的额外目录根路径
- `nginx.allowed_root_prefixes`：允许托管的网站根目录前缀
- `nginx.allowed_log_prefixes`：允许读取和切割的站点日志目录前缀

配置完成后，Agent 仅允许操作白名单目录、程序安装目录和程序数据管理目录，并会执行真实路径与符号链接边界校验。

## 常用环境变量

### 日志

| 环境变量 | 说明 |
|---|---|
| `NXPANEL_LOG_LEVEL` | 日志级别（`debug` / `info` / `warn` / `error`） |
| `NXPANEL_LOG_FILE` | 旧版兼容日志路径，不推荐 API 和 Agent 共用 |
| `NXPANEL_SERVICE_LOGS_API_LOG_FILE` | API 独立运行日志路径 |
| `NXPANEL_SERVICE_LOGS_AGENT_LOG_FILE` | Agent 独立运行日志路径 |

### API 与安全

| 环境变量 | 说明 |
|---|---|
| `NXPANEL_API_LISTEN` | API 监听地址，默认 `0.0.0.0:18888` |
| `NXPANEL_API_UPLOAD_TIMEOUT` | 文件上传超时时间 |
| `NXPANEL_API_TLS_ENABLED` | 是否启用 API TLS |
| `NXPANEL_API_TLS_CERT` | API TLS 证书文件路径 |
| `NXPANEL_API_TLS_KEY` | API TLS 私钥文件路径 |
| `NXPANEL_API_TLS_SANS` | 自签证书额外 SAN，逗号分隔 |
| `NXPANEL_API_SYSTEM_METRICS_INTERVAL` | 系统指标 SSE 推送间隔 |
| `NXPANEL_API_TRUSTED_PROXIES` | 可信反向代理 IP/CIDR 列表，逗号分隔 |
| `NXPANEL_CAPTCHA_PROVIDER` | CAPTCHA 提供商（`turnstile`、`hcaptcha` 或空） |
| `NXPANEL_CAPTCHA_SITE_KEY` | CAPTCHA Site Key |
| `NXPANEL_CAPTCHA_SECRET_KEY` | CAPTCHA Secret Key |

### Agent 与 Nginx

| 环境变量 | 说明 |
|---|---|
| `NXPANEL_AGENT_SOCKET_PATH` | Agent Unix Socket 路径 |
| `NXPANEL_AGENT_SOCKET_GROUP` | Agent Socket 所属用户组 |
| `NXPANEL_AGENT_TOKEN` | API 与 Agent 共享认证密钥 |
| `NXPANEL_AGENT_ALLOWED_ROOTS` | 追加文件白名单路径 |
| `NXPANEL_NGINX_BIN` | Nginx/OpenResty 二进制路径 |
| `NXPANEL_NGINX_CONF_PATH` | Nginx 主配置文件路径 |
| `NXPANEL_NGINX_PANEL_DIR` | 面板管理的 Nginx 配置目录 |
| `NXPANEL_NGINX_WEB_USER` | Nginx worker 与网站文件默认属主 |
| `NXPANEL_NGINX_LOG_DIR` | 默认站点日志目录 |
| `NXPANEL_NGINX_ALLOWED_ROOT_PREFIXES` | 允许管理的网站根目录前缀，逗号分隔 |
| `NXPANEL_NGINX_ALLOWED_LOG_PREFIXES` | 允许读取和管理的日志目录前缀，逗号分隔 |
| `NXPANEL_NGINX_BACKUP_MAX_COUNT` | 配置备份最大保留数量 |
| `NXPANEL_NGINX_BACKUP_MAX_AGE` | 配置备份最大保留时长 |

### 数据库、更新与模块服务

| 环境变量 | 说明 |
|---|---|
| `NXPANEL_DATABASE_BUSY_TIMEOUT` | SQLite busy timeout |
| `NXPANEL_UPGRADE_ENABLED` | 是否启用升级检测 |
| `NXPANEL_UPGRADE_GITHUB_REPO` | 升级检测使用的 GitHub 仓库 |
| `NXPANEL_MODULE_STORE_URL` | Agent 运行时覆盖模块构建服务 HTTPS 根地址（不带 `/v1/`），详见[模块商店使用指南](../nginx-model/nginx-module-store-usage.md#配置服务地址) |
