# YumiBot v3

YumiBot 是面向小团队的自托管 AI 云电脑。每位用户有独立的 Linux 桌面、浏览器、工作区和多条会话，可以在网页里交给 Agent 执行任务，也可以通过 noVNC 接管桌面。管理员集中管理模型账号、访问策略和额度。

一台 Linux 服务器就能运行完整服务。内置的 `gatewayd` 直接连接模型供应商，无需 `new-api`、个人电脑上的 CLI 登录态、外部数据库或出口代理。实际使用模型需要可用的供应商账号和网络连接。

## 本地与 VPS 快速启动

在 Linux x86-64 主机上安装 Docker Engine、支持 `dockerfile_inline` 的 Docker Compose v2.17+、Git 和 OpenSSL。当前桌面镜像使用 amd64 版 Chrome。使用标准 rootful Docker 和本机 Unix socket，确保当前用户能运行 `docker info`。构建时需要访问镜像仓库、Go 模块、npm、系统软件源和 Chrome 下载站。

在仓库根目录执行一次初始化。若已有部署，请保留原来的密钥和数据。桌面和控制面以 UID 1000 访问工作区，建议使用专用主机。

```bash
sudo install -d -m 0700 -o 1000 -g 1000 /srv/yumibot/data
sudo install -d -m 0755 /srv/yumibot/skills

# 仅首次安装时生成。已有 .env 时拒绝覆盖。
(
  set -euC
  umask 077
  bridge=$(docker network inspect bridge --format '{{(index .IPAM.Config 0).Gateway}}')
  test -n "$bridge"
  {
    echo "GATEWAY_MASTER_KEY=$(openssl rand -base64 32)"
    echo "GATEWAY_CONTROL_SECRET=$(openssl rand -hex 32)"
    echo "DOCKER_GID=$(stat -c %g /var/run/docker.sock)"
    echo "DOCKER_BRIDGE_IP=$bridge"
    echo "SECURE_COOKIES=false"
  } > .env
)
```

启动服务并检查网页。首次构建桌面镜像可能需要几分钟。

```bash
docker compose config --quiet
docker compose up -d --build
docker compose ps -a
curl -fsS http://127.0.0.1:8090/ >/dev/null
```

`sandbox-image` 正常完成后显示 `Exited (0)`。它只负责构建 `yumibot-sandbox:latest`，用户第一次唤醒桌面时由 `sandboxd` 创建真实容器。

