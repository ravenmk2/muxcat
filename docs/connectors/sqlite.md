# sqlite connector

SQLite 是 muxcat 的首个 connector，也是后续 connector 设计文档的范例格式。

## 配置模型（sqlite.json）

```json
{
  "version": 1,
  "instances": {
    "local": { "path": "./test.db", "ensureDb": true }
  },
  "connections": {
    "local": { "instance": "local", "readonly": false, "timeout": "5s" }
  },
  "defaultConnection": "local"
}
```

- `instances`：名字 → `{path, ensureDb?}`。path 支持 `~` 展开。sqlite 无密码字段。
  `ensureDb` 为 true 时允许首次使用时创建不存在的数据库文件（见「隐式建库防护」）。
- `connections`：名字 → `{instance, readonly?, timeout?}`；`timeout` 为 Go duration 字符串（如 `5s`），覆盖全局 `--timeout`。
- `defaultConnection`：缺省连接名；`-c/--conn` 未指定时使用，两者皆无报 `CONN_NOT_FOUND`。
- `conn add <name>` 同名创建 instance 与 connection。如果同名 instance 仍被其他连接引用，命令返回 `CONFIG_INVALID`，保留原数据库路径和默认连接。请改用其他名称。
- `conn rm` 删除连接时，仅在最后一个引用移除后删除对应 instance。删除默认连接后按名字排序取第一个为新默认。

## 命令

| 命令 | 说明 |
|---|---|
| `sqlite conn add <name> --path <file> [--readonly] [--timeout 5s] [--ensure-db] [--set-default] [--skip-test]` | 默认通过 `conn test` 后才保存，`--skip-test` 仅跳过连接测试。非 TTY 缺 `--path` 报 `MISSING_ARGUMENT`；TTY 缺参走 huh 表单补全（路径 + 只读确认）。无默认连接时自动设为默认。`--timeout` 校验为合法 duration 且 > 0，非法报 `CONFIG_INVALID` |
| `sqlite conn ls` | 列出连接（name / path / readonly / default 标记）；instance 引用断裂时 path 显示 `<broken instance: NAME>` |
| `sqlite conn show <name>` | 连接详情（含 `ensureDb`） |
| `sqlite conn rm <name> [--yes]` | 删除连接；非 TTY 必须 `--yes`，TTY 弹确认 |
| `sqlite conn default <name>` | 设为默认连接 |
| `sqlite conn test <name>` | 打开并读取 `PRAGMA schema_version`，可识别非 SQLite 文件，返回延迟（`latency_ms` 与 meta.elapsed_ms） |
| `sqlite query [-c NAME] "SQL" [--limit N] [--stream jsonl\|tsv]` | 执行 SQL |
| `sqlite tables [-c NAME]` | 列出 `sqlite_master` 中的表与视图（排除以 `sqlite_` 开头的内部对象） |
| `sqlite schema [-c NAME] [table]` | 无参输出全库 DDL，有参输出单表 DDL；对象不存在报 `QUERY_ERROR` |
| `sqlite describe [-c NAME] <table>` | 表/视图的列定义（`pragma_table_xinfo`，参数绑定），按列序输出 `cid, name, type, notnull, default, pk, hidden`。末列 0 表示普通列，1 表示虚表隐藏列，2 和 3 分别表示虚拟和存储生成列。对象不存在报 `QUERY_ERROR` |
| `sqlite status [-c NAME]` | 数据库状态：version、journal_mode、page_size/page_count、freelist_count、size_bytes（= page_size × page_count）、file_size_bytes、wal（`<file>-wal` 是否存在）；`:memory:` 连接省略文件项。table 两列固定顺序，JSON 为 `{"metrics": {...}}` |

### query 流式输出

