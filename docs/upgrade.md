# muxcat upgrade 自更新设计

`muxcat upgrade` 基于现有 GitHub Releases 发布链路（goreleaser）实现自更新：查询最新 release、下载对应平台资产、校验 SHA256、原子替换自身二进制。全部用标准库实现，不引入更新框架。

## 命令

```txt
muxcat upgrade                  # 检查并升级到最新 release
muxcat upgrade --check          # 只检查，不升级
muxcat upgrade --version 0.3.0  # 升级到指定版本（v 前缀可省）
muxcat upgrade --version v0.3.0 --check  # 检查该版本的校验清单是否包含当前平台
muxcat upgrade --attempts 5     # HEAD、API、每个资产各自最多尝试 5 次
```

复用全局 flag：`--yes`（跳过确认）、`--json`、`--no-color`。`--timeout` 语义在 upgrade 下特化：显式指定时生效；未指定时默认 **5 分钟**（查询向的 30s 全局默认值和 `props.defaults.timeout` 不适用于几十 MB 的资产下载），约束整个命令（含全部重试）。

`--attempts` 默认 **10**，包含首次请求和最多 9 次重试。HEAD 探测、API 兜底、校验清单下载、安装包下载各自独立计数。设为 1 可关闭重试，HEAD 失败后仍会尝试一次 API。各阶段使用带随机抖动的指数退避，初始上限 500 ms，逐次翻倍，最高 5 秒。查询遇到服务端指定的更长等待时间时遵循服务端要求。

## 流程

