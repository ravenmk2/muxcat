# muxcat 总体架构

muxcat 是一个面向基础设施后端的统一命令行客户端：以内置 Connector 方式接入各类基础设施（数据库、缓存、消息队列、可观测性平台等），提供一致的连接管理、查询与结构化输出体验。本文是设计契约的落盘版，与代码不一致时以修改契约并同步本文为准。

## 三层模型

- **Connector（类型）**：一种基础设施后端的实现，如 `sqlite`。每个 connector 向 `internal/connector` 注册命令树和连接探测工厂，root 组装时遍历挂载为 `muxcat <name>` 子命令。
- **Instance（端点）**：一个具体的数据库端点，如某个 SQLite 文件路径。
- **Connection（会话，用户面缩写 `conn`）**：一条指向 instance 的使用配置（只读、超时等），是命令 `-c/--conn` 选择的对象。

## 配置

- 配置目录：`os.UserHomeDir()/.config/muxcat/`，全平台统一；环境变量 `MUXCAT_HOME` 覆盖。
- `config.json` 为主配置，`version` + `props` 两层；`props.defaults` 存 `output`/`color`/`timeout`/`limit` 等默认值。`config get/set` 的点路径对 config.json 隐式补 `props.` 前缀。
- 每个 connector 各自一个 JSON 文件（如 `sqlite.json`），`version` + `instances` / `connections` / `defaultConnection` 扁平结构。
- 添加、删除连接、切换默认连接和更新凭据时，保留 Schema 允许的自定义顶层字段及其中的整数精度。
- JSON 配置文件权限为 0600（Windows 上尽力而为），通过临时文件 + rename 原子写入，使用两空格缩进。主配置的读改写和密钥初始化共用配置目录中的 `.config.lock`，防止并发命令覆盖选择或生成多把文件密钥。
- 各 Connector 通过 `config.Store` 读取强类型模型。添加、删除、修改凭据和切换默认连接按文件独立加锁，交互完成后在锁内重读、复查、校验并原子写入。删除或修改凭据时如果目标连接或实例已被替换则中止，删除默认连接后按名称排序选择下一个。
- `config set` 校验写入后的完整文档，保留大整数精度。修改密钥来源必须使用 `config key` 子命令，整体替换 `props` 也不能改变来源。
- `muxcat config validate [file...]` 用 `go:embed` 进二进制的 JSON Schema（Draft 2020-12，`schema/` 目录）校验，无参时校验配置目录下全部已知文件。编译结果按文件类型在进程内复用。非空凭据需要符合 `enc:v1:` 的格式，实际解密由 `doctor` 验证。`props.defaults.timeout` 使用自定义格式 `positive-go-duration`，`config set` 和 `config validate` 均按 Go duration 校验正值。手工写入无效超时时，命令使用内置默认值，仍可用 `config set` 修复。失败时单个 JSON envelope 同时包含校验表格和错误。

## 新增连接

- 所有 Connector 的 `conn add <name>` 默认先校验本地参数，再用内存中的候选配置执行与 `conn test` 相同的检查。测试在写锁外进行，成功后才加锁复查名称并一次性保存实例、连接和默认项。首次添加或指定 `--set-default` 时才设置默认连接。
- 测试失败时保留错误码，不输出可能含凭据的服务端原文，不写入连接配置，也不切换默认连接。成功只输出新增结果，不额外输出测试结果。
- 离线配置可用 `--skip-test` 跳过本次连接测试。名称、必填项、参数格式和凭据加密要求仍然生效。此选项不写入配置，之后可用 `conn test <name>` 验证。
- 缺参触发的 TTY 表单会询问是否在保存前测试，默认选“是”。显式传入 `--skip-test` 或 `--skip-test=false` 时遵循参数并略过该问题。独立的 `muxcat tui` 只展示命令和选项，不运行测试。

## 批量连接测试

