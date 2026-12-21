# AI Usage Monitor

在一个自托管看板里查看多个 AI 订阅账号的限额用量、剩余额度、重置时间和最近上报。支持 Codex、Claude Code 和 Antigravity（客户端或 CLI）。Agent 在设备端采集已授权的账号，Hub 汇总读数，订阅登录凭据留在本机。监控不发模型生成请求。

**修改版说明。** AI Usage Monitor 基于 Atakan Atamert 的 aicm `v0.1.0-rc.11` 修改，使用 Go Hub、出站 WebSocket Agent、PostgreSQL 和 React 界面。

## 支持范围

| 对象 | 数据来源 | 看板可见数据 | 员工电脑离线时 |
| --- | --- | --- | --- |
| Codex 个人订阅 | 已授权设备上官方 `codex app-server` 的只读账号接口 | 当前登录的额度窗口、使用比例、重置时间。客户端返回时也展示 Codex credits 和累计 token | 保留最后观测。要刷新需要设备、Agent 和有效的 Codex 登录 |
| Claude Code 个人订阅 | 官方 CLI 将状态栏 JSON 传给本地 Agent 的采集命令；状态栏超过 30 分钟未更新时，已授权设备用本地登录凭据做一次只读用量查询 | 已上报的 5 小时、7 天窗口及重置时间 | 保留最后观测。新值来自员工正常使用时 CLI 发出的状态栏输入，或设备定期的只读用量查询 |
| Antigravity | CLI 状态栏、官方 CLI 的只读用量查询或运行中客户端的本地额度接口 | 每个有效额度桶的剩余百分比，以及厂商给出的重置时间 | 查询失败时保留最后观测，不延长其有效期 |
| OpenAI 与 Anthropic 业务 API | Hub 使用具备组织报表权限的管理凭据 | 可按指定 Key ID 查询模型和 token 用量。OpenAI 还支持 Key 到期和月预算剩余。留空则查询组织报表 | Hub 独立同步。普通项目推理 Key 单独提供时无法读取这些组织报表 |
| OpenRouter 业务 API | Hub 读取当前 Key 信息和有权限访问的账户报表 | Key 累计消耗、已配置的 Key 支出限额和可读取的账户钱包。钱包由同一账户下的 Key 共用 | Hub 独立同步。按模型的账户活动另需管理权限 |
| DeepSeek、Moonshot 等 | Hub 中对应的余额或用量适配器 | 显示接口实际返回的指标和币种。仅提供模型目录的供应商只能校验凭据 | 配置厂商报表凭据后由 Hub 独立同步 |

Codex 和 Claude Code 的身份由各自客户端绑定。一个 Hub 可管理多台设备、多个账号和多个业务 Key。Codex 切换登录后更新当前已授权账号，上一账号保留最后读数。Claude Code 从状态栏所属配置目录的账号资料确认身份并在采集时记录账号。默认采集只读取账号资料和状态栏输入，不访问 macOS 钥匙串或 Claude OAuth 凭据文件。员工上报安装或账号显式允许非常规接口时，Agent 会在状态栏读数超过 30 分钟未更新时读取本机 Claude Code 登录凭据，直接向 Anthropic 的只读用量接口查询一次；凭据只在内存中使用，不写入日志或队列，也不发往 Hub。共用目录中没有账号标记的旧对话记录不计入任何人的用量。窗口已重置且没有新样本时，界面显示当前额度未知，并保留最后一次观测时间。