1. **解析（Resolve）**
   - 默认向 [GitHub 最新发布链接](https://github.com/ravenmk2/muxcat/releases/latest) 发送 `HEAD`。收到 `302` 后直接读取 `Location`，仅接受同源、同仓库的 `/ravenmk2/muxcat/releases/tag/vX.Y.Z`（绝对 URL 或以 `/` 开始的路径）。不跟随跳转，不解析 HTML，不消耗 REST API 配额。每次检查都重新查询。
   - HEAD 单次最多等待 5 秒，整个 HEAD 阶段（含退避）最多使用查询开始时剩余时间的一半。探测失败后回退到 `GET https://api.github.com/repos/ravenmk2/muxcat/releases/latest`，单次最多等待 10 秒，同样校验返回的 `tag_name`。
   - 两种查询都重试网络错误、单次超时、5xx、429 和有明确限流信息的 403。其他 4xx、无效跳转或非法版本号不重试。HEAD 遇到这些情况直接转 API，API 遇到则报错。
   - 限流时优先读取 `Retry-After`，额度耗尽时也可读取 `X-RateLimit-Reset`。API 限流但未提供恢复时间时至少等待 1 分钟。若剩余时间不足以等待下一次请求，HEAD 提前转 API，API 则直接返回错误和重试提示。
   - 仅 API 兜底请求使用环境变量 `GITHUB_TOKEN`（如已设置）。网页探测、校验清单和安装包下载都不携带此令牌。
   - 指定 `--version` 时跳过最新版本探测和 REST API，直接读取 `https://github.com/ravenmk2/muxcat/releases/download/v<ver>/checksums.txt`。版本号可带 `v` 前缀，可显式指定预发布版本。清单必须包含当前平台资产及格式合法的 SHA256 值。`--check` 到此为止，不下载二进制；实际安装时复用本次检查取得的校验值。
   - 版本判定：当前为 `dev`（本地构建）→ 可升级（「转正」）；与 latest 规范化后相等 → already up to date，exit 0（幂等）；当前版本高于 latest 且未指定 `--version` → 不降级，按 up to date 处理；显式 `--version` 指定旧版本 → 尊重用户意图，允许降级。
2. **确认**：TTY 且未 `--yes` 时用 huh Confirm 确认（**默认 Yes**，回车即确认）；非 TTY 且未 `--yes` 直接报 `UNSUPPORTED_OPERATION` + hint（`re-run with --yes`），绝不等待输入（与全局交互契约一致）。
3. **下载（Apply）**：最新版本在确认后先获取 `checksums.txt`，指定版本已有校验值。清单在内存中解析（上限 1 MiB）。安装包下载到系统临时目录，资产名为 `muxcat_{version}_{GOOS}_{GOARCH}.tar.gz`（Windows 为 `.zip`；资产名不带 v 前缀，下载 URL 的 tag 带 v 前缀）。清单和安装包固定使用解析出的同一 tag，均允许 GitHub 的下载跳转。
   - 下载遇到网络错误、连接停滞、5xx 或 429 时重试，其他 4xx 立即失败。
   - 停滞检测：单次尝试 30s 无任何数据流入（含等待响应头阶段）即中止该次尝试并判为可重试（`IdleTimeout`）；缓慢但持续有数据的下载不受影响，不会被中途掐断。
   - TTY 且非 JSON 模式时在 **stderr** 显示 Bubbles v2 进度条。仅在 table 模式且允许颜色时使用渐变，plain 和 tsv 模式下使用无色进度条。`Content-Length` 未知时显示已下载字节数。
4. **校验**：将安装包的 SHA256 与清单中对应条目（`<sha256>  <文件名>`）比对，不符报 `UPGRADE_FAILED`。
5. **解压**：按扩展名选择 tar.gz / zip，取出 `muxcat` / `muxcat.exe`，置 0755。
6. **自替换**：`os.Executable()` + `EvalSymlinks` 定位真实路径；先在目标目录探测可写性，不可写报 `UPGRADE_FAILED` + hint（换 `~/.local/bin` 或提权）。
   - **Unix**：目标目录写临时文件 → `chmod 0755` → `rename` 原子覆盖（无备份）。
   - **Windows**：运行中的 exe 不能覆盖但能 rename——当前 exe 改名 `<target>.old` → 写入新文件；失败时尽力还原。`.old` **保留为备份**并在结果中展示路径，下次升级通过校验并解压成功后，才在 Windows 替换阶段轮换旧备份。下载、校验或解压失败不会删除已有备份。Unix 不操作同名 `.old` 文件。
7. **输出**：成功走 envelope/RenderResult，data 为 `{from, to, asset, installed_to, backup}`（Unix 无备份时 `backup` 为空）；`--check` 输出 `{current, latest, update_available}`。

## TTY 彩色输出

TTY 且输出模式解析为 table（auto 默认）时，upgrade 走高亮渲染（配色复用 help 模板调色板：紫 `#7D56F4`、绿 `#04B575`、蓝 `#2D9CDB`，颜色决策走 `ResolveColor` 链，`--no-color`/`NO_COLOR`/非 TTY 自动降级）：

- `--check` 有新版：`muxcat <latest> is available (current: <current>)` + 命令提示。
- 确认后先输出 `upgrade:` / `package:` / `location:` 三行（stdout，无缩进），随后进度条（stderr），完成后 `✓ upgrade complete`；Windows 有备份时追加 `backup:` 行。
- plain/tsv/json 模式与非 TTY 严格保持标准契约输出，不含任何 ANSI。

## 错误码与退出码

| 场景 | 错误码 | 退出码 |
|---|---|---|
| 网络 / API 失败、下载重试耗尽 | `CONNECT_FAILED` | 3 |
| 下载/API 超时 | `TIMEOUT` | 3 |
| 非 TTY 未带 `--yes` | `UNSUPPORTED_OPERATION` | 2 |
| `--attempts` 或 `--version` 格式非法 | `CONFIG_INVALID` | 2 |
| release/资产缺失、校验失败、目录不可写、替换失败 | `UPGRADE_FAILED` | 5 |

`UPGRADE_FAILED` 为本次新增错误码（映射执行类退出码 5）。

## 安全边界

- 信任 GitHub 发布渠道（TLS + release 资产）+ `checksums.txt` 防下载损坏/投毒的一致性问题；cosign/minisign 签名校验为后续增量（需改 goreleaser 配置并内置公钥）。
- 临时文件一律落在系统临时目录，失败不污染现有二进制；替换前目标二进制不被修改。

## 明确不做（后续增量）

- 启动时后台自动检查更新
- `upgrade --rollback` 回滚（Windows 的 `.old` 天然是一份备份，但暂无命令面）
- 包管理器（brew/scoop/apt）安装检测
- 签名验签
