# YumiBot 组件设计、业务流与并行开发清单（全新干净内核）

> 配套文档：产品定位、5 条架构洁癖底线与 CI 防线见 [`docs/architecture.md`](./architecture.md)。
> 原则：**按第一性原理从零设计清晰、极薄的模块边界，不迁就旧 v2 实现**。先由 Stage 0 冻结契约与 CI 架构门禁，再多路无冲突并行开发。

---

## 1. 新软件有哪些组件（4 个运行体 + 极简包结构）

整个系统只有 **3 个主干运行体 + 1 个可选插件运行体**，没有中间冗余胶水层：

| 运行体 | 形态 | 唯一职责 | 绝不做的事 |
| --- | --- | --- | --- |
| **1. `sandboxd`（控制面）** | 宿主机 Go 进程（独占 `yumibot.db`） | 用户认证、会话/`Turn` 权威历史、`ProductPolicy` 统一投影、`delegate_task` 鉴权、容器生命周期、前端与 noVNC 代理 | 持有真实模型凭证、刷新 OAuth、在宿主机跑 Agent CLI |
| **2. `gatewayd`（账号池网关）** | 宿主机独立 Go 进程（独占 `gateway.db` + 独立主密钥） | 唯一持证层：订阅 OAuth 池 & API Key 池、选号冷却、429 换号、API 兜底、单号串行 refresh、票据校验与防烧钱限额 | 关心会话/桌面/UI/容器生命周期 |
| **3. `User Sandbox`（朋友云电脑）** | 每用户独立 Docker 容器（内含极薄 `turn-runner`） | XFCE 桌面、Chrome、可配置技能目录、持久 `/workspace` 与 `/home/ubuntu`、原生运行 Agent CLI；极薄 `turn-runner`（~150 行）只做带认证的进程组启停与流式输出转发 | 存放任何真实凭证、`auth.json`、免密 `sudo`、把业务技能硬编码进镜像、实现臃肿的 CDP/X11 工具模拟层 |
| **4. `ACP Worker`（可选插件池）** | 按 Google 账号隔离的独立容器池（Phase 2） | 专供闭源私有协议引擎（`Antigravity / agy` 订阅），按账号分目录隔离，经认证通道操作朋友云电脑 | 挂载宿主机目录/Windows 盘、暴露给朋友云电脑 |

> **相比旧 v2 删掉的整块冗余**：
> - 删掉旧 `guest-agent` 里模拟浏览器的 CDP/snapshotJS/X11 键鼠封装（容器内原生 Agent 直接操作 Chrome/bash/文件）；
> - 删掉旧的“假云电脑 MCP Server”（仅保留 `allow_multi_agent=true` 时的单工具 `delegate_task`）；
> - 删掉旧宿主机 CLI 黑名单（`--disallowed-tools`）、`isoHome`、`host_login` 软链接与进程内 `internal/proxy`。

### 包目录蓝图与 CI 强制依赖方向

