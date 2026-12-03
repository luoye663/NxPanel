# Nginx 模块：本地开发与签名发布

NxPanel 从主仓库 `main` 读取签名过的模块列表。你点「安装」后，面板才去列表里的 GitHub 仓库查版本。确认安装时，Agent 验证源码，在当前 Nginx 运行环境里编译成 `.so`，检查配置并平滑重载。用户不需要构建服务、GitHub 令牌或别人预编译的 `.so`。

只想开发和调试？做完第 1～4 步即可。**本地测试签名由工具临时生成，不需要正式私钥，也不用改 GitHub 上的目录。**

## 1. 准备本地环境

- 用 Linux `amd64` 实体机或虚拟机。GeoIP2 示例的验证配方目前是 `amd64`。内核需要支持 Landlock ABI 3 或更高版本（通常是 Linux 6.2 起），并启用 seccomp；Docker 的安全策略也要允许 Agent 使用这些隔离能力。
- 安装 Docker Engine（带 BuildKit）、Go（版本见 [`go.mod`](../../go.mod)）、Git、Bash、`curl`、`jq` 和 `openssl`。先用 `docker info` 确认能连接 Docker。前端在镜像中构建，不需要在宿主机上安装 Node.js。
- 准备两份源码：NxPanel 和 [GeoIP2 模块仓库](https://github.com/luoye663/NxPanel-NginxModel-GeoIP2)。GeoIP2 要检出支持本地构建的版本：仓库中应有 `prepare-release.sh` 和 `modules/geoip2/build.sh`。以下命令在 **NxPanel 仓库根目录**用同一个 Bash 终端执行。

```bash
# 把下面的路径换成你自己的 GeoIP2 仓库路径。
GEOIP2_REPO=/path/to/NxPanel-NginxModel-GeoIP2
WORK=$(mktemp -d /tmp/nxpanel-module-dev.XXXXXX)
```

## 2. 打包源码，跑一遍自动测试

先编译测试用的 Agent，再生成候选包。`v3.5.0` 是本地测试用的示例版本，不会在 GitHub 创建 tag。脚本会在 Ubuntu Nginx、Alpine Nginx 和 Alpine OpenResty 三个环境中验证同一份源码；首次需要下载镜像、上游源码和测试数据库。

```bash
CGO_ENABLED=0 go build -o "$WORK/nxpanel-agent" ./cmd/nxpanel-agent
bash "$GEOIP2_REPO/prepare-release.sh" \
  luoye663/NxPanel-NginxModel-GeoIP2 v3.5.0 "$WORK/candidate" "$WORK/nxpanel-agent"
```

成功后，`$WORK/candidate/` 里有三个文件：`candidate.json` 记录版本、提交和构建配方，`source.tar.gz` 是带构建脚本的源码包，`test.mmdb` 是测试用的地理数据库。`candidate` 必须是尚未创建的目录，重跑时用新的工作目录。

接着构建面板的开发镜像，启动临时面板跑自动测试：

```bash
IMAGE=nxpanel:module-dev
docker build -f docker/Dockerfile.nginx \
  --build-arg MODULE_AGENT_BUILD_TAGS=module_dev -t "$IMAGE" .
bash scripts/test-nginx-modules-docker.sh "$IMAGE" "$WORK/candidate"
```

看到 `Verified: tampered source refused, local GeoIP2 install, rollback and offline unload.` 就通过了。脚本验证改坏的源码包不能安装、正常包可以编译加载、卸载碰到配置错误会回滚，以及测试源断开后仍能卸载，最后自动清理容器。要测 OpenResty，把 Dockerfile 换成 `docker/Dockerfile.openresty`，镜像名换成 `nxpanel:module-dev-openresty` 再执行。

## 3. 打开页面手动调试

### 生成本地测试源

下面的 `fixture` 命令会临时生成两对密钥，签出测试目录和测试 Release。`feed/` 是要通过 HTTP 提供的文件，`trust.pub` 是测试 Agent 用来验签的公钥。正式 Agent 不接受这些测试签名。

```bash
go run ./cmd/nxpanel-module-catalog \
  -input "$WORK/candidate/candidate.json" -archive "$WORK/candidate/source.tar.gz" \
  -output "$WORK/fixture" fixture
```

### 启动测试源和面板

启动两个容器：一个把测试文件当成静态文件提供，另一个运行 NxPanel。两个容器在同一个 Docker 网络里，所以面板可以通过 `module-feed` 找到测试源；只有面板端口映射到本机。

```bash
NETWORK=nxpanel-module-$(openssl rand -hex 4)
FEED=$NETWORK-feed
PANEL=$NETWORK-panel
docker network create "$NETWORK"
docker run -d --name "$FEED" --network "$NETWORK" --network-alias module-feed \
  --entrypoint /bin/sh \
  --mount "type=bind,source=$WORK/fixture/feed,target=/feed,readonly" \
  "$IMAGE" -ec '
    printf "pid /tmp/feed.pid; error_log stderr; events {} http { access_log /dev/stdout; server { listen 80; root /feed; } }" > /tmp/feed.conf
    exec "$NXPANEL_NGINX_BIN" -e stderr -c /tmp/feed.conf -g "daemon off;"
  '
docker run -d --name "$PANEL" --network "$NETWORK" -p 127.0.0.1::18888 \
  -e NXPANEL_API_LOGIN_PATH=/nx-module-local \
  -e "NXPANEL_AGENT_TOKEN=$(openssl rand -hex 32)" \
  -e NXPANEL_MODULE_TEST_FEED=http://module-feed/modules.json \
  -e "NXPANEL_MODULE_TEST_KEYS=$(cat "$WORK/fixture/trust.pub")" "$IMAGE"
printf '面板地址：https://%s/nx-module-local\n' "$(docker port "$PANEL" 18888/tcp)"
```

1. 打开打印出来的地址。浏览器会提示这是自签证书，确认地址是 `127.0.0.1` 后继续。第一次进入时创建测试管理员并登录。
2. 进 **Nginx 管理 → 模块管理**，检查页面提示「当前使用本地测试源」，点 **刷新在线目录**。
3. 点 GeoIP2 的 **安装**，选择 `v3.5.0`。等预检通过后确认安装，成功后模块显示为「已启用」。GeoIP2 的模块加载与 MMDB 配置是两件事；跑实际地理查询还需要 MMDB，第 2 步的候选验证已测试查询。
4. 想试离线卸载，先执行 `docker stop "$FEED"`，刷新目录看到刷新失败后，仍可卸载已经加载的模块。

## 4. 看报错、修改、重试

```bash
docker logs --tail 100 "$PANEL"
docker logs --tail 30 "$FEED"
docker exec "$PANEL" /bin/sh -c '"$NXPANEL_NGINX_BIN" -t -c "$NXPANEL_NGINX_CONF_PATH"'
docker exec "$PANEL" /bin/sh -c '"$NXPANEL_NGINX_BIN" -V'
```

- **目录没出来**：看测试源日志有没有 `GET /modules.json`。检查两个容器是否在同一网络、镜像是否带 `module_dev`，以及传入的公钥是否来自当前 `fixture`。每次重新生成 `fixture` 都会换测试密钥，要用它重新创建面板容器。
- **预检提示没有匹配配方**：检查 `candidate.json`。系统、架构、运行时版本、二进制 SHA-256、`nginx -V` 的构建参数都必须匹配。即使版本号相同，换了镜像或发行版软件包也可能不匹配；要用实际目标环境重新跑候选验证，别手填配方绕过检查。
- **编译或加载失败**：先看页面上的构建详情。缺依赖时按模块仓库说明补齐；脚本不会自动安装软件包。隔离不可用时检查内核和 Docker 安全策略。配置检查失败时对照上面的 `nginx -t` 输出；不要手动加载未经验证的 `.so`。
- **改了代码**：改 NxPanel 就重建开发镜像，同时用更新后的 Agent 重新生成候选包验证；改模块就重新跑 `prepare-release.sh`。用新的候选包生成测试源，再起一套测试容器复测。

手动测试结束，清理本次创建的容器和网络：

```bash
docker rm -fv "$PANEL" "$FEED"
docker network rm "$NETWORK"
```

## 5. 给正式模块登记公钥

正式安装有两道签名。**NxPanel 的根私钥签模块列表**，表示允许哪个 GitHub 仓库用哪把公钥发哪个模块；**模块的发布私钥签每个 Release**，表示这份源码和构建配方确实由该模块发布。Agent 内置根公钥，沿着这两道签名核对仓库、模块 ID、导出符号、tag、提交和源码摘要。仓库名对上只是第一步，不能代替验签。

**生成模块密钥。** 已有发布密钥时直接复用。初次登记时在可信机器上生成一对 Ed25519 密钥（命令名虽然有 `update`，但 `-keygen` 只是生成密钥）：

```bash
KEY_DIR=$(mktemp -d /tmp/nxpanel-module-keys.XXXXXX)
go run ./cmd/nxpanel-update-package -keygen "$KEY_DIR/geoip2" -key-id geoip2-1
```

`trust.pub` 和 `signing.key` 都是一整行 `密钥ID:base64`。把 `trust.pub` 的整行填到模块目录项的 `keys`，`signing.key` 留给模块发布者，不能贴到 PR 或聊天里，也不能提交 Git。模块发布密钥与在线更新密钥分开用。

**更新模块列表。** 编辑 [`catalog/nginx-modules/modules.json`](../../catalog/nginx-modules/modules.json)，保持最外层是数组：`id` 是模块短名（如 `geoip2`），`name` 和 `description` 用于面板展示，`repository` 填 `owner/repo`（不是 URL），`symbol` 填模块导出符号（如 `ngx_http_geoip2_module`），`keys` 填刚才的公钥。已登记模块发新版本不用改列表；新增模块、换公钥或目录即将过期时才需要重新签列表。

**请 NxPanel 维护者离线签列表。** 把已审核的列表和签名工具带到离线机。如果离线机没有 Go 依赖，先用 `go build` 编译好工具，再把下列命令里的 `go run ./cmd/nxpanel-module-catalog` 换成编译出的可执行文件。已有正式根密钥必须继续用原来的；仅想练手时，在临时目录另用 `-keygen` 生成一对练习根密钥，签出的文件不要合到 `main`。

```bash
# 换成维护者保存根密钥的位置。不要开启 shell 的 set -x。
ROOT_DIR=/secure/offline/nxpanel-root
export NXPANEL_ROOT_PUBLIC_KEY="$(cat "$ROOT_DIR/trust.pub")"
SIGNED_INDEX=$(mktemp -d /tmp/nxpanel-signed-index.XXXXXX)

# 仅在首次签发新格式目录时执行；已有同格式签名时看下一段。
NXPANEL_ROOT_SIGNING_KEY="$(cat "$ROOT_DIR/signing.key")" \
  go run ./cmd/nxpanel-module-catalog -input catalog/nginx-modules/modules.json \
  -output "$SIGNED_INDEX" -sequence 1 sign-index
go run ./cmd/nxpanel-module-catalog -input "$SIGNED_INDEX" check-index
```

后续签发时，用从 `main` 取得的上一版已签目录作为基线。`BASE_INDEX` 必须是同时含有 `modules.json` 和 `modules.sig.json` 的**目录**。工具会签出更大的序号，面板用序号拒绝被换回旧列表：

```bash
BASE_INDEX=/path/to/previous-signed-index
NXPANEL_ROOT_SIGNING_KEY="$(cat "$ROOT_DIR/signing.key")" \
  go run ./cmd/nxpanel-module-catalog -input catalog/nginx-modules/modules.json \
  -output "$SIGNED_INDEX" -base-index-dir "$BASE_INDEX" sign-index
go run ./cmd/nxpanel-module-catalog -input "$SIGNED_INDEX" -base-index-dir "$BASE_INDEX" check-index
```

通过后，把输出的 `modules.json` 和 `modules.sig.json` **一起**放到 NxPanel 主仓库的 `catalog/nginx-modules/`，走 PR 合入 `main`。改一个空格也会使原签名失效。根私钥留在离线机；正式构建只注入根**公钥**，例如 `NXPANEL_ROOT_PUBLIC_KEY=… make build`，Docker 用 `--build-arg NXPANEL_ROOT_PUBLIC_KEY=…`，GitHub Actions 用同名仓库变量。

## 6. 签名并发布模块版本

**建议走 GitHub Actions。** 以 GeoIP2 为例，等已签模块目录上线后，在模块仓库完成下面的设置：

1. 在 **Settings → Secrets and variables → Actions → Variables** 加入 `NXPANEL_ROOT_PUBLIC_KEY`（NxPanel 根公钥）和 `NXPANEL_LOCAL_BUILD_TOOLS_SHA`（含本教程工具的、已审核的 NxPanel 完整提交 SHA）。支持的基础镜像及摘要记录在模块仓库的 `build-inputs.json`。
2. 在 **Settings → Environments** 配置 `module-release-signing`，限制为默认分支并要求审批。在这个环境里添加 Secret `NXPANEL_MODULE_RELEASE_SIGNING_KEYS`，值是模块 `signing.key` 的整行；变量名虽然是复数，此处填一把私钥。
3. 在模块仓库的 **Actions → Verify and publish GeoIP2 local source → Run workflow** 选择默认分支，填一个未发布的正式版本号，例如 `v3.5.0`。验证任务用固定的 Docker 镜像测试编译、加载、功能和卸载；通过并审批后，发布任务才会拿私钥给同一份源码签名并创建 Release。签名任务不执行模块代码。

**手动签发只用于已验证的候选包。** 在可信签名环境中，准备 `main` 上已签的目录（这里用 `SIGNED_INDEX` 指向它）及实际验证过的 `$WORK/candidate`；`NXPANEL_ROOT_PUBLIC_KEY` 用正式根公钥。这个命令只签文件，不会替你跑 Docker 验证：

```bash
NXPANEL_MODULE_RELEASE_SIGNING_KEYS="$(cat "$KEY_DIR/geoip2/signing.key")" \
  go run ./cmd/nxpanel-module-catalog -index-dir "$SIGNED_INDEX" \
  -input "$WORK/candidate/candidate.json" -archive "$WORK/candidate/source.tar.gz" \
  -output "$WORK/release" sign-release
```

上传 `module-release.json`、`module-release.sig.json` 和 `geoip2-source-<sha256>.tar.gz` 这三个文件，不上传 `.so`、测试 MMDB 或中间候选文件。GitHub 正式 Release 必须使用清单上的 tag，tag 必须指向清单上的模块仓库提交；挪动 tag 会导致安装失败。

## 自己开发别的模块时

参考 GeoIP2 的仓库结构和验证脚本。源码包只放普通文件和目录，根目录放 `build.sh`。Agent 用 `/bin/sh` 运行它，传入 `NXMODULE_RUNTIME`、`NXMODULE_RUNTIME_VERSION` 和 `NXMODULE_CONFIGURE_SHA256`，脚本须在当前工作目录生成 `module.so`。所有编译输入随包提供，构建时不能联网、装系统依赖或读面板配置。**签名代表正式信任模块发布者的代码**：加载后 `.so` 会在 Nginx 进程里执行。

## 正式环境安装与卸载

进入 **Nginx 管理 → 模块管理 → 刷新在线目录**，选择正式 Release，预检通过后安装。直装时在宿主机上编译，缺依赖按模块仓库说明从可信系统源安装；Docker 版在面板容器内编译，依赖已随镜像安装。如果宿主机上其他服务用了镜像默认的编译 UID，触发进程上限，自建镜像时用 `MODULE_BUILD_UID` 指定未占用的 UID。使用 GeoIP2 的地域规则前，还需在 **GeoIP 设置**安装 MMDB。

卸载前先移除依赖该模块的配置和面板规则。离线也能卸载，Agent 用本地记录移除加载项，保留 MMDB 和系统运行库。更换 Nginx/OpenResty 版本或重建容器前先卸载模块，避免持久化配置引用旧 `.so`。如果页面提示「结果需人工检查」，先保留操作记录、备份和状态目录里的 `activation.json`，检查配置及 worker 状态再处理。
