# AI Agents 工作规范

muxcat 是一个面向基础设施后端的统一命令行客户端（Go CLI），以内置 Connector 方式接入各类基础设施（数据库、缓存、消息队列、可观测性平台等），提供一致的连接管理、查询与结构化输出（envelope）契约。

## 目录结构

```txt
muxcat/
├── cmd/muxcat/          # 程序入口，仅组装启动（var version = "dev"）
├── internal/            # 应用私有代码
│   ├── cli/             # cobra 命令树：root、config 组、connector 注册
│   ├── config/          # 配置读写、原子写、点路径 get/set、MUXCAT_HOME
│   ├── secret/          # file/keyring/env 主密钥、AES-256-GCM、enc:v1: blob
│   ├── output/          # Renderer、envelope、TTY/降级检测、退出码
│   ├── upgrade/         # 自更新：GitHub release 查询、带重试下载、checksum 校验、自替换
│   └── connector/       # connector 注册表及各 connector 实现
├── schema/              # JSON Schema（Draft 2020-12，go:embed）与校验实现
├── docs/                # 设计文档
└── scripts/             # 辅助脚本
```

## 文档索引

文档变化时同步更新

- docs/architecture.md：总体架构——三层模型、配置、安全、输出契约、帮助信息约定
- docs/upgrade.md：自更新设计——upgrade 命令、下载重试、平台自替换
- docs/connectors/：每个 connector 一份独立设计文档

## 帮助信息约定

**新增或修改命令时必须同步帮助信息**（详见 docs/architecture.md「帮助信息约定」）：每个命令 `Short` 非空；命令组要有 `Long`（简介 + quickstart）;runnable leaf 必须有 `Example`（1-4 条完整调用）；语义不直观再补 `Long`。命令树规约测试（`cmd/muxcat` 覆盖含全部 connector 的全量树，`internal/cli` 覆盖框架树）会强制此约定，漏写即失败。

## 安全规范

**所有功能禁止明文输出密码、密钥等凭据。** 任何输出通道（table/plain/tsv/json、stderr、错误消息、hint、日志）都不得回显明文凭据。具体要求：

- 连接凭据落盘仅允许 `enc:v1:` blob；解密后的明文只存在于内存，不得写入任何输出
- 主密钥读取遵循 `props.key.source`（`file` / `keyring` / `env`）。仅字段缺失时允许直接使用 `MUXCAT_KEY`。文件来源使用配置目录（默认 `~/.config/muxcat`，可用 `MUXCAT_HOME` 覆盖）的 `key`，保存恰好 32 个原始字节，Linux 上新建目录 0700、文件 0600。
- `config key init` 首次在 Linux 默认选择 file，在 Windows 和 macOS 默认选择 keyring。重复初始化复用密钥。切换前用 `config key unset-source` 撤销选择，保留原密钥与密文。新来源需提供同一把密钥才能继续解密旧凭据。`config key status` 与加解密共用解析逻辑。
- `conn ls` / `conn show` 等命令不回显密码字段
- `--password` 等明文 flag 仅作输入入口：打 stderr 警告后加密存储，不回显
- 连接串/DSN 内含解密后凭据，不得出现在错误消息或日志中
- 可能携带凭据的服务端配置/元信息（如 redis `CONFIG GET` 的 requirepass/masterauth）必须脱敏为 `***`；空值保持空，保留"是否已设置"的可判断性
- 新增 connector 或命令时，自查所有输出路径是否满足本条；测试应包含凭据不泄露的断言

### 仓库内容卫生

**提交进仓库的一切内容（代码、文档、测试、注释、帮助文本、提交信息）不得包含内部基础设施信息，开发/测试环境也不例外。**

- 禁内网标识：内网域名/主机名、内网 IP、内部环境地址；实测记录只写结论，不写实例地址
- 示例一律用保留值：`example.com` / `127.0.0.1` / `10.0.0.x` 段 / `guest` / `enc:v1:...` / `<key>`
- 示例凭据必须"一眼假"：禁止真实或看似真实的密钥形态（长 hex、JWT、证书片段），测试假值用 `s3cret`/`topsecret` 这类明显假名
- 提交前 grep 自查；review 与 AI agent 复核纳入本条

## 测试与提交前检查

新增或修改功能时同步更新测试，覆盖正常路径、失败路径和边界条件。修复缺陷时补充能复现问题的回归测试。涉及连接或凭据时，使用临时 `MUXCAT_HOME` 和本地模拟服务，检查 stdout、stderr 和错误信息均不泄露凭据。

**修改 Go 代码或测试后，提交前必须在仓库根目录逐项执行以下检查，包括 `golangci-lint run ./...`。** Go 版本以 `go.mod` 为准。使用 `.github/workflows/test.yml` 指定的 golangci-lint 版本（当前为 `v2.16.0`）和仓库的 `.golangci.yml` 配置。

| 检查项 | 环境 | 命令 |
|---|---|---|
| 静态检查与格式 | 使用 CI 指定版本 | `golangci-lint run ./...` |
| Go 静态分析 | `CGO_ENABLED=0` | `go vet ./...` |
| 全量测试 | `CGO_ENABLED=0` | `go test ./...` |
| 竞态检测 | `CGO_ENABLED=1` | `go test -race ./...` |

- 每项都要检查退出码。失败时修正并重跑，交付时逐项说明结果。环境受限时明确列出未执行的检查和原因。
- 修改平台相关代码或构建配置时，按 `.github/workflows/test.yml` 验证 macOS 的 `amd64` 和 `arm64` 交叉编译。
- 提交前复核差异并运行 `git diff --cached --check`。仅修改文档时，核对内容、命令和引用，可跳过 Go 检查。