```text
cmd/
  sandboxd/              # 控制面主程序（仅负责装配）
  gatewayd/              # 账号池网关主程序（仅负责装配）
  turn-runner/           # 云电脑容器内极薄受认证进程托管器（零业务依赖）

internal/
  contract/              # 共享纯 DTO 与接口契约（Lease / TurnEvent / Policy / RPC；零业务实现、零 I/O）
  fsroot/                # 唯一工作区文件安全访问层（基于 Go 1.26 os.OpenRoot）
  policy/                # 唯一服务端视图投影层（ProductPolicy 过滤 REST / WS / 历史 / 错误）
  auth/                  # 用户注册/登录/会话鉴权
  store/                 # 控制面 SQLite（yumibot.db）
  sandbox/               # Docker 容器生命周期、独立网络、资源限制、两级休眠、turn-runner 客户端
  engine/                # 极薄引擎适配：定义各 CLI 启动参数 + 解析 stdout 流为标准 TurnEvent
  control/               # 核心编排：Turn 状态机、delegate_task 鉴权、跨引擎/换号上下文交接
  server/                # HTTP / WS / noVNC 入口（强制走 fsroot 与 policy.Project）

  gateway/
    store/               # 网关私有 SQLite（gateway.db + AES-GCM 凭证加密存储）
    netguard/            # 上游白名单、DialContext 解析后 IP 校验、noRedirect、请求体上限
    oauth/               # 订阅 OAuth token 生命周期 + 单账号互斥串行 refresh
    pool/                # 账号池调度（订阅优先 → 429/窗口冷却换号 → API 兜底）
    ledger/              # 短期票据校验、任务树级联撤销、原子预留/结算、单人/单根任务熔断
    proxy/               # 干净重写的多协议 HTTP 代理（Anthropic / OpenAI Responses & Chat / xAI / Gemini）+ C1 控制口

  archcheck/             # CI 静态架构门禁（arch_test.go：包依赖矩阵 + 单一入口 + 零 Hack 禁令）

docker/
  Dockerfile.sandbox     # 纯净运行时：无 sudo、随机密码 x11vnc、XFCE + Chrome + 原生 CLI + turn-runner（不硬编码技能）
  entrypoint.sh          # 零 sudo 启动脚本

web/                     # 全新极简前端：shadcn/ui (Tailwind v4 + React 19) + Trace (AI Elements 范式) + Streamdown
  src/styles/globals.css # ~60 行：Tailwind v4 @import + @theme OKLCH 令牌（彻底删除 1058 行旧 styles.css）
  src/components/ui/     # 纯净 shadcn/ui 原语（button/dialog/collapsible/switch/tabs/resizable/trace/sonner）
  src/components/chat/   # 对话区（ChatThread / AgentTrace / MarkdownAnswer / FileCards / Composer）
  src/components/sandbox/# 云电脑区（CloudPanel / VncCanvas / FileExplorer）
  src/components/admin/  # 管理员控制台（PolicySwitches / AccountPools / UsageOverview）
  src/api/               # 极薄强类型客户端（对齐 C5 ProjectedResponse 与 attachment_id）
```

**CI 单向依赖规则（`arch_test.go` 强制卡死）**：
- `internal/contract` 不得 import 任何 `internal/*`；
- `internal/{control,server,store,sandbox,engine,auth,policy,fsroot}` 不得 import `internal/gateway/...`；
- `internal/gateway/...` 不得 import `internal/{control,server,store,sandbox,engine,auth,policy,fsroot}`；
- `cmd/turn-runner` 仅允许 import 标准库与 `internal/contract`。

---

## 2. 组件如何配合工作（5 个冻结的内部契约）

所有并行轨道全部围绕这 5 个写入 `internal/contract/` 的极简契约协作，互不侵入内部实现：

