# YumiBot 目标架构与边界宪章（第一性原理重写版）

> 状态：定稿设计文档（**第一性原理干净重建，不迁就、不复用 v2 旧实现**，仅保留公网 `Caddy + frps` 部署入口）
> 配套文档：组件包结构、冻结接口契约、5 条真实业务流与并行开发清单见 [`docs/implementation-plan.md`](./implementation-plan.md)。

---

## 1. 产品定位与核心体验

**私人版 AI 云电脑工作台**：站长自持多套顶级模型订阅与 API 账号池，向身边非技术朋友提供开箱即用的专属云电脑（打开固定 HTTPS 网址即可做 PPT、改表格、剪视频、上网调研、写网页），同时保证**朋友与 Agent 绝对碰不到宿主机、WSL2 / Windows 盘，也永远拿不到任何真实凭证**。

- **每人一台专属云电脑**：独立持久化 Docker 容器（XFCE + Chrome + `/workspace` + `/home/ubuntu` + 可配置技能挂载点），两级休眠（`pause` 毫秒唤醒 / `stop` 释内存保整盘），支持 noVNC 实时观看与一键接管登录/验证码，用户间完全隔离。
- **默认 `Auto`（零技术心智负担）**：朋友只管提需求拿成品文件，不关心模型、账号、轮换、子 Agent 或命令细节。
- **3 个管理员总开关（后端统一强过滤）**：
  - `allow_model_selection`：关闭时强制 `Auto`；开启时仅暴露管理员勾选允许的模型/档位。
  - `show_execution_details`：关闭时仅展示主任务状态、简洁进度、最终答复与用户文件；开启时展示执行过程。
  - `allow_multi_agent`：关闭时单主 Agent 执行；开启时主 Agent 可通过唯一的 `delegate_task` 工具在同一台云电脑内派活并汇总。
- **极简多会话体验**：单用户可并行多个会话；同一会话随时可切模型/引擎（权威历史存数据库，跨引擎生成增量交接包，共享 `/workspace`）；断网/刷新完整恢复。
- **自有账号池统一供能（订阅优先，API 兜底）**：同时支持 **Claude Code、Codex、Grok、Antigravity（Gemini）** 的订阅与 API；所有模型调用收口在独立账号池网关，优先消耗健康的订阅池，429/窗口耗尽自动冷却换号，订阅全满时无缝切 API 兜底，并按人设防烧钱上限。

### 明确不做（保持极致克制）

- **不做**跨会话的桌面/浏览器排队锁（与本地开多个窗口并行干活一致）。
- **不做**编排层的子 Agent 并发数或嵌套深度硬限制（防失控统一收口到网关额度上限与异常频率熔断）。
- **不做**商业 SaaS 重型计费/定价引擎/发票系统与重型 Task DAG 监控台。
- **不修补、不兼容 v2 旧代码**：旧宿主机 CLI 黑名单、宿主 `host_login` 软链接、臃肿的 `guest-agent` CDP/X11 模拟层、宿主工具 MCP 桥接全部整体废弃，按第一性原理全新重写。

---

## 2. 架构洁癖宪章（零 Hack、零冗余，CI 硬卡）

所有设计与代码必须遵守以下 5 条红线——既写给人看，也通过 CI 自动化门禁防回归：

1. **只用物理边界，绝不用黑名单假装隔离**
   - 隔离靠 Docker 容器、每用户独立网络、无 `sudo`、零凭证、随机 VNC 密码与 Go 标准库 `os.OpenRoot`。
   - 严禁靠 CLI `--disallowed-tools` 黑名单、环境变量拼接、宿主软链接或字符串 `HasPrefix` 路径拦截来“假装安全”。
2. **三块正交职责，单向依赖，零交叉**
   - **`Control Plane`（控制面 `sandboxd`）**：只管人、会话/`Turn` 权威历史、策略投影、`delegate_task` 鉴权与云电脑生命周期。**绝不触碰真实模型凭证或 OAuth 刷新。**
   - **`Account Gateway`（账号池网关 `gatewayd`）**：唯一持证层，只管订阅 OAuth 池 / API Key 池、选号冷却、429 换号、单号串行续期、票据校验与防烧钱限额。**绝不耦合会话、桌面或 UI 逻辑。**
   - **`User Sandbox`（云电脑容器）**：只管朋友的桌面、Chrome、可配置技能目录、原生 Agent CLI 与一个极薄的受认证进程托管器（`turn-runner`）。**零真实凭证、无免密 `sudo`、无跨用户/宿主机访问。**
