# Nginx 模块发布与联调

NxPanel 采用**声明式安装 + 角色三权分离 + 申请审批制**架构：

- 主仓库只维护[根签角色授权清单](#生成生产环境密钥与签发授权清单)（`update_keys` / `catalog_keys` / `build_keys`）。
- 模块列表、声明式运行库依赖和源码版本由维护者在 `nginx-module-builder` 的 `/admin/` 自由增删改查并按需**手动同步**，再通过本地 `catalog` 私钥一行命令签名粘贴发布（构建机不持有 `catalog` 私钥）。
- **免构建令牌 + 管理员审批**：用户端发现缺少当前系统对应的 `.so` 时（即使构建服务尚未配置对应运行时适配器），无需配置任何构建令牌，直接在面板点击 **「申请构建」**；构建服务按指纹去重并限流落库为「等待管理员审核」，管理员在 `/admin/?tab=builds` 审核点击 **「允许构建」** 后才由 Worker 启动 Docker 编译。
- **运行时适配器全量 CRUD**：支持在 `/admin/?tab=adapters` 自由增删改查各系统版本/架构/运行时的编译适配器（可一键导入常用 Ubuntu/Debian 模板，也可自定义填写其他发行版或外部预置镜像）。
- **零远程 root 脚本**：彻底取消 `install.sh` / `uninstall.sh`。Agent 验签 `.so` 后由内置开源 Go 代码原子试载、按签名声明安装缺失系统运行库（从系统官方源）、写入配置并平滑重载 Nginx。

- [模块商店使用指南](nginx-module-store-usage.md) · [模块服务部署指南](nginx-module-store-deployment.md)

## 本地完整联调（含真实编译、审批与安装）

**只用测试 VM 或临时容器。** 以下步骤可在本地完整跑通「用户申请构建 → 管理员审批 → Docker 真实编译 → 离线签名 → 面板安装 GeoIP2」全链路。

### 步骤 1：初始化本地开发数据与测试密钥

在独立构建服务仓库（例如 `local-module-repos/nginx-module-builder`）执行：

```sh
cd local-module-repos/nginx-module-builder
make dev-seed
```

该命令会自动生成 `./.dev/keys/`（包含 `root/trust.pub`、`catalog/`、`build/signing.key` 以及 `/admin/` 登录密钥 `./.dev/keys/web.key`），并将已签名的测试授权清单和示例目录写入 `./.dev/data/store.db`。重复执行幂等，不会覆盖已有密钥。

### 步骤 2：启动构建服务三进程（3 个终端）

> 若只想预览目录和管理台 UI，只需启动终端 1；要完成「构建适配器镜像 → 真实编译 `.so` → 签名交付」，需同时启动终端 1、2、3（且本机已运行 Docker）。

**终端 1 — API 与 `/admin/` 控制台：**

```sh
cd local-module-repos/nginx-module-builder
export NXPANEL_ROOT_PUBLIC_KEY="$(cat ./.dev/keys/root/trust.pub)"
export BUILDER_WEB_KEY="$(cat ./.dev/keys/web.key)"
export BUILDER_WEB_DEV_HTTP=1
make dev
```

> 本地 HTTP 调试必须设置 `BUILDER_WEB_KEY`（32–256 字节无空白）和 `BUILDER_WEB_DEV_HTTP=1`；未设置 `BUILDER_WEB_KEY` 时 `/admin/` 路由默认关闭并返回 404。

**终端 2 — Worker（负责构建运行时适配器镜像和编译 `.so`，需本机 Docker）：**

```sh
cd local-module-repos/nginx-module-builder
mkdir -p ./.dev/work ./.dev/staging
export NXPANEL_ROOT_PUBLIC_KEY="$(cat ./.dev/keys/root/trust.pub)"
export BUILDER_WORK="$PWD/.dev/work"
export BUILDER_STAGING="$PWD/.dev/staging"
make dev ROLE=worker
```

> `BUILDER_WORK` 必须是宿主机与 Docker 看到的同一绝对路径；Worker 默认开启适配器镜像构建（`BUILDER_MANAGE_ADAPTERS=1`）。

**终端 3 — Signer（负责校验 ELF 符号并用 `build` 私钥签发 `.so`）：**

```sh
cd local-module-repos/nginx-module-builder
export NXPANEL_ROOT_PUBLIC_KEY="$(cat ./.dev/keys/root/trust.pub)"
export BUILDER_STAGING="$PWD/.dev/staging"
export BUILDER_SIGNING_KEY_FILE="$PWD/.dev/keys/build/signing.key"
make dev ROLE=signer
```

### 步骤 3：在 `/admin/` 准备运行时适配器与模块目录

打开浏览器访问 `http://127.0.0.1:8080/admin/`，输入 `cat ./.dev/keys/web.key` 的内容登录：

1. **配置运行时适配器（`运行时适配器` 页签）**：
   - 可点击 **「一键导入常用 Ubuntu / Debian 预设」**，或手动新增匹配当前测试机系统（如 `ubuntu:24.04` / `debian:12` + `nginx` / `openresty` + 本机架构）的适配器。
   - 对托管 APT 适配器点击 **「构建并启用」**，等待终端 2 的 Worker 拉取基础镜像、校验官方软件源并完成构建（状态变为「已就绪」）。
2. **可选：同步真实模块源码并发布（`模块目录与发布` 页签）**：
   - 编辑模块仓库地址后点击 **「手动同步」**（自动跳过不含根目录 `config` 的历史非源码 Release），再点击 **「准备发布（冻结草稿）」** → 本地运行提示的一行签名命令 → 粘贴单行签名发布。

### 步骤 4：启动 NxPanel 测试 Agent 与 API 并端到端验收

回到主仓库启动 `module_dev` Agent（**无需任何构建令牌**；测试源隔离在 `/var/lib/nxpanel-nginx-modules-test/`）：

本地调试命令:
```sh
export NXPANEL_MODULE_TEST_STORE='http://127.0.0.1:8080'
export NXPANEL_MODULE_TEST_ROOT_KEY="$(cat local-module-repos/nginx-module-builder/.dev/keys/root/trust.pub)"
make run-agent BUILD_TAGS=module_dev
```

本地连接生产环境调试命令:
```sh
unset NXPANEL_MODULE_TEST_STORE NXPANEL_MODULE_TEST_ROOT_KEY
export NXPANEL_MODULE_STORE_URL='https://nx-ng-model-builder.326333.xyz'
export NXPANEL_ROOT_PUBLIC_KEY="$(cat keys/root/trust.pub)"
make run-agent
```

> 正式模式读写 /var/lib/nxpanel-nginx-modules（测试模式是 /var/lib/nxpanel-nginx-modules-test）

另开终端启动后端 API（`make run-api`）和前端（或已构建静态资源），打开面板 **Nginx 管理 → 模块管理**（`/nginx?tab=modules`）：

1. 点击 **刷新在线目录** → 选择模块（如 GeoIP2）→ 选择版本 → 预检若提示「需构建」或「需适配后构建」，直接点击 **「申请构建」**，状态变为 **「等待管理员审核」**。
2. 切回 `http://127.0.0.1:8080/admin/?tab=builds`，在 **「待管理员审核的构建申请」** 看到该客户机的系统/架构/Nginx 版本/包版本与申请次数，确认对应适配器就绪后点击 **「允许构建」**。
3. Worker 编译试载、Signer 签名完成后，面板自动刷新为 **「可确认安装」**，点击 **「确认安装」** 即可完成验签、依赖检查与平滑重载。
4. 目录中有其他版本时，点击 **切换版本**，选择目标版本并完成预检。点击 **确认切换并重启** 后核对当前版本和站点功能。切换会重启目标实例，详见[版本切换说明](nginx-module-store-usage.md#切换已安装模块的版本)。

### Docker 版本切换回归

用 `--build-arg MODULE_AGENT_BUILD_TAGS=module_dev` 构建测试镜像，运行 `bash scripts/test-nginx-modules-docker.sh <镜像> <产物目录>`。Nginx 和 OpenResty 各使用与镜像运行时匹配的 Alpine 构建产物。

- 产物目录包含 `target.json`、`ngx_http_geoip2_module.so` 和从 [HTTP 测试模块](../../scripts/nginx-module-smoke/) 编译的 `ngx_http_nxpanel_fixture_module.so`。
- 再使用 `-DNXPANEL_FIXTURE_LEGACY` 编译一次 HTTP 测试模块，将同名文件放到产物目录的 `legacy/` 下。脚本据此启用升级、降级和旧指令不兼容时的回滚测试，按实际 HTTP 响应核对版本。
- 验证地域规则时，在 `legacy/` 下另放一份不同构建的 `ngx_http_geoip2_module.so`，并设置 `NXPANEL_GEOIP2_TEST_DB` 指向 MaxMind 的 `GeoIP2-Country-Test.mmdb`。脚本检查切换前后的国家查询结果、共享配置和数据库摘要。

## 生成生产环境密钥与签发授权清单

`make dev-seed` 仅生成**本地联调测试密钥**（`dev-root-1` 等），**切勿用于生产环境**。面板只认编译期内置的根公钥，根私钥只负责给极简的角色授权清单（`trust.json`）签字。各角色密钥严格隔离，禁止混用：

| 角色密钥 | 存放位置 | 用途 |
| --- | --- | --- |
| 根密钥 (`root`) | **离线可信设备** | 签发角色授权清单 `trust.json`；其公钥 `trust.pub` 整行即 `NXPANEL_ROOT_PUBLIC_KEY` |
| 面板更新 (`update`) | 主仓库 `release-signing` 环境 Secret | 签发面板在线更新清单 |
| 模块目录 (`catalog`) | **维护者本机**（不上传构建机） | 对 `/admin/` 冻结的目录草稿执行本地签名发布 `catalog.json` |
| 模块构建 (`module-build`) | 构建主机 `secrets/signing.key`（`0600`） | 仅挂载到无网络的 `signer` 容器，只签发按需编译的 `.so` 成品 |

每对密钥均产出公钥 `trust.pub`（`key-id:BASE64`，可公开）与私钥 `signing.key`（权限 `0600`）。

1. **生成四对正式 Ed25519 密钥**（在 NxPanel 主仓库根目录运行；`./keys/` 已被 `.gitignore` 忽略，离线设备也可改用独立目录如 `$HOME/nxpanel-prod-keys`）：

   ```bash
   mkdir -p -m 700 ./keys
   go run ./cmd/nxpanel-update-package -keygen ./keys/root -key-id nxpanel-root-1
   go run ./cmd/nxpanel-update-package -keygen ./keys/update -key-id release-1
   go run ./cmd/nxpanel-update-package -keygen ./keys/catalog -key-id catalog-1
   go run ./cmd/nxpanel-update-package -keygen ./keys/module-build -key-id module-build-1
   ```

   同时为构建服务 `/admin/` 控制台生成高强度登录 Key（写入构建机 `.env` 的 `BUILDER_WEB_KEY`）：

   ```bash
   openssl rand -hex 32
   ```

2. **生成并离线签发 `trust.json` / `trust.sig`**：

   ```bash
   cat > ./keys/trust-draft.json <<EOF
   {
     "version": 1,
     "sequence": 1,
     "update_keys": "$(cat ./keys/update/trust.pub)",
     "catalog_keys": "$(cat ./keys/catalog/trust.pub)",
     "build_keys": "$(cat ./keys/module-build/trust.pub)"
   }
   EOF

   export NXPANEL_ROOT_PUBLIC_KEY="$(cat ./keys/root/trust.pub)"
   go run ./cmd/nxpanel-trust -sign ./keys/trust-draft.json \
     -key ./keys/root/signing.key -out ./keys/trust-signed
   go run ./cmd/nxpanel-trust -check ./keys/trust-signed
   ```

   > `version` 保持 `1`；每次更新清单时 `sequence` 必须严格递增（防回滚）；未显式指定 `issued_at`/`expires_at` 时默认从签名起有效 180 天。

3. **分发与导入产出文件**：
   - `./keys/root/trust.pub` → 作为 `NXPANEL_ROOT_PUBLIC_KEY`（搭配模块构建服务地址 `NXPANEL_MODULE_STORE_URL`）编译进 NxPanel 发行版与 `nginx-module-builder` 镜像，注入方式见[构建与 Release 流程](../dev/release.md#编译期注入配置)。
   - `./keys/update/signing.key` → 写入主仓库受保护的 `release-signing` 环境 Secret（`NXPANEL_UPDATE_SIGNING_KEYS`）；面板在线更新需将 `trust-signed/trust.json` 与 `trust.sig` 提交到主仓库 `catalog/trust/`。
   - `./keys/module-build/signing.key` → 部署构建服务时通过 `./deploy.sh --signing-key` 交给无网络 `signer` 容器。
   - `./keys/trust-signed/trust.json` 与 `trust.sig` → 登录构建服务 `/admin/?tab=trust`，点击 **「更新根签授权清单」** 粘贴提交，验签入库后通过 `/v1/trust.json` 对外分发（也支持 CLI `nginx-module-builder import <dir>`）。
   - `./keys/catalog/signing.key` → 留在维护者本机，日常在网页本地或终端签发 `catalog.json`。

> **离线签发 `trust.json` 与控制台「更新根签授权清单」的关系**：第 2 步在**离线设备**用 `root` 根私钥签发产出 `trust.json` + `trust.sig`，第 3 步在构建服务 `/admin/?tab=trust` 点击 **「更新根签授权清单」** 粘贴导入，由构建服务用内置根公钥验签入库并对外分发。
> - **需要执行的时机**：首次生产部署、授权到期续期（默认 180 天）、或轮换/撤销角色私钥（从 `trust-draft.json` 移除泄露公钥、递增 `sequence` 重签后再导入覆盖；若需更换根公钥，须使用内置新根公钥的面板发行包和构建服务镜像重新导入并清理旧快照）。
> - **不需要执行的时机**：日常新增/修改模块或同步版本（只需在 `/admin/?tab=modules` 用 `catalog` 私钥发布目录）；本地 `make dev-seed` 联调时工具已自动签好并导入测试版 `trust.json`。

## 官方发布

1. **模块源码仓库**（如 `NxPanel-NginxModel-GeoIP2`）：完全独立，**不绑定 NxPanel 主仓库 commit hash，不需要模块私钥或安装脚本**。运行工作流 **Publish GeoIP2 source release**（或直接发布根目录包含 `config` 的标准 Nginx 模块源码 Release）即可产出纯源码归档。
2. **构建服务控制台（`/admin/`）**：
   - 在 **「模块目录与发布」** 页签自由增删改查模块列表，填写 GitHub URL、Nginx 符号及可选的声明式运行库依赖。
   - 点击 **「手动同步」** 拉取新版本源码归档（零后台定时轮询；历史非源码格式 Release 会自动跳过并提示）。
   - 点击 **「准备发布（冻结草稿）」** → 可直接在网页输入 `catalog` 私钥通过浏览器原生 Web Crypto `Ed25519` 本地生成单行签名（私钥绝不上传服务器，签完立即清零缓冲并清空输入框），或在本地终端运行一行 `nxpanel-trust -sign-catalog` 命令核对内容并生成单行签名 → 点击 **「验签并发布」**。
   - 在 **「构建审批与任务」** 页签审核用户提交的按需构建申请；遇到尚未支持的系统组合时，先在 **「运行时适配器」** 页签新增并启用适配器，再点击 **「允许构建」**。
