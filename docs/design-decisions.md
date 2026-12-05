# 设计决策与研究结论

本文记录已经落在代码里的选型原因，以及判定 / 安全相关的研究结论。协议细节与判定表以 `docs/how-it-works.md` 为准，不在此重复展开。

## 国内宽带测速与端点选型

内置端点在 `internal/engine/endpoints.go` 的 `BuiltinEndpoints()`：每条含 `id` / `label` / `region`（`cn` 或 `global`，自定义区域名也可）/ `dir`（`down` 或 `up`）/ `url`（下载 URL 可含 `{bytes}`）/ `range`（是否用 HTTP Range）/ 可选 `note`。同一 `(区域, 方向)` 按表中顺序探测（单次探测超时 8 秒），**选用第一个可用的**；失效或被拦截的自动跳过。

数据目录里的 `endpoints.json`（Endpoint 数组）会**整体替换**内置表，而不是与内置表合并。文件不存在、为空或无法解析时回退内置表（解析失败时仍用内置表，并返回错误供调用方感知）。要改源，放这个文件即可，不必改代码。

国内下行的选源原则写在 `BuiltinEndpoints()` 的注释里，并在 2026-10-27 于**一条**国内家宽上验证过可用（UA=`tracewing/1.0`；其他运营商 / 地区未验证）：

1. 多运营商商业 CDN 上的大文件优先，按用户所在运营商就近出节点，不偏袒某一家；
2. 文件名稳定的镜像（例如 Arch 的 `latest` 链接不随小版本轮换；Ubuntu 安装镜像会随版本号轮换，故不用）；
3. 教育网镜像放在后面（对电信 / 移动用户可能绕路）；部分镜像会拦截 Go 默认 UA 或 `Mozilla` 开头的 UA；
4. 单运营商、可能下线的测速节点放最后。

每条内置端点的 `Note` 写了当时的验证情况。**所有源都可能失效或被限速**。国内上行目前是上海电信的 Ookla 兼容节点，代码注释写明：**未在中国网络内验证**上行。境外源为 Cloudflare / OVH / CacheFly 等公共测速文件。

测速本身用多条并发 TCP 连接跑 HTTP 下载 / 上传（界面默认 4 流，允许 1–16）。只统计预热之后的稳态窗口：`internal/engine/meter.go` 的 `Window` 在 `[warm, end]` 内按累计字节算 Mbps，窗口不足 0.5 秒视为无效。宽带档位见 `BBProfile`：`quick` 为 1 轮 × 8 秒、预热 1.5 秒；默认 `standard` 为 3 轮 × 10 秒、预热 2 秒。多轮只对成功且 Mbps>0 的轮次取最小 / 中位 / 最大（`judge.SummarizeRounds`），避免把失败记成 0。这样做是为了去掉慢启动和瞬时尖峰，让结果接近可持续吞吐，而不是单次峰值。

VPS 测速的服务端资源采样（`/v1/res`）按吞吐分组分段采集再按时长加权合并（内存取最低值），而不是拉一条长达 4 分钟的单一静音连接，既避免经 NAT / 代理的空闲连接超时断开，也避免提前失败或最后一组结束后的尾部干等。诊断树中，`EXPECTED_LOCAL_UPLINK_LIMIT`（正向吃满本地上行上限）放在反向单流受限与晚高峰拥塞之后判定，避免正向打满掩盖下行故障。

客户端侧做不了、容易被误认为是 VPS 故障的情况，统一用前缀 `本机限制（不是 VPS 的问题）：`（`internal/engine/route.go` 的 `clientSide`），例如：服务器地址不是公网 IPv4、本机无法发 ICMP、本机只有非特权 ICMP 因而不能逐跳。TUN / Fake-IP 等环境说明同样写明是客户端限制，避免误判。

## 桌面界面选型与关键约束