3. **单一事实源与单一出入口（禁止散落补丁）**
   - 真实凭证只存在于网关进程与网关私有库 `gateway.db`，控制面与容器均不可读。
   - 宿主机访问工作区文件（下载/上传/列目录/建目录）全部经过**唯一**的 `internal/fsroot`（基于 `os.OpenRoot`）。
   - `show_execution_details` 裁剪全部经过**唯一**的 `internal/policy.Project(...)`，统一包圆 REST、WebSocket、历史、重连与报错。
   - 容器原生 Agent 自己用 bash/文件/浏览器干活，**不再写庞大的“假云电脑 MCP”**；控制面仅在 `allow_multi_agent=true` 时暴露唯一的 `delegate_task` 工具。
4. **诚实面对协议差异，不做脆弱的伪统一**
   - 标准 HTTP 协议引擎（Claude Code / Codex / Grok / Gemini API）走同一条极简主路径：`User Sandbox` 内原生 CLI 直跑 → 独立网关。
   - 闭源私有协议引擎（**Antigravity / `agy` 订阅**，走 ACP 且内置登录态）绝不硬塞宿主机或朋友容器；作为独立可插拔的 **`ACP Worker` 容器池** 接入控制面同一个 `Engine` 接口，绝不污染主路径。
5. **从零构建干净内核，不留双套历史包袱**
   - 不在代码库里同时维护 v2 和 v3 两套逻辑；旧实现整体替换，确保每个包短小、正交、一眼看穿。
6. **前端组件一律取自官方 `shadcn/ui`，绝不手搓基础 UI（CI 硬卡）**
   - 所有基础交互控件（`Button / Card / Dialog / Sheet / Select / Switch / Tabs / Input / Label / Collapsible / Badge / Separator / ScrollArea / Tooltip / Sonner`）统一通过官方 `https://github.com/shadcn-ui/ui`（`web/components.json`）拉入 `web/src/components/ui/`，严禁业务层手写原生 `<select>`、自造弹窗遮罩或大段手写 CSS。
   - Agent 过程渲染复用 `shadcn/ui` `Trace` / `AI Elements` 范式与 `Streamdown`；设置页采用 T3 Code 风格「左分组导航 + 右 `SettingRow`（左人话说明、右单控件）+ 渐进披露（高级项折叠）」。
   - 单向依赖与体量门禁：`web/src/components/ui/` 禁止反向依赖业务或 `api/`；单业务组件严禁演变成大泥球文件。

---

## 3. 物理与逻辑拓扑

公网入口复用现有上海轻量云（`Caddy` 终结 HTTPS + `frps` 反向隧道），转发层不变。

```mermaid
flowchart LR
    U["朋友浏览器<br/>(HTTPS / WS / noVNC)"] --> EDGE["上海轻量云<br/>Caddy + frps"]
    EDGE -- "frpc 加密隧道" --> CP["1. Control Plane (sandboxd)<br/>认证 / 会话历史 / Policy 投影 / 容器生命周期<br/>独占 yumibot.db，零真实凭证"]

    CP -- "认证控制（启停/拉起进程组/流式事件/强杀/VNC）" --> SB["3. User Sandbox（朋友专属云电脑）<br/>XFCE + Chrome + 原生 CLI + 极薄 turn-runner<br/>零真实凭证 / 无 sudo / 独立网络"]
    CP -- "内网认证 RPC（签发/级联撤销票据、额度同步）" --> GW["2. Account Gateway (gatewayd)<br/>唯一持证层，独占 gateway.db<br/>订阅 OAuth 池优先 → 429 换号 → API 兜底"]

    SB -- "BASE_URL + 短期 Turn 票据" --> GW
    SB -. "allow_multi_agent=true<br/>仅放行 delegate_task 专用端点" .-> CP
    GW --> API["上游供应商 API / OAuth 后端"]

    CP -. "可选插件通道（Antigravity 订阅）" .-> ACP["4. 独立 ACP Worker 容器池<br/>按 Google 账号分目录隔离，零宿主机挂载"]
    ACP -. "认证通道操作云电脑" .-> SB
```

### 存储与进程边界（彻底避免多进程抢写 SQLite）

- **控制面独占 `yumibot.db`**：用户、会话、`Turn`、历史消息、附件归属、`ProductPolicy`、用户配额配置。
- **网关独占 `gateway.db` + 独立主密钥**：加密 API Key、OAuth access/refresh token、账号冷却状态、单号串行刷新锁、`ModelRequest` / `Attempt` / `LedgerEntry` 流水。
- 两进程通过内网认证接口通信；即使控制面或任一用户容器失陷，也无法获取真实凭证。