`muxcat conn test` 测试所有已配置的连接，包括非默认连接和添加时选择 `--skip-test` 的连接。该命令会访问远端服务。仅做离线检查时使用 `muxcat doctor`。

- `--connector redis` 只读取并测试指定类型，类型名以 `muxcat connector ls` 为准。未知类型、非正并发数和显式 `-c/--conn` 在探测前报错，退出码为 2。单条测试使用 `muxcat <connector> conn test <name>`。
- 每种类型读取一次配置，按 Schema 校验后生成只读快照。文件不存在时跳过，文件不可读或无效时记一条 `CONFIG_INVALID`，名称、实例和延迟留空。缺失实例等单条错误只影响对应连接。空配置正常返回空表。
- `--concurrency` 默认 4，设为 1 时串行。每条探测的超时依次取连接配置、`--timeout`、`props.defaults.timeout`、30 秒。计时从任务开始执行算起，不含排队时间。Ctrl+C 停止派发并取消在途探测，未完成的条目标为 `CANCELED`，计入失败。
- 各 Connector 复用单条测试的握手、认证和协议检查，只向汇总层提供状态。批量结果不显示端点、账号、凭据、服务端原文或驱动诊断。SQLite 文件以只读方式打开，缺失时即使配置了 `ensureDb` 也不建库。MQTT 使用随机临时客户端 ID，避免断开同 ID 的会话。
- 结果按类型、名称排序，列为 `connector, name, instance, status, latency_ms, detail`。成功为 `OK`，失败为错误码和固定说明。table 另显示统计与总耗时。JSON 的 `data` 包含 `columns`、`rows` 和 `summary`（`total`、`passed`、`failed`）。先按 `--failed-only` 筛选，再应用 `--limit` 和 `meta.truncated`，均不影响探测范围、统计和退出码。
- 任一失败通过 `RenderPartial` 返回结果。排序后第一个失败项决定顶层错误码和退出码，取消对应 `GENERAL`。例如 `muxcat conn test --failed-only --json` 即使返回非零退出码，仍可读取完整统计。

## 本地检查与交互

- `muxcat conn ls` 按类型和名称排序列出已配置的连接，仅输出类型、名称、实例引用、只读和默认标识。部分文件无效时返回其余结果和错误。
- `muxcat doctor` 离线检查主密钥、文件结构、默认连接、实例引用及凭据解密。不访问远端服务。没有凭据时可以不配置密钥。
- `muxcat connector describe <connector> --json` 提供叶子命令的路径、用法、简介和本地及继承的选项描述，不读取运行时参数值。
- `muxcat tui` 为只读终端浏览器，可查看本地连接和命令选项。非交互或 JSON 模式下直接返回错误。
- 交互表单使用 Huh v2 和 Bubble Tea v2。连接配置、凭据输入和操作确认统一通过 `cli.RunPrompt` 读取命令的 stdin、向 stderr 显示提示，保留 stdout 用于输出结果。只读 TUI 将浏览界面显示在 stdout。

## 安全

- 主密钥来源由 `config.json` 中的 `props.key.source` 决定。仅当字段缺失时，CI 可直接注入有效的 `MUXCAT_KEY` 使用加解密，读取密钥不会写入配置。配置损坏、来源为空、类型错误或值未知均返回 `CONFIG_INVALID`。

| 来源 | 读取与初始化 |
|---|---|
| `file` | 读取配置目录下的 `key`。首次选择时可创建 32 字节随机数据，以原始二进制保存。默认路径为 `~/.config/muxcat/key`，随 `MUXCAT_HOME` 移动。Linux 上新建目录权限为 0700，密钥文件为 0600。 |
| `keyring` | 从系统 keyring 的 `muxcat` / `master-key` 条目读取。首次选择时复用有效条目，条目缺失时生成随机密钥。 |
| `env` | 从 `MUXCAT_KEY` 读取，要求标准 Base64 编码，解码后恰好 32 字节。初始化仅验证变量并记录来源。 |

