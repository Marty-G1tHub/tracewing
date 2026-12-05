# 未验证项、已知局限与待办

本文只记录尚未完成或尚未在真实环境复核的事项，避免接手时把缺口当成已交付能力。已实现的机制见 `README.md`、`docs/how-it-works.md` 与 `docs/design-decisions.md`。

## 尚未在真实环境复核的项

1. `tracewing.exe` **尚未在真实 Windows 桌面环境运行验证**。目前只通过了交叉编译、`GOOS=windows go vet ./...`，以及在 Linux 上对内嵌前端做的无头测试（`internal/web/web_test.go` 等）。WebView2 启动、`--browser` 降级、非管理员 `IcmpSendEcho` 逐跳（含 `v0.2.0` 的 `n==0` TTL 超时兼容）、高 DPI 与窄窗布局、历史记录读写、离线 `report.html`，都还没有实机验收记录。
2. `v0.2.0` 发版前的本地构建与测试收尾：`winres/winres.json` 已更新为 `0.2.0.0`，正式发版前需在本地运行 `go-winres make --in winres/winres.json --arch amd64,arm64` 刷新 `rsrc_windows_*.syso`，执行 `gofmt -l .`、`go vet ./... && GOOS=windows go vet ./... && go test -race ./...` 与 `sh tests/netns_route.sh`，再打 `v0.2.0` tag 并运行 `scripts/release.sh 0.2.0`。
3. Linux agent 的 systemd 加固与安装脚本目前已在 Ubuntu 24.04 amd64 实机验证，**尚未**在 arm64 或非 systemd 发行版做生产实测。`install.sh` 在没有 systemd（或 `TRACEWING_PREFIX` 测试前缀模式）时只安装文件并打印手动运行命令，这条路径缺少生产环境记录。
4. `tests/netns_route.sh` 验证的是模拟骨干网下的原始套接字 ICMP 与判定逻辑（`agent → r1(59.43.0.1) → r2(202.97.0.2) → r3(12 个目标)`），并断言 12 条回程的逐跳地址与判定。它**未覆盖**公网路由器上各种限速、过滤或丢弃 ICMP 超时报文的边界。真实公网上个别跳 / 个别目标无回应是常见现象，结论应降为「无法确定」而不是当成程序出错。

## 已知局限与后续候选方向

1. **无界面 CLI 测速模式**：目前无界面只支持 `--route-check`（线路检测，可输出文本或 JSON）。尚未提供命令行版的 TCP / UDP 测速客户端（宽带测速、VPS 测速仍需桌面界面）。若要做，应复用现有 `internal/engine` 与 `internal/judge`，保持与 `summary.json` 字段兼容，并继续不把令牌写入数据目录。
2. **真实 Windows 桌面验收清单**（均未在真实环境复核，落地时应逐项记录）：
   - 已安装 WebView2 时独立窗口可启动，关窗即退出；
   - 无运行时或窗口创建失败时自动改用默认浏览器，并显示说明；`--browser`、`--no-browser` 行为符合 README；
   - 非管理员账号下 `IcmpSendEcho` 逐跳可用；
   - 高 DPI（清单为 per-monitor v2）与宽度小于 860px 的窄窗布局（侧栏图标化、`.fold-b` 横向滚动、历史返回后滚动位置正确）；
   - 数据目录中 `history.jsonl`、`runs/<id>/summary.json` 与离线 `report.html` 可读写、可再次打开。
3. **定期刷新前缀表**：`internal/route/prefixes.json` 来自 RIPEstat，运营商公告会变。应用 `python3 tools/genprefixes.py > internal/route/prefixes.json` 更新，检查手工条目 `59.43.0.0/16` 仍在，审查 diff 后再提交。刷新后部分历史路径的判定可能变化，这是预期行为（判定结果依赖前缀表版本，`prefix_version` 应一并保留）。
4. **发版归档规范**：每次正式发版在打 tag 后运行 `scripts/release.sh <版本>`，在 `releases/v<版本>/` 保留 `tracewing.exe`、`tracewing-linux-amd64`、`tracewing-linux-arm64`、`install.sh`、源码 zip 与 `SHA256SUMS`。该目录被 `.gitignore` 排除，不要提交进 Git，但本地应作为该版本的冻结副本留存，并与 GitHub Release 上的文件一致。发版时还需同步 `AGENTS.md`、`docs/deploy-agent.md`、`README.md` 中的版本与安装 URL，步骤见 `AGENTS.md`。
