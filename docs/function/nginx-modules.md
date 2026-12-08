# Nginx 模块发布与联调

NxPanel 采用**声明式安装 + 角色三权分离 + 申请审批制**架构：

- 主仓库只维护极简的[根签角色授权清单](signing-trust.md)（`update_keys` / `catalog_keys` / `build_keys`），不存放模块列表。
- 模块列表、声明式运行库依赖和源码版本由维护者在 `nginx-module-builder` 的 `/admin/` 自由增删改查并按需**手动同步**，再通过本地 `catalog` 私钥一行命令签名粘贴发布（构建机不持有 `catalog` 私钥）。
- **免构建令牌 + 管理员审批**：用户端发现缺少当前系统对应的 `.so` 时（即使构建服务尚未配置对应运行时适配器），无需配置任何构建令牌，直接在面板点击 **「申请构建」**；构建服务按指纹去重并限流落库为「等待管理员审核」，管理员在 `/admin/?tab=builds` 审核点击 **「允许构建」** 后才由 Worker 启动 Docker 编译。
- **运行时适配器全量 CRUD**：支持在 `/admin/?tab=adapters` 自由增删改查各系统版本/架构/运行时的编译适配器（可一键导入常用 Ubuntu/Debian 模板，也可自定义填写其他发行版或外部预置镜像）。
- **零远程 root 脚本**：彻底取消 `install.sh` / `uninstall.sh`。Agent 验签 `.so` 后由内置开源 Go 代码原子试载、按签名声明安装缺失系统运行库（从系统官方源）、写入配置并平滑重载 Nginx。

- [模块商店使用指南](../nginx-module-store-usage.md) · [模块服务部署指南](../nginx-module-store-deployment.md)

## 本地完整联调（含真实编译、审批与安装）

**只用测试 VM 或临时容器。** 以下步骤可在本地完整跑通「用户申请构建 → 管理员审批 → Docker 真实编译 → 离线签名 → 面板安装 GeoIP2」全链路。

### 方式 1：本地完整跑通 `nginx-module-builder`（推荐）

#### 步骤 1：初始化本地开发数据与测试密钥

在独立构建服务仓库（例如 `local-module-repos/nginx-module-builder`）执行：

```sh
cd local-module-repos/nginx-module-builder
make dev-seed
```

该命令会自动生成 `./.dev/keys/`（包含 `root/trust.pub`、`catalog/`、`build/signing.key` 以及 `/admin/` 登录密钥 `./.dev/keys/web.key`），并将已签名的测试授权清单和示例目录写入 `./.dev/data/store.db`。重复执行幂等，不会覆盖已有密钥。

#### 步骤 2：启动构建服务三进程（3 个终端）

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

#### 步骤 3：在 `/admin/` 准备运行时适配器与模块目录

打开浏览器访问 `http://127.0.0.1:8080/admin/`，输入 `cat ./.dev/keys/web.key` 的内容登录：

1. **配置运行时适配器（`运行时适配器` 页签）**：
   - 可点击 **「一键导入常用 Ubuntu / Debian 预设」**，或手动新增匹配当前测试机系统（如 `ubuntu:24.04` / `debian:12` + `nginx` / `openresty` + 本机架构）的适配器。
   - 对托管 APT 适配器点击 **「构建并启用」**，等待终端 2 的 Worker 拉取基础镜像、校验官方软件源并完成构建（状态变为「已就绪」）。
2. **可选：同步真实模块源码并发布（`模块目录与发布` 页签）**：
   - 编辑模块仓库地址后点击 **「手动同步」**（自动跳过不含根目录 `config` 的历史非源码 Release），再点击 **「准备发布（冻结草稿）」** → 本地运行提示的一行签名命令 → 粘贴单行签名发布。

#### 步骤 4：启动 NxPanel 测试 Agent 与 API 并端到端验收

回到主仓库启动 `module_dev` Agent（**无需任何构建令牌**；测试源隔离在 `/var/lib/nxpanel-nginx-modules-test/`）：

```sh
export NXPANEL_MODULE_TEST_STORE='http://127.0.0.1:8080'
export NXPANEL_MODULE_TEST_ROOT_KEY="$(cat local-module-repos/nginx-module-builder/.dev/keys/root/trust.pub)"
make run-agent BUILD_TAGS=module_dev
```

另开终端启动后端 API（`make run-api`）和前端（或已构建静态资源），打开面板 **Nginx 管理 → 模块管理**（`/nginx?tab=modules`）：

1. 点击 **刷新在线目录** → 选择模块（如 GeoIP2）→ 选择版本 → 预检若提示「需构建」或「需适配后构建」，直接点击 **「申请构建」**，状态变为 **「等待管理员审核」**。
2. 切回 `http://127.0.0.1:8080/admin/?tab=builds`，在 **「待管理员审核的构建申请」** 看到该客户机的系统/架构/Nginx 版本/包版本与申请次数，确认对应适配器就绪后点击 **「允许构建」**。
3. Worker 编译试载、Signer 签名完成后，面板自动刷新为 **「可确认安装」**，点击 **「确认安装」** 即可完成验签、依赖检查与平滑重载。

### 方式 2：Docker 静态测试 Fixture 联调

