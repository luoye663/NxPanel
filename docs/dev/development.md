# 源码构建与开发指南

本文面向需要在本地编译、调试或参与开发的贡献者。代码规范、安全红线与提交要求请同时阅读 [CONTRIBUTING.md](../../CONTRIBUTING.md)。

## 前置环境

- **Go**：1.25+
- **Node.js**：24+
- **pnpm**
- **Nginx** 或 **OpenResty**（集成调试与运行时测试需要）

## 从源码构建并启动

```bash
git clone https://github.com/luoye663/nxpanel.git
cd nxpanel

# 准备本地配置文件并生成随机 Agent Token
cp configs/config.example.yaml configs/config.yaml
sed -i "s/change-me-in-production/$(openssl rand -base64 32)/" configs/config.yaml

# 完整构建（React 前端 + Go 二进制）
make all

# 终端 1：启动 Agent（需要 root 权限）
sudo ./bin/nxpanel-agent -config configs/config.yaml

# 终端 2：启动 API
./bin/nxpanel-api -config configs/config.yaml
```

首次启动会自动生成隐藏登录路径并输出到日志，访问地址格式为：

```text
https://127.0.0.1:18888/<随机登录入口>
```

> 克隆仓库后建议运行一次 `make setup-git-hooks`，启用仓库内置的 commit message 校验钩子。

## 常用开发命令

```bash
# 构建前端 + 全部 Go 二进制（api / agent / updater）
make all

# 仅构建全部 Go 二进制
make build

# 分别构建单个组件
make build-api
make build-agent
make build-updater
make build-frontend

# 运行后端单元测试
make test

# Go 静态分析与代码检查
make vet
make lint
make fmt

# React 前端类型检查与生产构建
cd webapp-react && pnpm type-check
cd webapp-react && pnpm build

# 启动 React 前端开发服务器（自动读取 configs/config.yaml 中的 api.login_path）
make run-web

# 生成本地宿主机发布包（不会发布 GitHub Release）
make release

# 构建本地 Docker 镜像（nginx / openresty 两个变体）
make docker-build-nginx
make docker-build-openresty

# 安装脚本发行版兼容性测试（需 Docker）
make test-install-compat
make test-install-compat-full
```

## 专题本地联调

- **面板在线更新联调**（测试源、宿主机通道检查与 Docker 暂存/回滚验证）：见[面板在线更新 — 本地 Nginx 联调](../function/web-update.md#本地-nginx-联调)
- **Nginx 模块商店联调**（本地构建服务、审批与真实编译安装）：见[Nginx 模块发布与联调](../nginx-model/nginx-modules.md#本地完整联调含真实编译审批与安装)
- **架构与进程边界参考**：见[架构与进程边界](../architecture.md)