### 四引擎 ×（订阅 + API）接入矩阵

| 引擎 | 供能方式 | 通道 | 关键机制 |
| --- | --- | --- | --- |
| **Claude Code** | 订阅 OAuth 池 + Anthropic API 池 | 主路径（容器内原生 CLI → 网关） | 容器仅配 `ANTHROPIC_BASE_URL` + 短期票据，零本地登录文件；网关做 OAuth 注入/串行续期、429 换号与 API 兜底 |
| **Codex** | ChatGPT OAuth 池 + OpenAI API 池 | 主路径（容器内原生 CLI → 网关） | 容器仅配 `OPENAI_BASE_URL` / `wire_api = "responses"` + 短期票据；网关按账号转发订阅后端或 API |
| **Grok** | Grok 订阅池 + xAI API 池 | API 走主路径；订阅按实测归入主路径或独立隔离 Runner 池 | API 走 `XAI_BASE_URL`；订阅先实测 `auth.json` token 能否在网关代发 |
| **Gemini / Antigravity** | Gemini API 池 + Antigravity 订阅池 | Gemini API 走主路径；Antigravity 订阅走独立 `ACP Worker` 容器池 | Gemini 无独立官方 CLI；Antigravity 闭源 ACP 按 Google 账号分容器/目录隔离，接入统一 `Engine` 接口 |

> 风险提示：多人共享个人订阅存在供应商风控/封号可能，订阅池应与站长主力个人号隔离，并以 API 池自动兜底。

---

## 4. 安全与资源硬底线（默认内建，而非事后打补丁）

- **文件边界**：宿主机读写用户工作区全部走唯一的 `internal/fsroot`（Go 1.26 `os.OpenRoot`），强制校验普通文件、拒绝软链接与越界路径；下载带 `X-Content-Type-Options: nosniff`；上传收紧权限（严禁 `0o777`）并限制类型与大小；前端发消息仅传 `attachment_id`，由服务端校验归属后注入容器内路径。
- **容器与网络隔离**：
  - 每用户独立 Docker 网络，禁止访问其他用户容器、宿主机管理接口、局域网私有 IP 与云元数据；仅放行**外网**、**独立网关地址**与（仅开启协作时的）**`delegate_task` 专用端点**。
  - 容器镜像零免密 `sudo`；`x11vnc` 启动时注入随机密码并仅对容器内网监听；容器内 `turn-runner` 必须校验控制面注入的随机 Token。
  - Docker 强制限制每用户 CPU、内存、`--pids-limit`、磁盘容量/IO 与日志大小；严禁挂载 Docker socket、控制面/网关数据目录、宿主机 `HOME` 与 Windows 盘（WSL2 关闭 `/etc/wsl.conf` 自动挂载 `/mnt/c`）。
- **网关网络安全**：上游协议/域名白名单 + 自定义 `DialContext` 校验 DNS 解析后的真实连接 IP（防 DNS Rebinding/SSRF）+ 禁止重定向（`noRedirect`）+ 请求体大小上限。
- **票据、续期与熔断**：
  - 短期票据强绑定 `user_id`、`sandbox_id`、`thread_id`、`turn_id`、`root_turn_id`、`scope` 与 `expires_at`；
  - 订阅 OAuth refresh 强制单账号互斥锁 + 原子落盘，杜绝并发刷废；
  - 每次上游调用前原子预留额度，账本不可用时 fail-closed；按单用户/单根任务设 API 上限与异常高频熔断；
  - 取消根任务或触发熔断时，级联撤销整棵任务树票据，并强杀容器内全部关联进程组。
- **物理边界说明**：Docker 共享宿主机内核；若未来面向不信任公众开放，执行节点应与个人主力电脑物理分离。

---

## 5. 核心数据模型

```mermaid
erDiagram
    User ||--|| Sandbox : owns
    User ||--o{ Thread : owns
    Thread ||--o{ Turn : contains
    Turn o|--o{ Turn : delegates
    Turn ||--o{ ModelRequest : generates
    ModelRequest ||--o{ Attempt : attempts
    AccountPool ||--o{ Account : contains
    Account ||--o{ Attempt : serves
    Attempt ||--o{ LedgerEntry : records
```