1. 本地打开 [http://127.0.0.1:8090](http://127.0.0.1:8090)。VPS 首次部署时可在自己的电脑上执行 `ssh -N -L 8090:127.0.0.1:8090 user@your-server`，再访问同一网址。
2. **第一个注册用户自动成为管理员。** 先在本地入口完成注册，再开放团队访问。注册接口默认开放，请在入口限制可访问的用户或网络。
3. 在 Settings 的 Providers 中配置账号池和供应商。可使用 API Key 或供应商支持的订阅授权。使用 API Key 时设置正数的单次预留额度，例如 500000 微美元等于 0.50 美元。通过 Test 检查连通性。
4. 在 Users & Quotas 确认默认额度和个人覆盖值。在 Settings → Runtime 设置 Auto 的引擎优先顺序。选择 Wake 检查桌面，再创建会话发送一条消息。

### 订阅授权与网络

- 如果访问供应商需要代理，先在 **Settings → Network → Outbound proxy** 填写网关容器可达的地址和端口，例如 `http://proxy.example.com:3128`。容器中的 `127.0.0.1` 指向容器自身。网关不会自动读取宿主机代理，且需要在本地将供应商域名解析到公网地址。
- 在 **Providers → Connect → Subscription** 发起浏览器授权。批准后，浏览器跳转到 `localhost` 或 `127.0.0.1` 时可能显示连接被拒绝。直接将地址栏的完整网址粘贴到原对话框，Claude 也可粘贴完整的 `code#state`。请勿分享回调网址、授权码或密钥。网络错误可在会话过期前重试，授权码失效时选择 **Start over**。
- 可在 **Advanced** 填写配套的 Client ID 和 Client Secret，也可在网关设置 `GATEWAY_<ENGINE>_CLIENT_ID` 和 `GATEWAY_<ENGINE>_CLIENT_SECRET`（`CLAUDE`、`CODEX`、`GROK`）。环境中的密钥只用于对应的客户端和令牌端点。修改 Compose 环境后执行 `docker compose up -d gatewayd`，再重新授权。
- Antigravity 的订阅授权由网关运行 `antigravity acp --login` 完成。将浏览器返回的授权码粘贴到对话框，**Test** 会检查本地登录目录是否就绪。当前沙箱通过 HTTP 调用模型，需要在 Antigravity 下配置 Gemini API Key，上游地址为 `https://generativelanguage.googleapis.com`。网关会跳过仅支持 ACP 的订阅账号。

### VPS 使用 HTTPS

将域名指向服务器，在同一台主机的 HTTPS 入口转发到 `127.0.0.1:8090`，保留 Host 和 WebSocket 升级。以下为 Caddy 配置示例。

```caddyfile
work.example.com {
    reverse_proxy 127.0.0.1:8090
}
```

将 `.env` 中的 `SECURE_COOKIES` 改为 `true`，执行 `docker compose up -d sandboxd` 后使用 HTTPS 登录。只向团队开放 HTTPS 入口。管理端口和桌面端口均无需公网入站规则。

| 变量 | 用途 |
| --- | --- |
| `GATEWAY_MASTER_KEY` | 32 个随机字节的标准 Base64 编码。仅注入网关，恢复账号库时必须使用原密钥。 |
| `GATEWAY_CONTROL_SECRET` | 至少 32 字节，独立生成。仅控制面和网关共享，用于认证 C1。 |
| `SECURE_COOKIES` | Compose 默认 `true`。上面的首次安装脚本为回环 HTTP 调试设为 `false`。 |
| `DOCKER_GID` | 宿主机 Docker socket 的数字组 ID。 |
| `DOCKER_BRIDGE_IP` | Docker 默认网桥的 IPv4 网关地址，应与 `host-gateway` 一致。用于 C3 和 C4。 |
| `SANDBOXD_ADDR` | Web 监听地址，默认 `127.0.0.1:8090`。 |

## 架构与隔离

| 组件 | 职责与边界 |
| --- | --- |
| `sandboxd` | 托管构建好的 Web UI、REST、WebSocket 和 noVNC，管理会话、权限、短期票据和桌面。独占 `/srv/yumibot/data/zeno.db`。使用主机网络连接只绑定主机回环的动态 C2 与 VNC 端口。 |
| `gatewayd` | 独占 `gateway-db` 卷里的 `gateway.db`，负责账号凭证加密、OAuth、账号轮换、限额与用量。独立网桥允许访问上游 HTTPS。C1 只监听网关容器内的 `127.0.0.1:9091`，由 `control-socket` 在同一网络命名空间转接到私有 Unix socket。 |
| 用户桌面 | 每人单独的 Docker 网络、XFCE、Chrome 和 `turn-runner`。Claude、Codex、Grok 和 Antigravity 通过引擎适配器使用短期票据访问 C3（网桥端口 9090）。协作开启后，持有对应票据的任务可以访问 C4（网桥端口 8091）的 `delegate_task`。 |

- 默认每个桌面 4096 MiB、2 CPU。空闲 10 分钟暂停，累计空闲 60 分钟停止。运行中的任务和已连接的 VNC 会话保持活跃。管理员修改休眠时间后下一轮扫描生效，资源和挂载在下次冷启动或 Reset 时生效。Reset 保留 `/workspace` 和 `/home/ubuntu` 两个持久化目录。
- 可在宿主机的 `/srv/yumibot/skills` 下放置公开给所有桌面的技能文件。在设置中填写该目录或其子目录的绝对路径，即可只读挂载到 `/opt/yumibot/skills`。留空关闭。容器与宿主机使用相同的绝对路径，便于 Docker 正确解析绑定挂载。
- Auto 默认依次检查 Claude、Codex、Grok、Antigravity，优先选择有健康账号且账号不在冷却期的已注册引擎。修改顺序后，下次选择立即生效。如果两秒内无法获取账号列表，或没有符合条件的引擎，Auto 会按相同顺序选择第一个已注册的引擎。账号轮换由网关在同一引擎内完成。三个全局策略分别控制手动选模型、执行细节和多 Agent 协作。
- 只有 `sandboxd` 挂载 Docker socket。该权限等同宿主机管理权限，请保护管理员账号、宿主机和 `.env`。桌面无 Docker socket 或供应商登录目录。工作区文件操作经 `internal/fsroot`，对话历史和实时事件统一经 `internal/policy.Project`。
- 每用户网络和容器隔离不能替代防火墙。部署前限制桌面对宿主机管理服务、内网和云元数据地址的访问，仅放行必要的网关、协作端点和公共网络。Docker 共享宿主机内核，建议在专用节点上为受信任团队运行。

详见[架构与边界](docs/architecture.md)和[组件契约](docs/implementation-plan.md)。

## 运维与迁移

通过 `docker compose logs --tail=100 sandboxd gatewayd control-socket` 排查启动问题。升级代码后执行 `docker compose up -d --build`。用户桌面由控制面单独管理，Compose 停机后仍可能运行。

升级后，Auto 顺序中的旧名称 `gemini` 会自动映射到 `antigravity`，重复项只保留第一次出现的位置。旧版 Gemini 账号需在 Antigravity 下重新配置。

迁移前先结束任务，停止服务和用户桌面，确认没有进程写入数据目录。备份整个 `/srv/yumibot/data`、技能目录和 `yumibot_gateway-db` 卷，并单独安全保管 `.env`。不要使用 `docker compose down -v` 删除持久卷。在新服务器恢复数据及文件所有权，使用原主密钥，重新获取 Docker 组 ID 和网桥地址，再按上面的命令启动。

## 开发与 CI

使用 Go 1.27、Node.js 24 和支持 CGO 的 C 编译器。以下命令与仓库 CI 的检查范围一致。

```bash
npm --prefix web ci
npm --prefix web run build
node --test web/tests/events.test.mjs
export CGO_ENABLED=0
go test -v ./internal/archcheck/...
go test ./...
CGO_ENABLED=1 go test -race ./...
go vet ./...
for cmd in sandboxd gatewayd turn-runner; do
  go build -o "/tmp/$cmd" "./cmd/$cmd"
done
```
