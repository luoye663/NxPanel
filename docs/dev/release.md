# 构建与 Release 流程

正式版与预览版统一使用 GitHub Actions 的 **build-first、tag-last** 流程发布：

- 发布必须绑定 `main` 分支上已通过 `CI` push 工作流的精确提交。
- 宿主机发行包、在线更新签名资产及已启用的多架构容器镜像全部构建成功后，工作流才会公开 GitHub Release 并创建版本 tag。

完整工作流定义见 [.github/workflows/release.yml](../../.github/workflows/release.yml)。

## 编译期注入配置

NxPanel 通过 Go `-ldflags -X` 和 Docker `--build-arg` 将以下两个公开配置注入发行二进制与镜像（定义见 [Makefile](../../Makefile)）：

| 变量名 | 注入目标 | 说明 |
|---|---|---|
| `NXPANEL_ROOT_PUBLIC_KEY` | `internal/trust.RootPublicKey`（`api`、`agent`、`updater`） | 离线根公钥完整一行（`key-id:BASE64`，来自 `keys/root/trust.pub`），用于验签在线更新与模块目录授权清单。**只能编译期写死，不可在运行期覆盖。** |
| `NXPANEL_MODULE_STORE_URL` | `internal/nginxmodule.StoreURL`（`agent`） | 模块构建服务 HTTPS 根地址（如 `https://modules.example.com`，不带 `/v1/`）。留空时不会回退到 GitHub；用户可在 Agent 运行期通过同名环境变量覆盖。 |

密钥体系生成与离线签发 `trust.json` 请参阅[生成生产环境密钥与签发授权清单](../nginx-model/nginx-modules.md#生成生产环境密钥与签发授权清单)。

## 通过 GitHub Actions 发布

### 1. 配置仓库变量与机密

- **Repository Variables**（**Settings → Secrets and variables → Actions → Variables**，均为公开配置）：
  - `NXPANEL_ROOT_PUBLIC_KEY`（**必填**，未配置时工作流会直接中止）
  - `NXPANEL_MODULE_STORE_URL`（可选，默认模块构建服务 HTTPS 根地址）
  - `ENABLE_GHCR_PUSH`（设为 `true` 时构建并推送多架构镜像至 GHCR）
  - `ENABLE_DOCKERHUB_PUSH`（设为 `true` 时构建并推送多架构镜像至 Docker Hub，需同时配置 `DOCKERHUB_USERNAME` 与 `DOCKERHUB_TOKEN` Secrets）
- **受保护环境 Secrets**（`release-signing` 环境，建议限制仅允许 `main` 并开启人工审批）：
  - `NXPANEL_UPDATE_SIGNING_KEYS`（必填，用于签发在线更新清单的 `update` 角色私钥，**切勿填写根私钥**）

### 2. 发起发布

1. 确认目标提交已合入 `main`，且该提交的 `CI` push workflow 已全部通过。
2. 打开仓库 **Actions → Release → Run workflow**，分支选择 `main`。
3. 输入版本号并运行：
   - **正式版**：`vX.Y.Z`（发布到稳定版通道，容器镜像同时更新 `*-latest` 标签）
   - **预览版**：`vX.Y.Z-beta.N` 或 `vX.Y.Z-rc.N`（仅发布到预览版通道，容器镜像使用 `*-preview` 标签，不覆盖稳定镜像标签）
4. 当 **Sign update assets** 等待环境审批时，核对版本号与提交哈希后再批准。

### 3. 发布产物

工作流完成后会在 GitHub Release 中自动附带以下 5 项资产：

| 资产文件 | 用途 |
|---|---|
| `nxpanel-linux-amd64.tar.gz` | 宿主机完整安装包（首次安装或覆盖安装） |
| `nxpanel-update.json`、`nxpanel-update.sig` | 面板在线更新清单及签名 |
| `nxpanel-update-linux-amd64.tar.gz`、`nxpanel-update-linux-arm64.tar.gz` | 双架构在线更新包 |

### 失败处理与版本原则

- 若构建、网络、镜像仓库或资产上传因偶发原因失败，请在原 workflow run 页面点击 **Re-run failed jobs**。
- 切勿删除或移动已发布的版本 tag；已公开版本需要修复时，请直接发布新的 patch 版本。
- 启用 GHCR 或 Docker Hub 推送时，镜像可能在 GitHub Release 最终公开前短暂可见。

## 本地打包与构建镜像

本地打包前请先导出根公钥和模块服务地址（未导出时 `Makefile` 不会报错，但产物将不含内置根公钥与默认模块服务地址）：

```bash
export NXPANEL_ROOT_PUBLIC_KEY="$(cat ./keys/root/trust.pub)"
export NXPANEL_MODULE_STORE_URL="https://modules.example.com"

# 生成宿主机发布包（产物位于 release/nxpanel-linux-amd64.tar.gz）
make release VERSION=v1.0.0

# 本地构建 nginx / openresty 两个变体镜像（自动通过 --build-arg 传入上述变量）
make docker-build VERSION=v1.0.0
```
