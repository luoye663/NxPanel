# Nginx 模块发布与联调

NxPanel 采用**声明式安装 + 角色三权分离**架构：

- 主仓库只维护极简的[根签角色授权清单](signing-trust.md)（`update_keys` / `catalog_keys` / `build_keys`），不存放模块列表。
- 模块列表、声明式运行库依赖和源码版本由维护者在 `nginx-module-builder` 的 `/admin/` 自由增删改查并按需**手动同步**，再通过本地 `catalog` 私钥一行命令签名粘贴发布（构建机不持有 `catalog` 私钥）。
- **零远程 root 脚本**：彻底取消 `install.sh` / `uninstall.sh`。Agent 验签 `.so` 后由内置开源 Go 代码原子试载、按签名声明安装缺失系统运行库（从系统官方源）、写入配置并平滑重载 Nginx。

- [模块商店使用指南](../nginx-module-store-usage.md) · [模块服务部署指南](../nginx-module-store-deployment.md)

## 本地快速联调（零 GitHub，30 秒启动）

**只用测试 VM 或临时容器。**

### 方式 1：直连本地 `nginx-module-builder`（推荐）

1. 在独立构建服务仓库（例如 `local-module-repos/nginx-module-builder`）一键初始化本地测试密钥和示例目录：

   ```sh
   make dev-seed
   ```

2. 按命令提示导出测试环境变量并启动构建服务（若要同时打开 `/admin/` 控制台，必须设置 32 位以上的 `BUILDER_WEB_KEY`；本地 HTTP 还需 `BUILDER_WEB_DEV_HTTP=1`）：

   ```sh
   export NXPANEL_ROOT_PUBLIC_KEY="$(cat ./.dev/keys/root/trust.pub)"
   export BUILDER_WEB_KEY="$(cat ./.dev/keys/web.key)"
   export BUILDER_WEB_DEV_HTTP=1
   make dev
   ```

   打开 `http://127.0.0.1:8080/admin/`，输入 `./.dev/keys/web.key` 的内容即可登录控制台。

3. 在主仓库启动 `module_dev` Agent 指向本地构建服务（测试源使用 `/var/lib/nxpanel-nginx-modules-test/`，与正式环境隔离）：

   ```sh
   NXPANEL_MODULE_TEST_STORE=http://127.0.0.1:8080 \
   NXPANEL_MODULE_TEST_ROOT_KEY="$(cat local-module-repos/nginx-module-builder/.dev/keys/root/trust.pub)" \
   make run-agent BUILD_TAGS=module_dev
   ```

4. 启动 API（`make run-api`）并打开面板 **Nginx 管理 → 模块管理**，即可完整联调目录刷新、版本选择、预检和构建服务状态。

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

## 官方发布

1. **模块源码仓库**（如 `NxPanel-NginxModel-GeoIP2`）：完全独立，**不绑定 NxPanel 主仓库 commit hash，不需要模块私钥或安装脚本**。运行工作流 **Publish GeoIP2 source release**（或直接发布带 `config` 的标准 GitHub Release）即可产出纯源码归档。
2. **构建服务控制台（`/admin/`）**：
   - 在模块列表中添加或编辑模块，填写 GitHub URL、Nginx 符号及可选的声明式运行库依赖。
   - 点击 **「手动同步」** 拉取新版本源码归档（零后台定时轮询）。
   - 点击 **「准备发布（冻结草稿）」** → 在本地终端运行控制台给出的一行 `nxpanel-trust -sign-catalog` 命令核对内容并生成单行签名 → 粘贴回网页点击 **「验签并发布」**。