Windows 客户端用 WebView2 做独立窗口，界面后端是本机 `http://127.0.0.1:<随机端口>`。选型原因：Go 侧 `CGO_ENABLED=0` 即可出单一可执行文件，便于分发；不把 WebView2 链进二进制。Win11 通常自带运行时，Win10 多数已随 Edge 安装。检测不到运行时、窗口创建失败、或用户指定 `--browser` 时，回退到系统默认浏览器，并给出一句话说明；没有“半初始化”的窗口模式。

安全边界（`internal/ui/server.go`）：

- 只监听 `127.0.0.1`，不对外网开放界面端口；
- 启动时生成一次性密钥，入口 URL 带 `?k=`，校验通过后种 Cookie（HttpOnly、SameSite=Strict）并重定向去掉查询参数；
- `Host` 必须是 `127.0.0.1:<端口>` 或 `localhost:<端口>`，否则 403；
- 写操作要求 POST 且 `Content-Type` 为 JSON。

界面约定（有回归测试，见 `internal/web/web_test.go`）：

- 用户可见文案统一写「VPS测速」，不允许「vps测速」这类小写开头的中文标签；
- 从历史详情返回列表时，用 `backToList(true)` 恢复进入详情前的滚动位置（列表与详情共用滚动区域）；
- 折叠块内容包在 `.fold-b` 里，CSS 为 `overflow-x:auto;min-width:0`，避免宽表格撑破窄卡片；
- 窗口宽度 `<860px` 时侧栏收成图标栏：`@media (max-width:860px)` 内隐藏 `.netpill span` 与 `.netpill svg`，只留状态点。仅把父元素 `font-size` 设为 0 不够，子元素自带字号仍会一字一行竖排。

`tracewing.exe` 在真实 Windows 桌面上的启动与显示 **未在真实环境复核**，见 `docs/roadmap.md`。

## 回程探测研究结论

Internet 路由是非对称的：本机 traceroute 只显示「本机 → 服务器」。要看「服务器 → 国内」，必须从服务器一侧发起探测，所以有 agent。没有服务器登录权限时只测去程，界面会写明，不会用去程冒充回程。

agent 只能探测 12 个固定国内目标（三家运营商 × 北京 / 上海 / 广州 / 成都的公开 DNS，定义在 `internal/route/targets.json`，接口只接受目标 `id`）以及调用方出口 IP（`target=client`）。`client` 取 TCP 连接对端地址，**不信任** `X-Forwarded-For` 等头；来源必须是公网地址，私有 / 保留段拒绝。这样既防止被当成任意地址扫描器（SSRF / 对外探测），也避免把内网地址当成「用户出口」。全局限速为突发 20、每分钟 30、并发 3、单次最长 45 秒。

`internal/route/prefixes.json` 由 `tools/genprefixes.py` 从 RIPEstat 的 `announced-prefixes` 生成，同一 ASN 的子前缀已合并以缩小体积；另手工补入 `59.43.0.0/16`（AS4809，CN2 骨干内部地址）。该前缀不在 BGP 里公告，RIPEstat 查不到，但出现在真实路径上，是区分 CN2 的关键证据。

判定区分核心骨干段（`59.43.0.0/16`、`202.97.0.0/16`、`219.158.0.0/16`）与普通省网/城域接入段，结合去程 / 回程方向以及目标运营商上下文，只依据路径上出现过的骨干 ASN 及其先后顺序，目标自身地址不计入证据。每条结论必须带：

- `confidence`：`sure`（证据明确且无矛盾）、`mixed`（多种骨干同时出现或顺序不典型）、`unknown`（没有可识别骨干，或探测不完整）；
- `evidence[]`：哪一跳、哪个 IP、属于哪个 ASN。

向用户转述时必须原样给出这两项，**不要把 `unknown` 说成线路差**。CN2 GIA / GT 是行业经验规则，不是运营商官方标注：回程中先 `59.43` 入国门后再走 `202.97`（163 核心骨干）属于半程 CN2（GT）；去程中先 `202.97` 再进 `59.43` 倾向 GT；仅有 `59.43`（含普通省网接入或回程末段转交目标运营商网络）倾向 GIA。完整匹配表见 `docs/how-it-works.md` 与 `internal/route/classify.go`。