| 编号 | 调用方向 | 通道与认证 | 精确职责 |
| --- | --- | --- | --- |
| **C1** | `sandboxd` → `gatewayd` | 本机 Unix Socket 或 `127.0.0.1` + 共享内网密钥 | `IssueLease(user, sandbox, thread, turn, rootTurn, scopes, ttl)`<br>`RevokeTree(rootTurnID)`（级联秒撤整棵任务树票据）<br>`SyncUserQuota(userID, quota)`<br>`QueryUsage(filter)`（只读统计，绝不吐凭证） |
| **C2** | `sandboxd` → `turn-runner` | 容器独立网络 + 每容器启动随机注入的 `RUNNER_TOKEN` | `POST /runs`（以独立进程组 `setsid` 启动指定 CLI，注入 `GATEWAY_URL` + `turn_lease`）<br>`GET /runs/{turn_id}/stream`（SSE 回传 stdout/stderr 与退出码）<br>`POST /runs/kill-tree/{root_turn_id}`（强杀整棵任务树对应进程组）<br>`GET /health` |
| **C3** | 容器内 CLI → `gatewayd` | 独立网络白名单放行的网关代理口 + `Authorization: Bearer <turn_lease>` | 标准协议代理端点：`/anthropic/v1/messages`、`/openai/v1/responses`、`/openai/v1/chat/completions`、`/xai/v1/...`、`/gemini/...`；验票据有效后替换真实订阅 OAuth / API Key 转发 |
| **C4** | 容器内 CLI → `sandboxd` | 仅 `allow_multi_agent=true` 时放行的专用端点 + `Authorization: Bearer <turn_lease>` | 唯一工具 `delegate_task`（HTTP / 单工具 MCP）：仅收 `{prompt, engine_hint?}`；**彻底忽略容器传入的任何用户/归属/预算字段**，由控制面按票据强继承 `user_id`、`sandbox_id`、`root_turn_id`，创建子 `Turn` 并返回子任务结果 |
| **C5** | `sandboxd` → `web/` | HTTPS REST + WSS（经 `Caddy + frps`） | 所有数据与错误统一经 `policy.Project(policy, payload)` 裁剪；`show_execution_details=false` 时前端只收到主任务状态、简洁进度、最终回答与文件列表 |

---

## 3. 真实的端到端业务流

### 3.1 业务流 A：朋友提需求 → 云电脑原生干活 → 下载成品文件

```mermaid
sequenceDiagram
    actor F as 朋友浏览器
    participant CP as sandboxd (控制面)
    participant GW as gatewayd (账号池网关)
    participant SB as User Sandbox (turn-runner + 原生 CLI)
    participant UP as 上游模型 (订阅池 / API池)

    F->>CP: 1. 发送需求（可选带 attachment_id）
    CP->>CP: 2. 校验用户与附件归属；创建主 Turn；持有沙箱活动锁（防休眠）
    CP->>SB: 3. 确保容器唤醒（unpause/start）
    CP->>GW: 4. C1 IssueLease(user, thread, turn, rootTurn, ttl)
    GW-->>CP: 返回短期 turn_lease（零真实凭证）
    CP->>SB: 5. C2 POST /runs（在 /workspace 启动原生 CLI，按配置加载技能/规则）
    loop 多轮推理与原生工具执行
        SB->>GW: 6. C3 持 turn_lease 发起模型请求
        GW->>GW: 7. 验票据 + 原子预留额度 + 选健康订阅号（需续期则单号互斥 refresh）
        GW->>UP: 8. 注入真实 OAuth / API 凭证转发流式请求
        UP-->>GW: 流式输出 + usage
        GW->>GW: 9. 记录 Attempt + LedgerEntry 结算
        GW-->>SB: 透传流式响应（无凭证/账号痕迹）
        SB->>SB: 10. 原生执行 bash / 写文件 / Chrome 浏览
        SB-->>CP: 11. C2 SSE 回传输出，engine 解析为标准 TurnEvent
        CP->>CP: 12. 落盘权威历史，经 policy.Project 裁剪
        CP-->>F: 13. C5 推送简洁进度与最终结果
    end
    CP->>GW: 14. Turn 结束，撤销 turn_lease
    CP->>CP: 15. 释放沙箱活动锁
    F->>CP: 16. 下载成品文件
    CP->>CP: 17. 经唯一 fsroot.OpenWorkspaceRoot 安全读取并带 nosniff 返回
```

### 3.2 业务流 B：多 Agent 协作（`delegate_task`）与一键强停

