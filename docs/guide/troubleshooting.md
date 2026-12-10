# 排障指南

## 查看服务状态与日志

### 宿主机（systemd）

查看服务状态：

```bash
sudo systemctl status nxpanel-agent
sudo systemctl status nxpanel-api
sudo systemctl status nxpanel-updater
```

实时查看 systemd 日志：

```bash
sudo journalctl -u nxpanel-agent -f
sudo journalctl -u nxpanel-api -f
```

### Docker 部署

```bash
docker logs -f nxpanel
```

查看首次生成的随机登录入口：

```bash
docker logs nxpanel 2>&1 | grep login_path
```

### 文件日志位置

默认位于数据目录 `data_dir` 下（宿主机默认为 `/opt/nxpanel/data`，Docker 为 `./data`）：

```text
data_dir/logs/agent.log
data_dir/logs/api.log
data_dir/logs/tasks/
```

## 常见问题

| 现象 | 排查方向 |
|---|---|
| API 无法连接 Agent | 检查 `/run/nxpanel/agent.sock` 是否存在、权限是否为 `0660`、`agent.socket_group` 是否包含 API 运行用户 |
| Agent 启动失败 | 检查 `agent.token` 是否为空、配置文件路径是否正确、Nginx 模板目录是否存在 |
| 浏览器提示 HTTPS 安全警告 | 面板默认使用自动生成的自签名证书；生产环境请配置正式 TLS 证书，或置于可信 HTTPS 反向代理之后 |
| 站点日志切割未执行 | 检查计划任务中心里的 `nginx_log_rotation` 系统任务是否已启用，以及最近执行历史是否报错 |
| 日志出现「配置已通过 RPC 回写」 | 正常现象，表示 API 通过 Agent 白名单 RPC 写回了 `config.yaml` |
| Nginx reload 失败 | 在操作记录中查看 `stderr`，对照 `nginx -t` 输出与自动生成的配置备份 |
| 存在多个 Nginx 主进程且无法重启 | 在 **Nginx 管理 → 运行状态与控制** 核对 PID 与配置路径。面板仅重启唯一核验的实例，请检查是否有残留同配置主进程、服务归属不一致或共用 PID 文件，切勿仅凭进程名强杀 |
| 重启已执行但运行状态未确认 | 先刷新运行状态，不要立即重复点击重启；对照操作记录、Agent 日志中的 `verify_restart` 及 systemd 报告的主进程 PID |
| 访问前端页面返回 404 | 源码运行环境下检查 `web/dist` 是否已构建，执行 `make build-frontend` 后重试 |

## 手动启动的 Nginx 实例说明

对于非 systemd 托管、手工启动的 Nginx/OpenResty，只有在 Agent 能够安全核验守护进程、启动配置路径和独立 PID 文件时（Linux 需支持 `pidfd`），面板才允许直接执行重启。若无法核验，请使用该实例原有的运维方式进行启停。

## 更多专题排查

- 在线更新下载失败、只读 `/tmp` 或自动回滚排查：参见[面板在线更新 — 更新失败与恢复](../function/web-update.md#更新失败与恢复)
- Nginx 动态模块安装、卸载与按需构建排查：参见[模块商店使用指南 — 卸载、升级和排查](../nginx-model/nginx-module-store-usage.md#卸载升级和排查)