本机存在 TUN / Fake-IP 时：本机发出的去程可能被代理软件接管，结果不可信；回程 12 条在服务器上探测，不受影响；`client_return` 测的是代理出口，可能无法确定。系统代理只影响 HTTP，ICMP 去程不走代理；若访问 agent 时走了代理，agent 看到的「出口 IP」会是代理出口。

## Agent 安全与实机验证结论

设计目标：即使令牌泄露，也不能被用来攻击第三方或控制这台机器。agent 不执行命令、不读写用户文件、不回传判定。

认证是无状态 HMAC-SHA256 挑战应答：`GET /v1/challenge` 无需令牌，返回 nonce（自带签名与时间戳）和 `version`；随后请求带 `Authorization: TW <nonce> HMAC-SHA256(token, "p|"+nonce)`。令牌从不在网络上发送；校验失败延迟 300 ms。`Client.Login` 只要求能解析出非空 nonce，**不强校验**返回的版本号必须与客户端一致，因此只要鉴权与路径兼容，不同版本的客户端和 agent 可以互连；版本信息主要用于 `/v1/info` 展示。传输是明文 HTTP，路径数据可见。

UDP 9527 的安全闭环：`typHello` 仅回显 21 字节固定包头（消除大包盲反射）；会话表硬上限 256 条并按最旧活跃时间淘汰（消除未鉴权泛洪 OOM）；`/v1/udp/down` 与 `/v1/udp/stat` 强制校验 UDP 来源 IP 与已鉴权 HTTP 请求的 TCP 来源 IP 一致，且限制 UDP 下行并发 1、速率 ≤ 2000 Mbps、时长 ≤ 30 秒，确保即使令牌泄露也无法被驱使向第三方发包。

`install.sh` 以非特权系统用户 `tracewing`（nologin、无家目录）运行，仅授予 `CAP_NET_RAW`。systemd 单元还包括：`NoNewPrivileges`、`ProtectSystem=strict`、`ProtectHome`、`PrivateTmp` / `PrivateDevices`、`RestrictAddressFamilies=AF_INET AF_INET6`、`SystemCallFilter=@system-service`（并排除 `@privileged` / `@resources`）、`MemoryDenyWriteExecute`、`MemoryMax=192M` 等。令牌文件为 `0640 root:tracewing`。上述加固项已在 Ubuntu 24.04 x86_64 实机验证可用。arm64 与非 systemd 发行版尚未做生产实测，见 `docs/roadmap.md`。

重复安装幂等：`/etc/tracewing/agent.env` 已存在且未指定 `--rotate-token` 时，只替换二进制并沿用原令牌，不把令牌再次打印到终端。首次安装或 `--rotate-token` 才会生成新令牌并打印一次。

家宽出口 IP 经常变化，按来源 IP 做云防火墙白名单往往维护不动。对公网开放 TCP+UDP 9527 可以接受（UDP 仅用于测速中的 UDP 项；只做线路检测可以只放 TCP），前提是理解：认证能阻止未持有令牌的人调用，但流量是明文。**能按来源 IP 限制就更好**，或用完即关。安装脚本不改防火墙或 sshd。

没有 `CAP_NET_RAW` 时，回程接口返回 501，客户端明确提示，不会假装探测成功。

## 开源与合规边界

- 许可证为 MIT（`LICENSE`）。
- 判定思路曾参考若干开源 traceroute 项目，但 `internal/route` 为独立重写，**不复制**那些项目或任何 GPL 项目的源代码；致谢与数据来源见 `NOTICE`。
- 本仓库是公开仓库：不得写入个人 IP、主机名、令牌、密钥或可识别的私人基础设施信息。示例地址只用 RFC 5737 文档段（如 `203.0.113.10`）和 `127.0.0.1`，以及公开资料中出现的前缀（如 `59.43.0.0/16`、`202.97.0.2`）。12 个探测目标的地址只保留在 `internal/route/targets.json`（运营商公开 DNS），不要把个人机器地址写进文档或代码。
