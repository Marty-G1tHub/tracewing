# AGENTS.md — 给 AI 代理的部署与使用说明

目标：帮用户在一台 Linux VPS 上部署迹翼 agent，并从用户电脑或本机检查去程 / 回程线路。本文件也是全新代理接手本仓库的入口。

## 冷启动接手顺序

只读本仓库即可接手；不要依赖任何未入库的本地目录或未提交改动。建议按这个顺序读：

1. `README.md`：产品定位、数据流向、仓库拓扑与职责边界、维护契约（接口、脱敏、测试、发版入口）。先建立全局图。
2. 本文件：部署、使用、结果解读、不可破坏边界、发版冻结步骤。
3. `docs/how-it-works.md`：为何必须在 VPS 侧测回程、判定规则表、探测实现与测试范围。
4. `docs/design-decisions.md`：端点与测速窗口、桌面界面、回程目标与前缀表、agent 安全等选型原因和研究结论。
5. `docs/roadmap.md`：尚未在真实环境复核的项、已知局限与后续方向；不要把未验证项写成已验证。
6. `docs/deploy-agent.md`：安装、放行端口、无 root 时的降级、升级 / 换令牌 / 卸载。
7. `SECURITY.md`、`NOTICE`、`LICENSE`：威胁模型、第三方来源与许可证。

随后按任务读代码，不要跳过职责边界：

- 入口：`main.go`（分发）、`signals_*.go`（退出信号）、`cli.go`（`--route-check`）、`window_windows.go`（WebView2）。
- 测量与判定：`internal/engine/`（只测量）、`internal/judge/`（纯函数统计 / 诊断）、`internal/route/`（探测、前缀表、判定）。
- agent：`internal/srv/`（鉴权、接口、限速；不判定、不接受任意目标）。
- 界面：`internal/ui/`（仅 `127.0.0.1`）、`internal/web/`（无构建步骤的静态文件与回归测试）。

当前版本号以 `internal/srv/auth.go` 的 `Version` 为准（现为 `0.2.0`）。

## 核心不可破坏边界

1. **无 CGO 单文件**：`CGO_ENABLED=0` 交叉编译出单一可执行文件；Windows 客户端不依赖外部运行时库（WebView2 运行时由系统提供，缺失时回退 `--browser`，不得改成需要 CGO 的方案）。
2. **本机界面只绑 `127.0.0.1`**：随机端口；首次用 `?k=` 一次性密钥种 HttpOnly / SameSite=Strict Cookie 后去掉查询参数；`Host` 必须是 `127.0.0.1:<端口>` 或 `localhost:<端口>`；写操作必须是 POST + JSON。
3. **agent 不接受任意探测目标**：只能探测 `internal/route/targets.json` 的固定目标和调用方 TCP 来源 IP（`target=client`，不信任任何请求头）；多余查询参数一律 400。见 `internal/srv/route.go` 与 `route_test.go`。
4. **线路判定只在客户端**：agent 只回传原始跳数据；规则在 `internal/route/classify.go`，升级判定不必同步升级已部署的 agent。
5. **协议 / CLI / 安装路径兼容**：`/v1/*`、`Authorization: TW <nonce> <proof>`、nonce 与 `HMAC-SHA256` 计算（`internal/srv/auth.go`）、UDP 报文头（`internal/srv/udp.go`）；CLI 参数名、`TRACEWING_TOKEN`、`--route-check` 退出码 `0 / 1 / 2` 与 JSON 字段；`install.sh` 的安装路径与环境变量（见 README「维护契约」）。握手会带回 `version` 字段，但**不强校验**客户端与 agent 版本号必须一致（见 `docs/design-decisions.md`）。
6. **仓库不含个人敏感信息**：不硬编码个人 IP、主机名、令牌或密钥；示例只用文档地址（如 `203.0.113.10`、`127.0.0.1`）以及公开协议里出现的前缀（如 `59.43.0.0/16`、`202.97.0.2`）。令牌只来自 `--token`、`TRACEWING_TOKEN` 或随机生成，且不得写入提交记录或公开渠道。
7. **不复制 GPL 代码**：`internal/route` 为独立实现，来源与致谢见 `NOTICE`。