- `muxcat config key init [--source=file|keyring|env]` 在后端准备成功后记录来源。首次省略参数时，Linux 选 `file`，Windows 和 macOS 选 `keyring`。再次运行时沿用当前选择和密钥。已选来源不可用时返回 `KEY_UNAVAILABLE`，包括密钥丢失、不可读或格式无效。进程继承的 `MUXCAT_KEY` 不会覆盖已选的文件或 keyring。
- 已有凭据使用系统 keyring、配置尚无来源字段的用户，可运行 `muxcat config key init --source=keyring` 复用原条目。
- `muxcat config key unset-source` 仅删除来源字段，可重复执行。切换前先撤销，再初始化目标来源。原文件或 keyring 条目可在重选时复用。已有密文始终需要原来的 32 字节密钥，撤销和重选都不会重新加密凭据。
- `muxcat config key status --json` 的 `data.initialized` 表示是否已显式选择来源，`source` 表示本次解析到的来源。状态只包含已检查的信息。直接使用环境变量时可见 `initialized: false`、`source: "env"`、`env_set: true`、`env_valid: true`。文件和 keyring 的诊断字段分别为 `file_exists` / `file_valid` 和 `keychain_available` / `keychain_has_key`。来源不可用时，失败 envelope 可携带已检查的状态。
- `muxcat config key rotate --out <新目录>` 先读取和复查源配置，在内存中使用新生成的 32 字节密钥逐条重加密并解密校验。父目录必须存在，目标必须不存在。目标使用 file 来源，写入独立的 key、已注册 Connector 的配置及 config.json，不复制外部引用文件、锁或其他文件。原始配置、密钥及当前来源都保持不变。仅在导出成功后将 `MUXCAT_HOME` 指向新目录。回退时恢复原目录和原密钥来源。导出期间避免并发修改配置，中断后的不完整目录不能启用。
- 秘密加密：AES-256-GCM，随机 nonce，密文为 `enc:v1:` + base64(nonce|ciphertext)。秘密在内存中用 `[]byte` 持有。
- `--password` 类明文凭据参数保留但应 stderr 警告（后续 connector 适用；sqlite 无密码字段）。
- 支持密码认证的 Connector 提供 `conn set-passwd <name>`（别名 `passwd`）。Jenkins 提供 `conn set-token`，Elasticsearch 提供 `conn set-apikey`，EMQX 提供 `conn set-secret`。SQLite 无连接凭据。这些命令只更新指定连接的本地凭据，使用当前主密钥加密，无需旧凭据，不访问服务端。EMQX 的 `--api-key` 是公开标识，可与 API Secret 一起更新。
- TTY 默认掩码输入。非交互环境使用与 `conn add` 同名的输入参数（`--password`、`--token`、`--apikey`、`--api-secret`），或加 `-stdin` 后缀从管道或重定向文件读取单行。两种方式互斥。标准输入保留首尾空格，去除行尾换行符，拒绝多行。空凭据一律拒绝写入。

## 输出契约

- Envelope 固定形状：
  `{ok, data, meta:{connector, connection, elapsed_ms, truncated}, error:{code, message, hint?}}`。
  成功时省略 `error`，没有数据时省略 `data`，部分失败时两者可同时出现；`hint` 可选；query 类命令的 data 为 `columns`（带 type）+ `rows` 二维数组 + `row_count` + `rows_affected`（查询路径为 `0`，DML 路径为影响行数）。