```mermaid
sequenceDiagram
    actor F as 朋友浏览器
    participant CP as sandboxd
    participant GW as gatewayd
    participant SB as User Sandbox

    SB->>CP: 1. C4 主 Agent 调用 delegate_task（携带父 turn_lease）
    CP->>CP: 2. 验票据 + allow_multi_agent=true；强继承父 user/sandbox/root_turn_id
    CP->>GW: 3. C1 IssueLease(child_turn_id, same root_turn_id)
    CP->>SB: 4. C2 在同一云电脑起子 Agent 进程组
    SB->>GW: 5. 子 Agent 持子票据调网关（同一用户/root_turn 额度计账）
    SB-->>CP: 6. 子任务完成，汇总结果
    CP->>GW: 7. 撤销子票据
    CP-->>SB: 8. 返回结果给主 Agent 继续整合

    rect rgb(255, 240, 240)
        Note over F,SB: 异常/取消：朋友点击停止，或网关触发单人/单根任务熔断
        F->>CP: 取消主任务（或网关返回额度耗尽）
        par 同时切断模型调用与容器进程
            CP->>GW: C1 RevokeTree(root_turn_id)（父+全部后代票据秒失效）
        and
            CP->>SB: C2 POST /runs/kill-tree/{root_turn_id}（强杀父+全部子进程组）
        end
        CP-->>F: 返回已取消状态（保留已生成文件）
    end
```

### 3.3 业务流 C：429 换号、单号串行 OAuth 续期与 API 兜底

1. 网关验票据有效 + 检查用户限额与异常频率熔断（账本不可用则 fail-closed）。
2. `pool` 按 `engine_family` 优先挑**健康且未冷却的订阅账号**：
   - access token 临期时，`oauth` 获取该账号专属互斥锁，单次刷新并原子写入 `gateway.db`，同账号并发请求等待复用新 token，绝不竞态刷废 refresh token。
3. 发起上游调用：
   - 遇 `429` / 窗口配额耗尽：解析 `Retry-After`、将该号置冷却、落一条失败 `Attempt`，**自动切下一个健康订阅号重试**；
   - 订阅池全部不可用：**无缝切入 API 池兜底**（标记 `usage_source = provider_exact`）；
   - 若切号导致原厂 session 失效：控制面标记旧 `provider_thread_id` 失效，从 `yumibot.db` 权威历史构建增量 `<context_handoff>` 重新续上。

### 3.4 业务流 D：安全附件上传、实时接管桌面与两级休眠

- **附件上传**：上传 → 经 `fsroot.OpenWorkspaceRoot` 校验类型/大小、安全权限写盘 → `yumibot.db` 记下 `attachment_id` 与 `(user_id, thread_id)` 归属 → 发消息仅传 `attachment_id`，由控制面校验后将容器内路径喂给 Agent。
- **桌面接管 & 休眠**：任何活跃 `Turn` 或活跃 noVNC 连接均持有沙箱活动计数；计数归零后先 `docker pause`（几十毫秒恢复），超时或超热池上限再 `docker stop`（释放 100% 内存、保留 `/workspace` 与 `/home/ubuntu`）。

### 3.5 业务流 E：同会话切引擎 & 可选 `ACP Worker`（Antigravity）

- 同一会话内切换引擎时，控制面从 `yumibot.db` 读取目标引擎上次同步点之后的增量历史组装 `<context_handoff>`，目标引擎共享同一 `/workspace` 继续工作。
- 命中 `Antigravity` 订阅（Phase 2）时，控制面通过同一个 `Engine` 接口调度独立的 `ACP Worker` 容器池（按 Google 账号隔离，经认证通道操作朋友云电脑），上层业务与前端零感知。

---

## 4. 可并行拆分的开发项清单

执行策略：**Stage 0 极薄串行底座（锁死契约 + CI 门禁）→ Stage 1 五条独占目录并行开发（零文件冲突）→ Stage 2 联调清旧代码与 9 项 CI 闭环 → Stage 3 全量订阅驱动与 `ACP Worker`。**

### Stage 0：前置底座（串行，最快合并，为并行铺路）