**个人订阅赠送的 OpenAI API 额度归领取它的 API 组织。** 为应用新建项目 Key 可以隔离业务调用。获得对应组织的报表权限后，Hub 可按 Key ID 统计 token。赠额与有效期以该组织 Billing 页面为准。业务流量、凭据轮转及推理调用由业务系统管理。[OpenAI 订阅赠额说明](https://developers.openai.com/api/docs/guides/chatgpt-api-credits) · [OpenAI Usage API](https://developers.openai.com/api/reference/resources/organization/subresources/usage/methods/get_completions) · [Anthropic Usage and Cost API](https://platform.claude.com/docs/en/manage-claude/usage-cost-api)

## 内部用量历史

启用上报桥接后，受信任的服务可通过 `POST /internal/reporting/history` 按已登记的 `subject` 读取历史。显式绑定使用 `POST /internal/reporting/account-history`，须提交有效的查看者 API 令牌和有权访问的 `account_id`。两个接口均应仅在内网开放，只统计当前授权设备的有效读数。

请求用 `from` 和 `to` 指定最长 90 天的左闭右开时间范围（RFC 3339），按 `utc_offset_minutes` 对齐自然日。每个指标返回最近读数、有效天数、额度周期与剩余额度序列。5 小时窗口取每段最低余量，其余取最后一次观测。缺测不补零，重置时间不稳定的周期会标记为不确定。`summary: true` 省略序列。

## 本地启动 Hub

准备 Go 1.26、Node.js 22、pnpm 10.34.7 和 PostgreSQL 16 或 17。首次运行时复制 `.env.example` 为 `.env`，把 `AICM_DATABASE_URL` 填为你的连接串。如果复用已有 Hub 数据库，同时配置它原有的主密钥。新数据库可以使用示例中的本地密钥文件，Hub 会在第一次启动时生成密钥。

```sh
cp .env.example .env
# 编辑 .env 后，从项目根目录运行
set -a
. ./.env
set +a
(cd web && corepack pnpm install --frozen-lockfile && corepack pnpm build)
go run ./cmd/ai-usage-monitor serve
```

打开 `http://localhost:8080`，在 **Setup** 创建管理员。首次启动会执行数据库迁移。Hub 命令是 `aum`，Agent 命令是 `aum-agent`。已有数据库和配对可继续使用。

远程设备通过 `AICM_PUBLIC_URL` 指定的 HTTPS 地址配对和上报。地址、镜像和 Gateway 由部署方配置，数据库、主密钥及可选 SSO、集成凭据由环境变量或 Secret 提供。 [环境变量示例](.env.example) · [Kubernetes 部署](deploy/k8s/README.md)

## 一条命令安装 Agent

### 通过 Hub 安装并配对

管理员在 **Machines → Add a machine** 创建短期配对令牌，选择设备的系统并复制命令。执行后会从 Hub 下载对应架构的 Agent、校验 SHA-256、安装到当前用户目录并完成配对。命令包含配对令牌，应私下交给设备使用者并在有效期内使用。

首次配对后，员工按需要选择共享的账号，再按下面的说明配置采集与自启。

### 集成应用安装的 Agent 自动升级

通过集成应用安装、配对并启动后台服务的 Agent 可以检查已配对 Hub 的签名版本，保留设备配对、共享授权和待发送数据。首次连上 Hub 后检查一次，之后每 30–35 分钟检查一次。新版无法连回 Hub 时，后台服务会恢复上一版。

支持 macOS、Linux 和 Windows。`v0.1.2` 及更早版本需要重新执行一次安装命令，托管服务才会开始自动检查更新。独立运行 `aum-agent run` 的安装使用手动升级。 [升级与灰度](deploy/k8s/README.md#升级与灰度)

Hub 从 `AICM_AGENT_ASSETS_DIR` 读取发布包，通过 `AICM_AGENT_UPDATE_MACHINES` 选择参与更新的设备。官方 Agent 从配对的 Hub 获取清单和压缩包，并以 GitHub 不可变 Release 记录的 SHA-256 校验制品。自建部署也可选用自己的离线签名。

### 管理员发布 Agent 安装包

将六个架构包及 `SHA256SUMS` 配置到 `AICM_AGENT_ASSETS_DIR`，或随 Hub 镜像构建。Hub 启动时校验安装包，设备用短期配对令牌下载。 [安装包构建和分发](deploy/k8s/README.md)

### 维护者直接从 GitHub 安装

发布 Agent 安装包后，可使用 GitHub CLI（`gh`）下载并执行对应安装器。安装器会选择 ARM64 或 x86-64 安装包，校验 SHA-256 后安装。通过 `AICM_AGENT_RELEASE_REPO` 可指定自建发布仓库。

在 macOS 或 Linux 的终端运行以下命令。

```sh
installer=$(gh release download --repo B1F030/ai-usage-monitor --pattern install-agent.sh --output -) && [ -n "$installer" ] && sh -c "$installer" && export PATH="$HOME/.local/bin:$PATH"
```

在 Windows PowerShell 中运行以下命令。

```powershell
$installer = gh release download --repo B1F030/ai-usage-monitor --pattern install-agent.ps1 --output -; if ($LASTEXITCODE -ne 0 -or -not $installer) { throw 'Could not download the installer.' }; & ([ScriptBlock]::Create(($installer -join [Environment]::NewLine)))
```

macOS 与 Linux 的安装目录为 `~/.local/bin`，上面的命令会把它加入当前终端的 PATH。Windows 的安装目录为 `%LOCALAPPDATA%\AI Usage Monitor\bin`，安装器会更新用户 PATH。管理员也可以直接分发包含许可证的压缩包和校验清单。

已配对的独立安装会复用旧数据目录。托管设备继续使用现有的服务标识、配对协议、签名格式和 `ai-monitor-agent-*` 发布包名，原有 Hub 可以继续分发。卸载识别新旧安装路径。

重新运行命令可安装新版本。更新 Windows 上运行中的 Agent 前，先停止当前 Agent 进程。已安装后台服务的设备可在更新后运行 `aum-agent service install` 加载新版本。

GitHub Actions 验证由维护者手动触发。在启用不可变发布的仓库选择 `agent-vMAJOR.MINOR.PATCH` 标签并设置 `publish_release`，验证通过的安装包和升级清单会上传到 GitHub Release。

### 卸载

从 GitHub Release 取得安装脚本后，可以切换到卸载模式。脚本会校验归档并从临时目录运行卸载程序。它能处理旧版 `aicm-agent`、独立安装、员工配对安装和自动更新保留的版本，恢复接管的状态栏。工具订阅、登录凭据和 Hub 历史数据会保留。

```sh
installer=$(gh release download --repo B1F030/ai-usage-monitor --pattern install-agent.sh --output -) && [ -n "$installer" ] && sh -c "$installer" -- uninstall
```

```powershell
$installer = gh release download --repo B1F030/ai-usage-monitor --pattern install-agent.ps1 --output -; if ($LASTEXITCODE -ne 0 -or -not $installer) { throw 'Could not download the uninstaller.' }; & ([ScriptBlock]::Create(($installer -join [Environment]::NewLine))) -Uninstall
```

## 配对与授权

也可以在本地从源码构建 Agent。

```sh
mkdir -p bin
go build -o bin/aum-agent ./cmd/ai-usage-monitor-agent
export PATH="$PWD/bin:$PATH"
```

1. 管理员在 **Machines** 创建配对令牌。员工执行页面给出的命令后，设备固定 Hub 公钥并保存专属机器凭据。
2. 运行 `aum-agent accounts` 查看本机 Codex、Claude Code 的账号标识。对每个要共享的账号分别执行下面对应的命令。Antigravity 使用客户端当前登录邮箱，不需要单独安装命令行。
3. 为已安装的 Claude Code 接入状态栏；使用 Antigravity CLI 时也为其接入状态栏。然后运行 `aum-agent service install`。macOS 使用用户级 launchd，Linux 需要 systemd 用户会话，Windows 使用当前用户的登录计划任务。服务在用户登录时自动启动，关闭终端后继续上报。Hub 暂时不可达时，Agent 将已采集数据放入本机队列，重连后按顺序补传。
4. 管理员在 **Accounts** 确认账号，然后在 **Quotas** 查看。撤回授权用 `aum-agent unshare PROVIDER ACCOUNT_ID`。重连时再次核对授权，历史观测仍可审计。

Agent 启动后立即尝试采集和上报，随后对齐到每小时的 `:00`、`:05`、`:10` 等时间点。例如 `13:11` 启动，之后在 `13:15`、`13:20` 处理下一轮。Codex 和 Cursor CLI 在这些时间点做只读额度查询，失败时延后重试。只安装了 ChatGPT 桌面应用时，Agent 使用应用内置的 `codex` 二进制读取额度，不需要另装命令行，后台服务的精简 PATH 也不影响查找。Claude Code 在已授权设备上每 15 分钟最多查询一次用量，且状态栏读数不足 30 分钟时让位于状态栏。Antigravity 每 15 分钟尝试查询额度，同一账号近 30 分钟有状态栏读数时跳过主动查询。Cursor App 只上报客户端新写入的用量数据。上报桥接的设备连接状态、设备最近活跃时间、账号最近上报时间和各额度实际采集时间相互独立。

```sh
aum-agent share codex ACCOUNT_ID
aum-agent share claude ACCOUNT_UUID
aum-agent share antigravity employee@example.org
aum-agent statusline install
aum-agent antigravity-statusline install
aum-agent service install
```

Claude Code 的安装命令为每个配置目录分别备份状态栏设置。一个会话首次采集后会绑定当时的账号，后续发现登录身份改变就跳过该会话。如果多人或多个账号同时开着 Claude Code，给每个账号使用独立配置目录，让首次采集也能明确归属。采集命令仅处理本次启动时传入的额度字段，不执行原配置中的自定义脚本。运行 `aum-agent statusline uninstall` 可以恢复。Codex 支持 `CODEX_HOME`，Claude Code 支持 `CLAUDE_CONFIG_DIR`，Agent 状态目录可通过 `AICM_AGENT_DATA` 指定。[Claude Code 状态栏](https://code.claude.com/docs/en/statusline) · [Codex App Server](https://developers.openai.com/codex/app-server/)

使用 [Antigravity CLI](https://antigravity.google/docs/cli/commands/usage/) 1.5.22 或更高版本时，Agent 可在后台运行 `agy usage --json`。查询前后用 `agy login --status` 核对 Google 登录邮箱，仅接受身份一致且已授权的结果。无法使用 CLI 时尝试本机运行中的桌面客户端。主动查询失败后延长重试间隔，最长一小时。CLI 和桌面端均使用 `api` 来源，在线期间可通过设备最近一次探测的时间和结果区分。设备诊断只包含时间和预定义状态码。

同时使用 Antigravity CLI 时，安装命令接入官方状态栏并保留内置显示。已自定义状态栏的用户可按需将下面的 `statusLine` 合并到 `~/.gemini/antigravity-cli/settings.json`。将示例的可执行文件路径替换为本机 Agent 的绝对路径。额度桶缺失、禁用或者字段超出有效范围时跳过该条观测。只使用客户端、不安装 CLI 时不需要这一步。[Antigravity CLI 状态栏](https://antigravity.google/docs/cli/statusline/)

```json
{
  "statusLine": {
    "type": "command",
    "command": "/opt/ai-usage-monitor/bin/aum-agent antigravity-statusline",
    "stack_with_default": true
  }
}
```

停止用户级自启用 `aum-agent service uninstall`。此命令保留既有设备配对、逐账号同意和离线队列。单次前台排查用 `aum-agent run`。同一个 Agent 数据目录只允许一个运行进程。状态栏安装与后台服务使用同一用户和数据目录。

采集排障先运行 `aum-agent doctor`。它列出本机同意记录、Claude Code 配置目录、登录凭据来自钥匙串还是凭据文件及其过期时间、最近一次状态栏采集和轮询尝试，不打印任何凭据。加 `--probe` 会额外发出一次只读用量请求，并显示 Anthropic 返回的 HTTP 状态和额度窗口数量。

### Cursor 个人订阅与团队席位

在已登录 Cursor 的 macOS 或 Linux 设备上执行门户生成的 Cursor 上报命令。Agent 先完成配对，再查找现有的 CodexBar CLI。找不到可运行的 CLI 时，安装命令会从 GitHub Releases 下载固定版本并校验 SHA-256。实际读到 Cursor 额度后，Agent 记下通过检查的 CLI 路径并启动后台服务。终端会分别提示后台启动和 Hub 接收首条上报的状态。

如果 macOS 要求 `Cursor Safe Storage` 授权，按终端显示的路径，在钥匙串访问中授权该 CLI，再按回车重试。退出终端后，使用终端给出的 `cursor-setup` 命令继续已有配对。下载失败时，可以先手动安装 CodexBar CLI，再执行同一条续跑命令。

如果 CodexBar App 已经能读取 Cursor 额度，可以在检查失败时输入 `app`，选择用 App 的 `usage_updated` 回调上报。开启后在菜单栏刷新 Cursor，保持 CodexBar App 运行。回调只接收 Cursor 账号和前两个额度窗口。若 CodexBar 启用了 Hide personal info，回调省略邮箱，这时 Agent 无法确认账号归属。之后可以给续跑命令加 `--cli`，在 CLI 通过检查后切回直接采集。卸载 Agent 会移除它添加的回调，以及它安装在上报目录内的 CLI。 [CodexBar 回调文档](https://github.com/steipete/CodexBar/blob/v0.85.0/docs/configuration.md#external-event-hooks)

独立部署时，可用下面的命令验证已安装的 CodexBar 能读取用量，并在配对后授权指定订阅邮箱。

```sh
codexbar usage --provider cursor --source auto --format json
aum-agent share cursor subscriber@example.org
aum-agent cursor-setup
```

CLI 模式在 Agent 启动后读取一次，随后在每 5 分钟的时间点读取 Cursor 用量快照。App 模式在同一时间点读取 CodexBar 回调留下的新读数。上报当前登录会话的订阅邮箱、提供方返回的额度百分比和重置时间。同一邮箱无法区分不同团队工作区。额度周期来自提供方记录。订阅价格、续费日期和下次扣费时间仍以账单页为准。CodexBar CLI 只读查询用量，Hub 不接收 Cursor 登录凭据。[CodexBar CLI 安装](https://github.com/steipete/CodexBar/blob/main/docs/cli.md#install) · [Cursor 额度来源](https://github.com/steipete/CodexBar/blob/main/docs/cursor.md)

## 添加多个业务 Key

在 **Accounts → Add account** 中选择厂商，为每个要观察的 Key 建一条含义清楚的记录。OpenAI 和 Anthropic 选择 Admin key，把报表凭据填到专用秘密输入框，另在 **Business API key ID** 填入要统计的公开标识。Key ID 与 Key 密文是两个不同字段。当厂商返回其他 Key 或没有标识的用量时，该次同步报错。组织级费用仅在组织级记录上展示，不能当成某个项目 Key 的余额。组织记录和同一组织的逐 Key 记录覆盖的数据可能重叠，应按查询口径查看。

当一个 Pro 或 Team 对应一个 OpenAI API 组织和一个业务 Key 时，在 Hub 给它建一条账号记录。每条记录使用所属组织的 Admin Key 读取报表，用业务 Key ID 过滤用量，另用 Project ID 查询 Key 到期。Hub 每 5 分钟调度到期记录，OpenAI 成功同步的账号常规间隔约 1 小时。不同组织各自授权，员工设备在线状态不影响同步。

在 OpenAI 的 Key 记录中填写 **Project ID**。Hub 用 Admin API 的只读 Key 元数据查询显示确切的到期时间、厂商确认无到期日或未知。现有逐 Key 记录可在 **OpenAI key monitoring** 补填。更换监控对象请新建一条账号记录，以保留原 Key 的历史归属。[官方 Key 元数据](https://developers.openai.com/api/reference/resources/admin/subresources/organization/subresources/projects/subresources/api_keys/methods/retrieve)

可选填写 **Monthly key budget (USD)**。Hub 以当前 UTC 月的逐 Key Costs 报表减预算，显示已发生费用和剩余预算，次月重新统计。它是监控配置中的预算，OpenAI 报表可能延迟。组织充值或赠额钱包可在该组织的 OpenAI 账号详情 **Organization credit snapshot** 中登记官方账单页的余额及下一笔额度到期时间，每次记录保留观测时间。到期后页面依然保留上次观测供查阅。若想查询钱包当前金额，请以组织账单页为准。[官方 Costs 报表](https://developers.openai.com/api/reference/resources/admin/subresources/organization/subresources/usage/methods/costs)


OpenRouter 的 **This key · total spend** 来自当前 Key 的 `GET /api/v1/key`。**Account wallet remaining** 和 **Key spend limit** 分别表示账户共享钱包与这把 Key 自身的限额。[OpenRouter Key 与余额字段](https://openrouter.ai/docs/api/reference/limits)

## 零模型请求的验证边界

- Hub 对原生厂商适配器使用方法、主机、路径白名单，连接前拒绝未列入的路由，拒绝重定向。模型生成、补全、嵌入、token 计数及通过报错探测余额的请求均不在白名单内。
- Codex 使用初始化和账号只读 RPC。Claude Code 与 Antigravity 的状态栏命令只读标准输入，Claude Code 的用量查询只读取本机登录凭据并向 Anthropic 发出只读请求。Antigravity 客户端读数只发往本机回环地址，客户端的 CSRF 令牌不离开本机。传往 Hub 的内容包括授权账号信息、用量观测和设备状态。Agent 不上传订阅 OAuth、会话 cookie、对话正文、工作目录或业务 API Key。
- 测试使用模拟官方客户端、报表响应和本机 PostgreSQL。覆盖真实的设备配对、WebSocket 补传、撤权后过滤、跨设备隔离、按 Key 归属、未知值和真实零值、模型路由阻断。线上厂商界面与 API 契约可能变化；没有员工实号数据时，以这些可复现测试作为版本验收依据。

## 二次开发

Go 1.26、Node 22、pnpm 10.34.7、PostgreSQL 16 或 17。编译 Hub 前生成 Web 资源，Agent 可单独编译。

```sh
(cd web && corepack pnpm install --frozen-lockfile && corepack pnpm lint && corepack pnpm build)
mkdir -p bin
go build -o bin/aum ./cmd/ai-usage-monitor
go build -o bin/aum-agent ./cmd/ai-usage-monitor-agent
go vet ./...
go test -race ./...
```

运行数据库集成测试时，用 `AICM_TEST_DATABASE_URL` 指向可创建临时测试数据库的本地 PostgreSQL 实例。主要入口是 `cmd/ai-usage-monitor`、`cmd/ai-usage-monitor-agent`、`internal/harness`、`internal/agenthub` 和 `internal/provider`。新增厂商报表时同时更新出站白名单和模拟测试。


## 采集设计参考

参考 CodexBar 的按账号展示用量窗口与重置时间，以及 ccusage 的本地优先采集。这里沿用 aicm 的设备配对和有确认的离线队列。Claude Code 由官方状态栏把额度数据交给 Agent；Antigravity 优先使用近期状态栏读数，按需通过 CLI 或桌面端查询额度，本机采集文件按账号只保留最新观测，Agent 扫描后继续通过持久队列上报。Codex 额度通过当前客户端的只读账号接口获取。[CodexBar](https://github.com/steipete/CodexBar) · [ccusage](https://github.com/ccusage/ccusage)

## 上游来源与许可证

上游 Go 模块为 `github.com/atakanatamert/aicm@v0.1.0-rc.11`，Go 校验值为 `h1:bU1Ilp++isDmZQXeOVl6AuKty1QPfwTj8IY3dviXnk0=`。 [模块归档](https://pkg.go.dev/github.com/atakanatamert/aicm@v0.1.0-rc.11) · [Go 校验记录](https://sum.golang.org/lookup/github.com/atakanatamert/aicm@v0.1.0-rc.11)

本仓库沿用上游 Sustainable Use License 1.0，保留原作者版权、第三方声明及商标说明。分发范围遵循许可证的免费、非商业条款。 [许可证](LICENSE) · [第三方声明](THIRD_PARTY_NOTICES.md) · [商标说明](TRADEMARKS.md)

<details>
<summary>完整厂商目录（由 Hub 自动生成）</summary>

<!-- providers:start -->

| Provider | Usage | Money out | Quota meters | Captured by | Links |
| --- | --- | --- | --- | --- | --- |
| OpenRouter | API | Manual | Account wallet remaining, This key · total spend, Key spend limit | API key | [Top up](https://openrouter.ai/settings/credits) · [Usage](https://openrouter.ai/activity) · [Docs](https://openrouter.ai/docs/api/api-reference/credits/get-remaining-credits) |
| Anthropic API | API | Manual | – | Admin key | [Billing](https://platform.claude.com/settings/billing) · [Usage](https://platform.claude.com/usage) · [Docs](https://platform.claude.com/docs/en/build-with-claude/usage-cost-api) |
| OpenAI API | API | Manual | Project API key expiry, Monthly key budget remaining (monitor) | Admin key | [Billing](https://platform.openai.com/settings/organization/billing/overview) · [Usage](https://platform.openai.com/usage) · [Docs](https://platform.openai.com/docs/api-reference/usage) |
| xAI API | API | API | Prepaid credits | Admin key | [Billing](https://console.x.ai) · [Docs](https://docs.x.ai/developers/rest-api-reference/management/billing) |
| DeepSeek | – | Manual | Topped-up balance (CNY), Granted balance (CNY), Topped-up balance (USD), Granted balance (USD) | API key | [Top up](https://platform.deepseek.com/top_up) · [Usage](https://platform.deepseek.com/usage) · [Docs](https://api-docs.deepseek.com/api/get-user-balance) |
| Moonshot (Kimi) | – | Manual | Cash balance (USD), Voucher balance (USD), Cash balance (CNY), Voucher balance (CNY) | API key | [Top up](https://platform.moonshot.ai/console/pay) · [Docs](https://platform.kimi.ai/docs/api/balance) |
| Z.ai GLM Coding Plan (unofficial endpoint) | – | Manual | Prompt window (5 h), Monthly tool calls, Credits | API key | [Billing](https://z.ai/manage-apikey/billing) · [Manage](https://z.ai/subscribe) |
| Z.ai API (pay-as-you-go) (unofficial endpoint) | – | Manual | API balance (USD), API balance (CNY) | API key | [Billing](https://z.ai/manage-apikey/billing) · [Top up](https://z.ai/manage-apikey/billing) |
| Google AI Studio (Gemini API) | – | Manual | Prepaid credits, Spend this month | API key | [Billing](https://aistudio.google.com/billing) · [Top up](https://aistudio.google.com/billing) · [Usage](https://aistudio.google.com/usage) · [Docs](https://ai.google.dev/gemini-api/docs/billing) |
| TypeSafe (Jev) | – | Manual | Prepaid balance | API key | [Billing](https://console.typesafe.ai/) · [Top up](https://console.typesafe.ai/) · [Docs](https://docs.typesafe.ai/) |
| GitHub Copilot | – | Manual | AI credits | API key | [Billing](https://github.com/settings/billing) · [Usage](https://github.com/settings/billing/usage) · [Manage](https://github.com/settings/copilot) · [Docs](https://docs.github.com/en/rest/billing/usage) |
| Google Antigravity | Agent | Manual | – | Agent | [Docs](https://antigravity.google/docs/cli/statusline/) |
| Claude (Pro / Max) | Agent | Manual | 5-hour limit, Weekly limit, Weekly limit (Opus), Weekly limit (Sonnet) | Agent | [Billing](https://claude.ai/settings/billing) · [Usage](https://claude.ai/settings/usage) · [Manage](https://claude.ai/settings/billing) |
| ChatGPT (Plus / Pro, Codex) | Agent | Manual | 5-hour limit, Weekly limit, Codex credits | Agent | [Billing](https://chatgpt.com/#settings/Account) · [Usage](https://chatgpt.com/codex/settings/usage) · [Manage](https://chatgpt.com/#settings/Account) |
| Google AI Pro / Ultra | – | Manual | – | Manual | [Billing](https://one.google.com/settings) · [Manage](https://one.google.com/settings) |
| SuperGrok | – | Manual | – | Manual | [Billing](https://grok.com/plans) · [Manage](https://grok.com/plans) |
| Cursor | Agent | Manual | – | Agent | [Billing](https://cursor.com/dashboard) · [Usage](https://cursor.com/dashboard) · [Manage](https://cursor.com/dashboard) |
| Mistral | – | Manual | Balance | Manual | [Billing](https://admin.mistral.ai/organization/billing) · [Top up](https://admin.mistral.ai/organization/billing) · [Usage](https://console.mistral.ai/usage) |
| Together AI | – | Manual | Balance | Manual | [Billing](https://api.together.ai/settings/organization/~current/billing) · [Top up](https://api.together.ai/settings/organization/~current/billing) |
| Perplexity (API and Pro) | – | Manual | API balance | Manual | [Billing](https://console.perplexity.ai/project/billing) · [Top up](https://console.perplexity.ai/project/billing) · [Usage](https://console.perplexity.ai/project/billing) · [Manage](https://www.perplexity.ai/settings/account) |
| Cohere | – | Manual | – | Manual | [Billing](https://dashboard.cohere.com/billing) · [Top up](https://dashboard.cohere.com/billing) · [Usage](https://dashboard.cohere.com/billing) |
| Groq | – | Manual | Balance | Manual | [Billing](https://console.groq.com/settings/billing) · [Top up](https://console.groq.com/settings/billing) · [Usage](https://console.groq.com/settings/billing) |
| Fireworks AI | – | Manual | Balance | Manual | [Billing](https://app.fireworks.ai/account/billing) · [Top up](https://app.fireworks.ai/account/billing) · [Usage](https://app.fireworks.ai/account/billing) |
<!-- providers:end -->

</details>