- 输出模式：`--output auto|table|plain|tsv|markdown|md|json`，`--json` 为快捷方式且优先于一切；解析优先级 flag > `props.defaults.output` > auto；auto 时 TTY→table、非 TTY→plain。显式 `--output auto` 也能覆盖配置文件中的默认模式。
- `--output markdown`（简写 `md`，两者均可设为默认值）按记录纵向展示。每条记录以 `### Row 1` 等编号标题开头，按原列顺序列出 `- **字段名**: 值`，保留同名列。多行值放在缩进代码块中，空结果显示 `*No rows.*`。普通键值对象按键名排序，作为单条记录展示。裸值和消息沿用纯文本。Markdown 不着色，不按终端宽度截断。
- 表格结果使用 `--output tsv` 导出时，表头和数据采用相同的制表分隔格式。包含制表符、换行或双引号的字段用双引号包围，字段内的双引号写成两个双引号，与 SQL 的 `--stream tsv` 一致。
- Elasticsearch、OpenObserve、RabbitMQ 和 Jenkins 的 `request --json` 将 JSON 响应体嵌入 `data.body`，保留数值精度和字段顺序。非 UTF-8 响应体使用 Base64，并附带 `data.body_encoding = "base64"`。响应头中的 Cookie、Set-Cookie、授权头和 API key 会脱敏。`request` 的响应正文属于调用方主动请求的数据，包括非 2xx 响应，保留原始业务字段。调用方应妥善处理可能含敏感数据的响应。当前不保存或复用 Cookie 会话。
- 专用 HTTP 命令的错误消息、hint 和重试诊断会遮盖已知连接凭据、认证令牌和 Basic 编码值。写操作复用脱敏逻辑，不引入读取重试。登录、RabbitMQ 用户密码写入及带敏感参数的 Jenkins 构建失败时，不引用服务端错误正文。
- HTTP 命令从 `--file -` 或 `--sql-file -` 读取时单独检查标准输入。即使 stdout 重定向，stdin 仍是终端时也会拒绝读取。
- 裸值渲染：`Result.Value` 为单键 map 且标记 `Bare` 时，文本模式（plain/tsv/table/markdown）只输出值本身、不带 `key:` 标签（如 `redis get` 直接输出值），nil 值输出空行；JSON envelope 不受影响。
- SQLite 的两种驱动均用 `[]byte` 表示 BLOB，使用 `CellStyle.AllBytesBinary` 让扫描和渲染都按值识别二进制。MySQL 和 Postgres 仍按列类型判断。
- SQL 查询的 JSON 与 JSONL 用 `0x` 前缀的大写十六进制保留非 UTF-8 文本的原始字节。非有限浮点数以字符串 `"NaN"`、`"+Inf"`、`"-Inf"` 表示，有限浮点数仍输出 JSON 数值。日期时间字符串支持负年份和五位以上年份。
- 单元格格式化：文本模式（table/plain/tsv/markdown）经 `Result.CellStyle` 格式化单元格——这是 connector 的可选声明（opt-in）；未声明（nil）时为 legacy 默认：nil → 空串、`[]byte` → string、其余 `fmt.Sprint`、无类别着色。声明后按配置渲染：`NullText`（如 `NULL`）、`BinaryHex`（二进制类型列的 `[]byte` → `0x` 大写 hex，类型取自 `Result.ColumnTypes` 的 `DatabaseTypeName()`）、`DateLayout`/`TimeLayout`（`time.Time` 布局）、`Palette`（按类别着色）。table 模式总宽超过终端宽度时从最宽列压缩单元格（`…` 尾缀，列下限保护），plain/tsv/markdown/json 不截断。
- 降级：stdin/stdout 任一为管道视为非 TTY，auto 降级 plain 且**全局禁止交互**（缺必填参数直接报 `MISSING_ARGUMENT`，绝不等待输入）。
- 颜色由 `props.defaults.color`（auto|always|never）、`--no-color` 和 `NO_COLOR` 环境变量共同决定，非 TTY 强制无色。Lip Gloss v2 渲染样式前由调用方判断是否启用颜色，不修改全局颜色配置。开启颜色后，除 Markdown 外的文本模式按 `Result.Syntax` 选择 Chroma 语法高亮器（如 redis get 的 JSON 值），由 termenv 探测终端色彩能力和背景。
- degraded result（携带部分数据的失败）：命令可产出部分结果仍以错误结束（如 `etcd endpoint status` 部分 endpoint 失败）。实现：`cli.RenderPartial` —— 文本模式先正常渲染部分结果到 stdout、再返回错误由 stderr 输出 `Error:`/`Hint:`；JSON 模式不渲染，把 `Result.Payload()` 挂到 `*output.Error.Data`，root 的 exitError 将其写入 failure envelope 的 `data`（ok:false + data + error）。

