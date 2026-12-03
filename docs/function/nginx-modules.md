# Nginx 模块管理

NxPanel 从主仓库 `main` 的签名目录发现模块，选中模块后才去对应 GitHub 仓库查询 Release。模块仓库发布源码、构建脚本和签名清单。Agent 在当前运行 Nginx/OpenResty 的环境里编译 `.so`，检查配置并平滑重载。此流程不需要构建服务、令牌或预编译模块。

## 安装与卸载

1. 确认 Nginx/OpenResty 由 NxPanel 管理、正在运行且有活跃 worker。选择 **Nginx 管理 → 模块管理 → 刷新在线目录**。
2. 选择模块及其正式 Release，预检通过后确认。宿主机上缺少依赖时，按模块仓库说明从可信系统源安装；Docker 依赖随镜像构建，模块编译发生在 NxPanel 容器内。
3. 安装 GeoIP2 后，在 **GeoIP 设置**另行安装 MMDB，再启用需要的地域规则。

Linux 需启用 Landlock ABI 3+ 和 seccomp（通常为 Linux 6.2 或更新版本，并取决于内核与容器安全策略）。当前运行时必须匹配 Release 中经过验证的系统、架构、运行时版本、二进制摘要和 `nginx -V` 构建参数。没有匹配配方、隔离不可用或缺少依赖时，面板不会开始构建。

Docker 镜像使用专用编译 UID。若宿主机上其他服务占用该 UID 并触发进程上限，自建镜像时可用 `MODULE_BUILD_UID` 指定未占用的 UID。

卸载前移除使用该模块的 Nginx 指令和面板规则。Agent 根据本地凭据事务性移除受管加载项，支持离线卸载，不运行模块仓库的卸载脚本；MMDB 和系统运行库保留。更换运行时或重建容器前应先卸载模块，避免持久化配置仍引用旧 `.so`。若显示「需人工核对」，保留操作记录、备份和模块状态目录下的 `activation.json`，检查配置与 Nginx worker 状态后再处理。

## 签名与发布

- `catalog/nginx-modules/modules.json` 保持 JSON 数组，现有 `repository`（`owner/repo`）、`id`、`symbol` 和 `keys` 定义每个模块的发布授权。Agent 内置离线根公钥，核验独立签名 `modules.sig.json` 的签名用途、序号与有效期。离线缓存只供展示。
- 模块仓库在正式 Release 提供 `module-release.json`、`module-release.sig.json` 和 `<id>-source-<sha256>.tar.gz`；清单绑定仓库、模块 ID/符号、tag、Git 提交、源码摘要和构建配方。tag 指向的提交变化会阻止安装。已登记模块发新版本无需重签目录；更换发布公钥时先更新根签目录。
- 源码归档只包含普通文件和目录，根目录含 `build.sh`。脚本以 `/bin/sh` 运行，接收 `NXMODULE_RUNTIME`、`NXMODULE_RUNTIME_VERSION`、`NXMODULE_CONFIGURE_SHA256`，在当前工作目录生成 `module.so`。所有构建输入随包提供；脚本不能联网、安装系统依赖或访问面板配置。**签名意味着信任发布者的模块代码**：Nginx 加载的本机 `.so` 在 Nginx 进程内运行。
- 模块仓库的 GitHub Actions 使用固定的运行时镜像，对同一份候选源码验证编译、加载、功能和卸载。签名任务与构建任务分开，只给验证过的源码签名，Release 不上传 `.so`。以 [GeoIP2 模块仓库](https://github.com/luoye663/NxPanel-NginxModel-GeoIP2) 为例。

首次签目录时，在离线机设置 `NXPANEL_ROOT_PUBLIC_KEY` 和 `NXPANEL_ROOT_SIGNING_KEY`，使用 `-sequence 1`；后续签发用 `-base-index-dir` 指向上一版已验证的目录。先在可信渠道审核仓库和发布公钥，再将目录和签名一起合入 `main`。根私钥不存 GitHub。普通发布只使用受保护环境的模块发布私钥。

```sh
go run ./cmd/nxpanel-module-catalog -input catalog/nginx-modules/modules.json \
  -output /path/to/signed-index -sequence 1 sign-index
go run ./cmd/nxpanel-module-catalog -input /path/to/signed-index check-index
```

## 本地联调

先按模块仓库说明生成包含 `candidate.json`、`source.tar.gz` 和测试 MMDB 的候选目录。使用独立 Docker 容器测试；开发签名只由 `module_dev` Agent 接受。测试 OpenResty 时更换 Dockerfile。

```sh
docker build -f docker/Dockerfile.nginx --build-arg MODULE_AGENT_BUILD_TAGS=module_dev -t nxpanel:module-dev .
bash scripts/test-nginx-modules-docker.sh nxpanel:module-dev /path/to/candidate
```
