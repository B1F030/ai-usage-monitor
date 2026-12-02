# Kubernetes 部署

基础资源包含单副本 Hub、ClusterIP Service 和非敏感 ConfigMap。示例 overlay 通过 Gateway API 提供 HTTPS 入口。每套部署可以维护自己的 overlay，并通过 Secret 提供凭据。

## 构建 Hub 镜像

如需由 Hub 分发 Agent，将同一版本的六个 `ai-monitor-agent-*` 压缩包和 `SHA256SUMS` 放进仓库根目录下的 `deploy/agent-release/`。可以用以下命令从源码生成。

```sh
sh scripts/build-agent.sh
sh scripts/package-agent.sh
(cd dist/agent-release && shasum -a 256 -c SHA256SUMS)
cp dist/agent-release/SHA256SUMS dist/agent-release/ai-monitor-agent-* deploy/agent-release/
```

将 `HUB_IMAGE` 设为集群能够拉取的镜像地址及固定标签。

```sh
docker build -t "$HUB_IMAGE" .
docker push "$HUB_IMAGE"
```

镜像内的安装包目录为 `/opt/ai-monitor/agent-release`。在部署配置中设置 `AICM_AGENT_ASSETS_DIR` 后，Hub 会校验压缩包，并向持有有效短期配对令牌的设备提供下载。也可以单独部署 Hub，再在设备上从源码构建 Agent。

### 升级与灰度

从官方 GitHub 不可变 Release 下载该版本的 `agent-update.json`、`SHA256SUMS` 和六个压缩包，放入 `deploy/agent-release/` 再构建 Hub。需要从集群外访问的设备时，将 `/api/agent/update` 路由到 Hub。官方 Agent 只在发现新版本时访问 `api.github.com` 核对 Release 的不可变状态和压缩包哈希，设备凭据只发往配对的 Hub。

自建部署也可使用离线签名。下面的步骤用于这种发布方式。

签名在受控发布环境中执行。将 Ed25519 PKCS#8 PEM 私钥路径放入 `AICM_AGENT_SIGNING_KEY_FILE`。每次发布使用递增的 `AICM_AGENT_RELEASE_SEQUENCE` 和未来的 RFC3339 过期时间 `AICM_AGENT_UPDATE_EXPIRES_AT`。

```sh
export AICM_AGENT_BUILD_VERSION="$(git rev-parse --short=12 HEAD)"
export AICM_AGENT_UPDATE_PUBLIC_KEY="$(go run ./cmd/ai-usage-monitor-release -key-file "$AICM_AGENT_SIGNING_KEY_FILE" -public-key)"
sh scripts/build-agent.sh
sh scripts/package-agent.sh
go run ./cmd/ai-usage-monitor-release -key-file "$AICM_AGENT_SIGNING_KEY_FILE" \
  -version "$AICM_AGENT_BUILD_VERSION" -sequence "$AICM_AGENT_RELEASE_SEQUENCE" \
  -expires-at "$AICM_AGENT_UPDATE_EXPIRES_AT"
cp dist/agent-release/agent-update.json dist/agent-release/SHA256SUMS \
  dist/agent-release/ai-monitor-agent-* deploy/agent-release/
```

签名清单、六个压缩包和 `SHA256SUMS` 必须来自同一次打包。构建只嵌入签名公钥，私钥留在发布环境。先给试用设备安装包含公钥的版本，再发布相同公钥签名、序号更高的版本。

Hub 默认关闭自动升级。`AICM_AGENT_UPDATE_MACHINES` 可以设为逗号分隔的设备 ID 或 `all`。Hub 核验设备凭据，Agent 按构建时选定的来源校验包。启动失败会恢复上一版。已成功升级的设备若需要回退到旧源码，需用更高版本重新发布。

## 配置连接与入口

1. 准备 PostgreSQL 数据库，再用部署方的 Secret 管理方式在目标命名空间创建 `ai-usage-monitor-secrets`。同一数据库需要一直使用同一主密钥，备份数据库时同时保管密钥。

   | 键 | 用途 |
   | --- | --- |
   | `AICM_DATABASE_URL` | Hub 数据库连接串 |
   | `AICM_MASTER_KEY` | Base64 编码的 32 字节主密钥 |
   | `AICM_OIDC_CLIENT_SECRET` | 可选的 OIDC 客户端密钥 |
   | `AICM_PLATFORM_TOKEN` | 可选的受信任集成服务凭据 |

2. 复制示例 overlay。在 `kustomization.yaml` 指定命名空间、镜像和标签。在 `httproute.yaml` 填写你的 Gateway、HTTPS listener 和域名。在 `hub.env` 将 `AICM_PUBLIC_URL` 设置为相同域名的 HTTPS 地址，按需配置安装包目录、灰度名单、OIDC issuer 和 client ID。真实部署配置可保存在单独的 GitOps 仓库中。

   ```sh
   cp -R deploy/k8s/overlays/example deploy/k8s/overlays/local
   kubectl kustomize deploy/k8s/overlays/local
   ```

3. 确认 DNS、证书和 Gateway 对目标命名空间的访问许可后，应用已配置的 overlay。

   ```sh
   kubectl apply -k deploy/k8s/overlays/local
   kubectl -n "$HUB_NAMESPACE" rollout status deployment/ai-usage-monitor-hub
   ```

   将 `HUB_NAMESPACE` 设为 overlay 中的命名空间。Hub 启动时会执行待迁移的数据库版本。设备端连接 `AICM_PUBLIC_URL` 的 `/api/agent/connect`。使用集成服务时，将 `/internal/reporting/` 接口的网络访问限于受信任的调用方。