```sh
docker build -f docker/Dockerfile.nginx --build-arg MODULE_AGENT_BUILD_TAGS=module_dev -t nxpanel:module-dev .
EXAMPLE=${NXPANEL_MODULE_EXAMPLE:-$PWD/local-module-repos/nginx-module-assets-example}
mkdir -p "$PWD/tmp/module-alpine-fixture"
docker run --rm --entrypoint /bin/sh \
  -v "$EXAMPLE/modules/geoip2/build-alpine.sh:/build-module.sh:ro" \
  -v "$PWD/scripts/nginx-module-smoke:/smoke:ro" \
  -v "$PWD/tmp/module-alpine-fixture:/out" nxpanel:module-dev \
  /build-module.sh "$MODULE_RUNTIME_SHA256" /out /smoke
bash scripts/test-nginx-modules-docker.sh nxpanel:module-dev tmp/module-alpine-fixture --manual
```

## 生成生产环境密钥与签发 `trust.json`

`make dev-seed` 仅生成**本地联调测试密钥**（`dev-root-1` 等），**切勿用于生产环境**。生产环境请按以下步骤在可信设备生成正式四权密钥并签发 `trust.json`（详见[根签名与授权](signing-trust.md)）：

1. **生成四对生产 Ed25519 密钥**（`keys/` 已被 `.gitignore` 忽略；`root` 私钥务必离线保管，`catalog` 私钥只留维护者本机）：

   ```sh
   mkdir -p -m 700 ./keys
   # 1) 根密钥（离线设备保管，其 trust.pub 整行作为 NXPANEL_ROOT_PUBLIC_KEY）
   go run ./cmd/nxpanel-update-package -keygen ./keys/root -key-id nxpanel-root-1
   # 2) 面板在线更新密钥（仅用于主仓库发布工作流）
   go run ./cmd/nxpanel-update-package -keygen ./keys/update -key-id release-1
   # 3) 模块目录签发密钥（保留在维护者本机，用于模式 B 本地签发 catalog.json）
   go run ./cmd/nxpanel-update-package -keygen ./keys/catalog -key-id catalog-1
   # 4) 模块构建签名密钥（仅放到构建主机的隔离 signer 容器 secrets/signing.key）
   go run ./cmd/nxpanel-update-package -keygen ./keys/module-build -key-id module-build-1
   ```

   同时为构建服务 `/admin/` 控制台生成高强度登录 Key（写入构建机 `.env` 的 `BUILDER_WEB_KEY`）：

   ```sh
   openssl rand -hex 32
   ```

2. **填写并离线签发角色授权清单 `trust.json`**：

   ```sh
   cp -i catalog/trust/trust.example.json ./keys/trust-draft.json
   # 将 ./keys/update/trust.pub、./keys/catalog/trust.pub、./keys/module-build/trust.pub 的完整一行
   # 分别填入 ./keys/trust-draft.json 的 update_keys、catalog_keys、build_keys 字段

   export NXPANEL_ROOT_PUBLIC_KEY="$(cat ./keys/root/trust.pub)"
   go run ./cmd/nxpanel-trust -sign ./keys/trust-draft.json \
     -key ./keys/root/signing.key -out ./keys/trust-signed
   go run ./cmd/nxpanel-trust -check ./keys/trust-signed
   ```

3. **分发与导入**：
   - 将 `./keys/root/trust.pub` 作为 `NXPANEL_ROOT_PUBLIC_KEY` 编译进 NxPanel 发行版和构建服务镜像。
   - 将 `./keys/module-build/signing.key` 通过 `./deploy.sh --signing-key` 交给构建服务 `signer` 容器。
   - 登录构建服务 `/admin/?tab=trust`，点击 **「更新根签授权清单」**，粘贴 `./keys/trust-signed/trust.json` 与 `trust.sig` 验签生效。

> **离线签发 `trust.json` 与控制台「更新根签授权清单」的关系**：这两步是同一份授权清单的上下游——第 2 步在**离线设备**用 `root` 根私钥签发产出 `trust.json` + `trust.sig`，第 3 步在构建服务 `/admin/?tab=trust` 点击 **「更新根签授权清单」** 粘贴导入，构建服务用内置的根公钥验签入库并通过 `/v1/trust.json` 对外分发。
> - **需要执行这两步的时机**：首次生产部署、授权到期续期（默认 180 天）或轮换/撤销 `catalog`/`build` 角色私钥（递增 `sequence` 重签后再粘贴覆盖）。
> - **不需要执行的时机**：日常新增/修改模块或同步版本（只需在 `/admin/?tab=modules` 用 `catalog` 私钥发布目录）；本地 `make dev-seed` 联调时工具已自动签好并导入测试版 `trust.json`。

## 官方发布

1. **模块源码仓库**（如 `NxPanel-NginxModel-GeoIP2`）：完全独立，**不绑定 NxPanel 主仓库 commit hash，不需要模块私钥或安装脚本**。运行工作流 **Publish GeoIP2 source release**（或直接发布根目录包含 `config` 的标准 Nginx 模块源码 Release）即可产出纯源码归档。
2. **构建服务控制台（`/admin/`）**：
   - 在 **「模块目录与发布」** 页签自由增删改查模块列表，填写 GitHub URL、Nginx 符号及可选的声明式运行库依赖。
   - 点击 **「手动同步」** 拉取新版本源码归档（零后台定时轮询；历史非源码格式 Release 会自动跳过并提示）。
   - 点击 **「准备发布（冻结草稿）」** → 可直接在网页输入 `catalog` 私钥通过浏览器原生 Web Crypto `Ed25519` 本地生成单行签名（私钥绝不上传服务器，签完立即清零缓冲并清空输入框），或在本地终端运行一行 `nxpanel-trust -sign-catalog` 命令核对内容并生成单行签名 → 点击 **「验签并发布」**。
   - 在 **「构建审批与任务」** 页签审核用户提交的按需构建申请；遇到尚未支持的系统组合时，先在 **「运行时适配器」** 页签新增并启用适配器，再点击 **「允许构建」**。