## 部署（在 VPS 上，需要 root + systemd）
```sh
curl -fsSL https://github.com/Marty-G1tHub/tracewing/releases/download/v0.2.0/install.sh | sudo sh
```
- 幂等：重复运行会升级二进制并**沿用原令牌**；`--rotate-token` 换新令牌；`--port N`、`--bind IP`（IPv4）、`--no-route` 可选。
- 令牌只在**首次安装**时打印一次，请从命令输出里取出并交给用户；之后只在 `/etc/tracewing/agent.env`（仅 root 与 tracewing 用户可读）。**不要把令牌写进日志、提交记录或公开渠道。**
- 成功标志：命令退出码 0，且输出 “迹翼 agent … 已安装”。验证：`systemctl is-active tracewing`；`curl -s http://127.0.0.1:9527/v1/challenge`（应返回含 `nonce` 与 `version` 的 JSON；该接口无需令牌）。
- 失败时：sha256 校验失败 → 不要绕过，报告给用户；`journalctl -u tracewing -n 50` 看服务日志；没有 systemd 的系统脚本只安装文件并打印手动运行命令。
- 不要替用户改云防火墙 / 安全组；告诉用户放行 TCP+UDP 9527。对公网开放可以接受（家宽 IP 常变；HMAC 挑战应答，令牌不上网），能按来源 IP 限制更好。
- 卸载：`sudo sh install.sh uninstall`（删除服务、二进制、令牌、用户）。

## 使用
- 桌面：Windows 上运行 `tracewing.exe` → 线路检测 → 填 `VPS_IP:9527` 与令牌。
- 无界面（脚本/AI）：
  ```sh
  TRACEWING_TOKEN=<令牌> tracewing --route-check VPS_IP:9527 --json
  ```
  退出码：0 正常；1 出错（连不上/令牌错）；2 有结果但部分探测失败。JSON 字段：`outbound`（去程）、`return[]`（12 条回程，各含 `id,label,trace.hops[],verdict{code,label,confidence,evidence[],as_path[],reached}`）、`client_return`（回到调用方出口 IP，同结构）、`headlines[]`、`notes[]`、`prefix_version`。
- 令牌优先用环境变量，不要放进命令行参数（会出现在进程列表里）。

## 解读结果时请注意
- `confidence`：`sure` 表示证据明确；`mixed` 表示证据矛盾或不典型（如 CN2 去程末段混有 163 骨干）；`unknown` 表示没有可识别的骨干地址或探测不完整——**不要把 unknown 当成“线路差”**。
- CN2 GIA / GT 的区分是经验规则，不是运营商标注。必须把 `evidence` 一并转述给用户。
- 本机有 TUN / Fake-IP 时去程不可信（`notes` 里有 `TUN`）；回程 12 条不受影响。`client_return`（回到调用方出口 IP）测的是代理出口，可能无法确定。
- 回程目标是各地运营商的公开 DNS，不等于用户要访问的某个网站。

## 完整发版与版本冻结流程

每个正式版本必须把下面这些地方改成同一个版本号，再打 tag、出产物并冻结归档。

1. 同步修改：
   - `internal/srv/auth.go` 的 `Version`（权威版本号，`scripts/release.sh` 会检查）；
   - `winres/winres.json` 的四段版本号（`file_version` / `product_version` / 清单 `identity.version` 为 `x.y.z.0`，`ProductVersion` 为 `x.y.z`），然后运行 `go-winres make --in winres/winres.json --arch amd64,arm64` 重新生成 `rsrc_windows_amd64.syso` 与 `rsrc_windows_arm64.syso`；
   - `install.sh` 默认 `TRACEWING_VERSION`（`VERSION="${TRACEWING_VERSION:-v<版本>}"`，`scripts/release.sh` 会检查）；
   - 本文件、`docs/deploy-agent.md`、`README.md` 里的安装 URL 与版本表述。
2. 提交上述改动后，打 annotated 或轻量 tag `v<版本>`（工作区应干净）。
3. 运行 `scripts/release.sh <版本>`：再检查版本号与 `gofmt` / `go vet` / `go test`，交叉编译 Windows amd64 与 Linux amd64/arm64，复制 `install.sh`，打源码 zip，在 `releases/v<版本>/` 写入二进制、源码包与 `SHA256SUMS`。该脚本**不上传**；`releases/` 与 `dist/` 被 `.gitignore` 排除，不要把产物提交进 Git。
4. 将 `releases/v<版本>/` 整目录作为该版本的冻结归档保留（二进制、`install.sh`、源码 zip、`SHA256SUMS` 一并留存），再按需要把同一组文件发布到 GitHub Release。
5. 前缀表刷新是独立步骤，不是每次发版的必做项：`python3 tools/genprefixes.py > internal/route/prefixes.json`，改动需单独审查后提交。

## 开发
```sh
gofmt -l .                                  # 输出应为空
go vet ./... && GOOS=windows go vet ./... && go test ./...
sh tests/netns_route.sh <linux 二进制>     # 需要 unshare/ip（Linux），无需真 root
```
约束：agent 的接口**不得**接受任意目标地址（见 `internal/srv/route.go` 顶部注释与 `route_test.go`）；判定规则只放在客户端（`internal/route/classify.go`）；不得复制 GPL 项目的代码（见 NOTICE）；更新前缀表用 `python3 tools/genprefixes.py > internal/route/prefixes.json`。前端文案与窄窗布局的回归测试在 `internal/web/web_test.go`。未验证项与待办见 `docs/roadmap.md`。