| 任务 ID | 内容 | 独占目录 / 文件 | 完成标准 |
| --- | --- | --- | --- |
| **`W0-1` 订阅协议实测** | 本地隔离目录实测 `claude` / `codex` / `grok` 在零本地登录文件下经测试网关注入订阅 OAuth 的可行性（不提交任何真实凭证），形成各家请求头/流式/续期/换号结论 | 仅补充结论记录 | 明确 3 家订阅协议细节及 `grok` 订阅归属通道 |
| **`W0-2` 冻结契约与 CI 架构门禁** | 新建 `internal/contract/`（冻结 C1–C5 接口与 DTO）和 `internal/archcheck/arch_test.go`（单向包依赖矩阵 + 单一入口 + 零 Hack 禁令），更新 `.github/workflows/ci.yml` 增加 CGO `go test -race` 与 `arch-boundaries` 门禁 | `internal/contract/`、`internal/archcheck/`、`.github/workflows/ci.yml` | 契约编译通过；越界 import 或旧 hack 关键字可立即打红 CI |

---

### Stage 1：五路完全并行开发（每路独占目录，互不踩文件）

| 并行轨道 | 任务 ID | 开发内容 | 独占目录 / 文件 | 对应 CI 门禁 |
| --- | --- | --- | --- | --- |
| **轨道 A：容器与文件安全底座** | **`W1-A1`** 统一文件安全层 | 新建 `internal/fsroot/`（基于 `os.OpenRoot`）：安全下载/上传/列目录/建目录，拒软链接与非常规文件 | `internal/fsroot/` | `file-isolation` |
| | **`W1-A2`** 干净容器镜像与 `turn-runner` | ① 全新编写 `docker/Dockerfile.sandbox` 与 `entrypoint.sh`（纯净运行时：无 `sudo`、随机密码 `x11vnc`、装好原生 CLI，支持可选技能目录配置挂载而不写死进镜像）；② 全新编写极薄 `cmd/turn-runner/`（~150 行，实现 C2 认证进程组启停/SSE 流/按 `root_turn_id` 强杀）；③ 重写 `internal/sandbox/`（每用户独立网络、资源/pids/日志上限、放行规则、活动计数防误休眠、C2 客户端） | `docker/`、`cmd/turn-runner/`、`internal/sandbox/` | `runtime-isolation`、`persistence-and-limits` |
| **轨道 B：独立账号池网关（全新）** | **`W1-B1`** 网关存储与 SSRF 防护 | 新建 `internal/gateway/store/`（`gateway.db` + 凭证加密）与 `internal/gateway/netguard/`（上游白名单、`DialContext` 解析后 IP 校验、`noRedirect`、请求体上限） | `internal/gateway/store/`、`internal/gateway/netguard/` | `proxy-policy`、`credential-hygiene` |
| | **`W1-B2`** 账号池、串行 OAuth 与账本 | 新建 `internal/gateway/oauth/`（单号互斥 refresh + 原子落盘）、`internal/gateway/pool/`（订阅优先 → 429/窗口冷却换号 → API 兜底）、`internal/gateway/ledger/`（票据校验、树级联撤销、原子预留结算、异常高频熔断） | `internal/gateway/oauth/`、`internal/gateway/pool/`、`internal/gateway/ledger/` | `pool-and-quota`、`credential-hygiene` |
| | **`W1-B3`** 多协议代理与 `cmd/gatewayd` | 新建 `internal/gateway/proxy/`（干净实现 C1 内部控制口与 C3 多协议转发：Anthropic / OpenAI Responses & Chat / xAI / Gemini）与 `cmd/gatewayd/` | `internal/gateway/proxy/`、`cmd/gatewayd/` | `proxy-policy`、`pool-and-quota` |
| **轨道 C：控制面存储与策略投影** | **`W1-C1`** 控制面数据层 | 全新整理 `internal/store/`（`yumibot.db`：`users`、`sandboxes`、`threads`、`turns` 树、`messages`、`attachments` 归属、`thread_engine_sessions`、`product_policy`）与 `internal/auth/` | `internal/store/`、`internal/auth/` | `delegation-attribution` |
| | **`W1-C2`** 唯一策略投影层 | 新建 `internal/policy/`：3 开关校验与唯一 `Project(...)`，覆盖全部 8 种组合的 REST / WS / 历史 / 错误脱敏 | `internal/policy/` | `policy-enforcement` |
| **轨道 D：引擎流解析与核心编排** | **`W1-D1`** 极薄容器内引擎适配 | 全新编写 `internal/engine/`：只做两件事——为 `claude` / `codex` / `grok` / Gemini API 构造容器内启动参数（`GATEWAY_URL + turn_lease`），以及把 C2 字节流解析成标准 `TurnEvent`（零宿主 `exec`、零黑名单、零凭证逻辑） | `internal/engine/` | `arch-boundaries`、`runtime-isolation` |
| | **`W1-D2`** 编排核心与 `delegate_task` | 新建 `internal/control/`：`Turn` 状态机、C1 票据申请/级联撤销、C4 `delegate_task` 鉴权与归属强继承、跨引擎/换号 `<context_handoff>` | `internal/control/` | `delegation-attribution` |
| **轨道 E：控制面入口与极简前端** | **`W1-E1`** HTTP / WS / VNC 路由与装配 | 重写 `internal/server/` 与 `cmd/sandboxd/`：下载/上传全走 `fsroot`（带 `nosniff`、传 `attachment_id`）；REST/WS/历史全走 `policy.Project`；挂载 C4 `delegate_task` 端点；注入随机密码 noVNC 代理 | `internal/server/`、`cmd/sandboxd/` | `file-isolation`、`policy-enforcement` |
| | **`W1-E2`** 全新极简前端工作台 | 按 `shadcn/ui`（Tailwind v4 + React 19）+ `Trace` 过程轨迹 + `Streamdown` 流式 Markdown 重写 `web/`：彻底删除 1058 行旧 `styles.css` 与手搓 `RichText.tsx`；组件按 `ui/`、`chat/`、`sandbox/`、`admin/` 拆小文件（单业务组件克制清晰）；默认 `Auto` 极简态、按 `show_execution_details` 自动切换极简进度/可折叠 `Trace` 详情、附件仅传 `attachment_id` | `web/` | `policy-enforcement`、`web-build` |