- 命令执行前解析输出模式及全局限制，拒绝负数 `--limit` 和非正 `--timeout`。命令未知、选项解析或参数数量错误返回退出码 2，输出模式不受错误选项与 `--json` 的先后顺序影响。失败和成功共用输出模式，部分失败保留 `meta`。命令执行期间复用本次读取的默认值，修改输出默认值后按新值渲染。
- MySQL、Postgres 和 SQLite 的 `query` 共享结果扫描及 DML 输出。单条 `WITH` 语句按最外层操作和 `RETURNING` 子句判断是否返回结果集，流式参数校验和执行共用该判断。对有结果集的语句，可选 `--stream jsonl`（每行一个数组，按原列序保留同名列）或 `--stream tsv`（含表头，特殊字符按带引号的制表分隔格式转义）。流式输出遵循 `--limit`，没有 envelope，错误时可能已有部分输出。JSON 默认模式可显式用 `--output plain` 覆盖。
- Elasticsearch、OpenObserve、RabbitMQ、Jenkins、EMQX、Nacos 的 HTTP 响应体上限为 64 MiB。超限返回 `QUERY_ERROR`，不返回截断内容。收到响应头后读取正文超时仍返回 `TIMEOUT`（退出码 3）。涉及写入的请求需先核对服务端结果再决定是否重试。

## 退出码与错误码

退出码集中定义于 `internal/output`：

| 码 | 含义 |
|---|---|
| 0 | 成功 |
| 1 | 通用错误 |
| 2 | 用法与缺参 |
| 3 | 连接失败 |
| 4 | 认证失败 |
| 5 | 执行错误 |

错误码枚举：`MISSING_ARGUMENT`、`CONN_NOT_FOUND`、`CONFIG_INVALID`、`KEY_UNAVAILABLE`、`CONNECT_FAILED`、`AUTH_FAILED`、`TIMEOUT`、`QUERY_ERROR`、`READONLY_VIOLATION`、`UNSUPPORTED_OPERATION`、`CONNECTOR_UNKNOWN`、`UPGRADE_FAILED`。

Elasticsearch、OpenObserve、Jenkins、RabbitMQ、EMQX 和 Nacos 的专用 HTTP 读取命令在连接中断且尚未收到响应字节时，可在原超时预算内额外尝试一次。诊断记录连接名、总耗时、重试次数和可用的请求标识。重试成功的提示写入 stderr，JSON envelope 写入 stdout。写操作和原生 request 透传沿用各自的调用语义。

命令返回结构化 `*output.Error`，root 统一渲染（JSON 模式时 envelope 到 stdout，否则 stderr 输出 `Error:`/`Hint:` 行，TTY 下标签高亮——Error 红色加粗、Hint 蓝色，消息体不染色）并按错误码映射退出码。映射规则：缺参/用法类 → 2；连接类（含 `TIMEOUT`）→ 3；认证类 → 4；执行类（`QUERY_ERROR`、`READONLY_VIOLATION`、`UPGRADE_FAILED`）→ 5；其余 → 1。

## 工程约定

- module `github.com/ravenmk2/muxcat`；`CGO_ENABLED=0` 为构建/测试/发布基线。
- 版本注入：`-ldflags "-s -w -X main.version=<ver>"`，代码中 `var version = "dev"` 兜底；release 由 goreleaser 按 tag 构建。
- SQLite 双驱动：`modernc.org/sqlite`（纯 Go，`!cgo`）与 `mattn/go-sqlite3`（`cgo`）由 build constraint 自动切换；文件数据库按驱动分别设置 DSN，均开启外键约束并设置 5000 毫秒的锁等待超时。