结果集可用 `--stream jsonl` 按列序逐行输出数组，或用 `--stream tsv` 输出表头及逐行数据，含特殊字符的字段使用引号转义。两者都遵循 `--limit`，不缓存完整结果，不输出 envelope。需要完整导出时指定 `--limit 0`，并检查退出码，执行失败时可能已经输出部分行。JSON 默认模式可用 `--output plain` 覆盖。详见 [统一输出契约](../architecture.md#输出契约)。

### query 的 data 形状

```json
{
  "columns": [{ "name": "id", "type": "INTEGER" }, { "name": "name", "type": "TEXT" }],
  "rows": [[1, "a"]],
  "row_count": 1,
  "rows_affected": 0
}
```

- 分流时跳过前导空白、左括号和注释。以 `SELECT/PRAGMA/EXPLAIN/VALUES/TABLE` 开头的语句返回结果集，带 `RETURNING` 的 `INSERT/REPLACE/UPDATE/DELETE` 也返回结果集。判断时跳过引号内的内容与注释。其余语句走 Exec 路径，返回 `rows_affected`。
- 驱动解析出的时间戳在文本和 TSV 输出中保留最多 9 位小数和时区偏移（UTC 显示为 `Z`）。JSON 和 JSONL 使用 RFC 3339 格式。
- 单条 `WITH` 语句按最外层操作分流。例如 `WITH … SELECT` 返回结果集，`WITH … UPDATE` 和 `WITH … DELETE` 默认报告影响行数。最外层有 `RETURNING` 时仍返回结果集。没有结果集的写操作会在执行前拒绝 `--stream`。
- 结果行数超过 `--limit`（默认 1000）时截断并置 `meta.truncated: true`（多读一行判断）；`--limit 0` 表示不截断。
- envelope 的 `meta.connector` 恒为 `sqlite`，`meta.connection` 为实际连接名。
- SQLite 按每个值的实际类型区分 TEXT 和 BLOB，适用于表达式和同一列中混合存储的值。普通输出和流式输出都将 BLOB 编码为带 `0x` 前缀的大写十六进制字符串，空 BLOB 显示为 `0x`。空文本仍为空字符串，NULL 在文本模式显示为 `NULL`，在 JSON 和 JSONL 中为 `null`。

## 多语句与事务

`sqlite query` 允许在同一个 SQL 参数中用分号分隔多条语句。客户端将整段 SQL 一次交给驱动，只输出一份结果。需要每条语句的结果时，请分别调用。

- `SELECT 1; SELECT 2` 只返回第二个结果集，即 `[[2]]`。
- 连续两条 `INSERT` 各插入一行时，两行都会写入，`rows_affected` 为 1。它是驱动报告的值，不会累计整批写入。
- 混合读写时，客户端按开头的语句选择输出路径。以 `WITH` 开头的多语句沿用查询路径。例如 `INSERT INTO tasks(id) VALUES (1); SELECT id FROM tasks` 走 Exec 路径，不显示末尾的查询结果。

每次调用独立打开连接，默认不会为整批语句开启事务。后续语句失败时，之前已提交的写入会保留。需要整批提交时，把 `BEGIN`、写入语句和 `COMMIT` 放在同一次调用中。事务不能跨调用延续。

```sh
muxcat sqlite query "BEGIN; INSERT INTO tasks(id) VALUES (1); INSERT INTO tasks(id) VALUES (2); COMMIT;"
```

## readonly 实现

双层防护（与 mysql/postgres 同一定位：客户端 guard 是防手滑层，服务端约束是硬边界）：

1. 客户端 guard：readonly 连接在打开文件前用首关键词白名单（`SELECT/PRAGMA/WITH/EXPLAIN/VALUES/TABLE`）拦截写语句，直接报 `READONLY_VIOLATION`（退出码 5），hint 指向改用可写连接。
2. 服务端约束：readonly 连接在 DSN 上附加 `mode=ro`，由 SQLite 自身拒绝写操作；guard 放行的可写变体（如写 PRAGMA、CTE 写语句）在此层被拒，错误信息含 `readonly` / `read-only` 的失败同样归类为 `READONLY_VIOLATION`。

## 隐式建库防护（ensureDb）

跨类型批量测试 `muxcat conn test` 以 `mode=ro` 打开文件。即使设置了 `ensureDb`，文件缺失时也返回 `CONNECT_FAILED`，不会创建数据库。`:memory:` 仍可正常测试。需要按原配置建库时使用 `muxcat sqlite conn test <name>`。

SQLite 原生行为是打开不存在的文件时静默创建空库，路径打错字就会留下一个意外的新文件。muxcat 默认禁止：

- `conn add`：path 非 `:memory:` 且文件不存在时，未带 `--ensure-db` 报 `CONFIG_INVALID`（hint: "pass --ensure-db to create it on first use"）。
- 可写连接带 `--ensure-db` 时，默认测试会创建缺失的数据库文件。加上 `--skip-test` 可推迟到第一次打开时创建。跳过测试仍会检查未带 `--ensure-db` 的路径是否存在。
- 打开时：非 readonly 连接 + `ensureDb` 未设置 + 文件不存在 → `CONNECT_FAILED`，杜绝手改配置或文件被删后的静默重建。
- readonly 连接靠 `mode=ro` 天然报错，不受此开关影响；`:memory:` 始终豁免。

## 双驱动切换

- `driver_cgo.go`（`//go:build cgo`）：`github.com/mattn/go-sqlite3`，driverName `sqlite3`。
- `driver_nocgo.go`（`//go:build !cgo`）：`modernc.org/sqlite`，driverName `sqlite`。
- 业务代码统一 `sql.Open(driverName, dsn)`，对驱动无感知；CI 与 release 固定 `CGO_ENABLED=0`（纯 Go 路径），CGO 路径由本地开发覆盖。
- 文件数据库启用外键约束，锁等待超时为 5000 毫秒。纯 Go 驱动使用 `_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)`，CGO 驱动使用 `_busy_timeout=5000&_foreign_keys=on`。readonly 追加 `&mode=ro`。`:memory:` 原样传递（测试用）。
- 路径拼入 DSN 前转义 `%`、`?`、`#`，含特殊字符的文件名可用。

## 已知限制

- 无法识别外层操作的 `WITH` 仍按查询处理。
- 单连接串行执行，每次调用只输出一份结果。