- **控制面（`yumibot.db`）**：
  - `User`、`Sandbox`、`Thread`、`Message`、`Attachment`（含 `user_id` / `thread_id` 归属）
  - `Turn`（统一主/子任务）：`id`, `thread_id`, `parent_turn_id`, `root_turn_id`, `engine`, `model`, `requested_mode`, `status`
  - `ThreadEngineSession`：`thread_id`, `engine`, `account_fingerprint`, `provider_thread_id`, `last_synced_msg_id`（换号自动失效并走 DB 上下文交接）
  - `ProductPolicy`：`allow_model_selection`, `show_execution_details`, `allow_multi_agent`
- **网关（`gateway.db`）**：
  - `AccountPool` / `Account`：`id`, `pool_id`, `engine_family`, `auth_kind`（`oauth_subscription` / `api_key`）, `priority`, `credential_enc`, `status`, `cooldown_until`
  - `ModelRequest`：`id`, `user_id`, `turn_id`, `root_turn_id`, `idempotency_key`, `reserved_cost`
  - `Attempt`（账号归属落在此层，多次换号不丢账）：`id`, `request_id`, `account_id`, `provider_request_id`, `usage`, `usage_source`（`provider_exact` / `estimated`）, `status`
  - `LedgerEntry`：`id`, `user_id`, `attempt_id`, `type`, `amount`

---

## 6. CI 架构防线与防回归检查清单

原则：**架构边界不只写进文档，更要用 CI 自动化门禁锁死。每条架构红线与关键边界必须有对应测试并接入 `.github/workflows/ci.yml` 作为合并前必需检查。** 外部 PR 禁止注入真实凭证与生产数据；除 `CGO_ENABLED=0` 静态构建外，必须单独运行开启 CGO 的 `go test -race`。

| 检查 | 覆盖目标与通过条件 |
| --- | --- |
| `arch-boundaries`（**静态架构门禁，毫秒级必跑**） | ① **单向包依赖矩阵**（`go list -json` / `arch_test.go`）：控制面禁止 import 网关包；网关禁止 import 控制面/桌面/认证包；容器内 `turn-runner` 禁止 import 控制面、数据库与网关包；`internal/contract` 零业务依赖。<br>② **单一出入口断言**：`internal/server` 禁止对工作区路径直接调裸 `os.Open`/`os.OpenFile`（强制走 `internal/fsroot`）；禁止绕过 `internal/policy.Project` 直出内部事件。<br>③ **零 Hack 回归禁令**：静态扫描拒绝 `--disallowed-tools` 宿主黑名单、宿主凭证 `os.Symlink`、`NOPASSWD:ALL`、`x11vnc -nopw`、`0o777` 与旧 `host_login`。 |
| `runtime-isolation` | Agent 在用户容器内以原生工具读写文件；无法访问其他用户容器、宿主机管理接口、局域网、元数据与 Windows 盘；仅可访问网关与（开启协作时的）`delegate_task` 端点。 |
| `credential-hygiene` | 容器环境变量、文件系统、日志、REST/WS 响应中均无真实凭证或 OAuth token；任务结束/取消后票据即刻失效。 |
| `file-isolation` | `internal/fsroot` 覆盖下载、上传、建目录，拒绝软链接、跨目录与非常规文件；下载带 `nosniff`；附件仅认归属校验后的 ID。 |
| `pool-and-quota` | 订阅池优先 → 429 冷却换号 → API 池兜底；单号串行 refresh 无竞态；并发预留不超上限；取消/断线/重试不重复扣减；异常高频触发熔断。 |
| `delegation-attribution` | 主任务与多层子任务强制继承发起人与 `root_turn_id`，忽略容器伪造字段；取消根任务级联撤销全部后代票据并强杀容器进程组。 |
| `policy-enforcement` | 覆盖 3 个管理员开关全部 8 种组合，校验 REST、WS、历史、错误响应与断线重连；关闭协作时直调 `delegate_task` 被拒绝。 |
| `persistence-and-limits` | 活跃任务与 VNC 观看期间不误休眠，停机再启 `/workspace` 与 `/home/ubuntu` 完整保留；单用户打满资源不影响控制面与其他人。 |
| `proxy-policy` | 上游协议/域名白名单、`DialContext` 解析后 IP 校验、禁止重定向与请求体大小上限。 |
| `ui-boundaries`（**前端架构门禁**） | 校验 `web/components.json` 存在、无额外手写 `.css` 大文件、`components/ui/` 零反向依赖业务/API、业务组件禁用裸 `<select>` 且单文件受行数上限约束。 |

每次新增引擎或订阅驱动时，须独立补充认证、续期、限流换号、API 兜底、流式中断与换号恢复测试（真实上游联调仅使用受保护的独立测试预算账号按需运行）。