---

### Stage 2：总装配、彻底清理旧代码与 CI 闭环

| 任务 ID | 内容 | 验收标准 |
| --- | --- | --- |
| **`W2-1` 联调与彻底清旧** | 合并 5 条并行轨道联调 `sandboxd` + `gatewayd` + `User Sandbox`；整体删除旧 `cmd/guest-agent/`、旧 `internal/mcp/`、旧 `internal/proxy/`、旧 `internal/lease/` 与旧 `internal/events/` 冗余残留 | 代码库零 v2 残余、`arch-boundaries` 全绿 |
| **`W2-2` 端到端与 9 项 CI 门禁验收** | 跑通代表场景（生成销售 CSV → `delegate_task` 核对并出报告 → 下载 2 个文件）；补齐 `docs/architecture.md` 第 6 节全部 9 项 CI 检查并设为必过门禁 | 9 项 CI 检查 + CGO `go test -race` 全绿 |

---

### Stage 3（Phase 2）：全量 4 引擎订阅池与 `ACP Worker`

| 任务 ID | 内容 | 独占目录 / 文件 |
| --- | --- | --- |
| **`W3-1` 全量订阅 OAuth 驱动** | 按 `W0-1` 结论补齐 `Claude` / `Codex` / `Grok` 订阅 OAuth 驱动与 429 换号/续期/兜底回归测试 | `internal/gateway/oauth/`、`internal/gateway/pool/` |
| **`W3-2` `ACP Worker` 容器池（Antigravity）** | 新增独立隔离的 `ACP Worker` 容器镜像与调度器（按 Google 账号分目录隔离，接入控制面同一个 `Engine` 接口） | `docker/Dockerfile.acp-worker`、`internal/engine/antigravity_worker.go` |