## 帮助信息约定

目标：AI Agent（与人）无需额外文档，仅凭各级 `--help` 即可学会用法。分层约定：

- **root Long**：产品定位、三步上手（conn add → 数据命令 → `-c` 切换）、全局契约指引、安全承诺一句话。
- **全局契约**用 cobra additional help topic 承载（`internal/cli/topics.go`）：`muxcat help output`（envelope、输出模式、meta 字段）、`muxcat help errors`（错误形状、错误码、退出码）。新增全局契约优先加 topic，不塞进 root Long。
- **connector / 命令组 Long**：2-4 行简介 + 首连 quickstart + 该层特有规则（如 redis 的拦截策略）。
- **leaf 命令**：`Example` 必填（1-4 条完整调用，不带 `$` 提示符，可用 `#` 注释行）；语义不直观的命令再补 `Long`（如 redis scan 的单轮模式、exec 的拦截与透传）。
- 写作原则：help 写用法、docs 写设计，互不复制；help 文本统一英文。
- 强制：规约测试遍历命令树——每个命令 `Short` 非空、命令组 `Long` 非空、runnable leaf 有 `Example` 或 `Long`；新增命令漏写即测试失败。全量树（含全部 connector）的检查在 `cmd/muxcat` 的测试里（connector 经 main.go blank import 注册，测试内含 connector 挂载断言防空转）；`internal/cli` 的同名检查覆盖框架树。


## 目录结构与模块职责

```
muxcat/
├── cmd/muxcat/            # 程序入口：组装启动、blank import 注册 connector
├── internal/
│   ├── cli/               # cobra 命令树：root、config 组、connector 挂载、统一错误出口、渲染管线
│   ├── config/            # 配置目录解析、Load/Save（原子写）、点路径 Get/Set
│   ├── secret/            # 主密钥来源（file/keyring/env）、AES-256-GCM 加解密
│   ├── output/            # Renderer（json/tsv/table/plain/markdown）、envelope、TTY/颜色决策、退出码与错误码
│   ├── upgrade/           # 自更新：GitHub release 查询、带重试下载、checksum 校验、自替换（见 docs/upgrade.md）
│   └── connector/
│       ├── sqlutil/       # SQL 输入、扫描与流式输出
│       ├── httpclient/    # 限长读取和响应头处理
│       ├── registry.go    # connector 注册表
│       ├── amqp/          # AMQP connector（0.9.1 + 1.0 双协议，见 docs/connectors/amqp.md）
│       ├── elasticsearch/ # Elasticsearch connector（见 docs/connectors/elasticsearch.md）
│       ├── emqx/          # EMQX connector（5.x HTTP API，见 docs/connectors/emqx.md）
│       ├── etcd/          # etcd connector（见 docs/connectors/etcd.md）
│       ├── jenkins/       # Jenkins connector（见 docs/connectors/jenkins.md）
│       ├── mongodb/       # MongoDB connector（见 docs/connectors/mongodb.md）
│       ├── mqtt/          # MQTT connector（3.1.1 + 5.0 双协议，见 docs/connectors/mqtt.md）
│       ├── mysql/         # MySQL connector（见 docs/connectors/mysql.md）
│       ├── nacos/         # Nacos connector（见 docs/connectors/nacos.md）
│       ├── openobserve/   # OpenObserve connector（见 docs/connectors/openobserve.md）
│       ├── postgres/      # PostgreSQL connector（见 docs/connectors/postgres.md）
│       ├── rabbitmq/      # RabbitMQ connector（见 docs/connectors/rabbitmq.md）
│       ├── redis/         # Redis connector（见 docs/connectors/redis.md）
│       └── sqlite/        # SQLite connector（见 docs/connectors/sqlite.md）
├── schema/                # JSON Schema（go:embed）+ 校验实现
├── docs/                  # 设计文档
└── scripts/build.sh       # 本地多平台构建（--install 到 ~/.local/bin）
```
