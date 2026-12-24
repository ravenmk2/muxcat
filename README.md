# muxcat

[![Test](https://github.com/ravenmk2/muxcat/actions/workflows/test.yml/badge.svg)](https://github.com/ravenmk2/muxcat/actions/workflows/test.yml)
[![Release](https://img.shields.io/github/v/release/ravenmk2/muxcat)](https://github.com/ravenmk2/muxcat/releases)
[![License](https://img.shields.io/github/license/ravenmk2/muxcat)](LICENSE)

*cat reads files. muxcat reads infrastructure.*

One command line for all your infrastructure. Databases, caches,
config centers, message queues, observability platforms — whatever
lives on the other end, you connect the same way, query the same way,
and read the same output.

- **One learning curve** — every connector shares the same connection
  management, query commands and output contract. Learn one, use them all.
- **For humans and machines** — type-aware, colorized tables in the
  terminal (NULLs, binaries and dates at a glance); a stable JSON
  envelope with semantic exit codes in a pipe.
- **Agent-ready** — structured output and self-correcting error hints
  make muxcat a natural tool for AI agents operating infrastructure.

## Connectors

✅ Available · 📋 Planned

| Connector | Status | Supported versions |
|---|---|---|
| MySQL | ✅ | 5.7+ / 8.x |
| Postgres | ✅ | 12+ |
| SQLite | ✅ | 3.x |
| Redis | ✅ | 6+ |
| MongoDB | ✅ | 6.x / 7.x / 8.x |
| Elasticsearch | ✅ | 7.x / 8.x / 9.x |
| Nacos | ✅ | 2.x / 3.x |
| etcd | ✅ | 3.x |
| RabbitMQ | ✅ | 3.8 ~ 4.x |
| AMQP | ✅ | 0.9.1 / 1.0 |
| EMQX | ✅ | 5.x (≤ 5.8.6) |
| MQTT | ✅ | 3.1.1 / 5.0 |
| OpenObserve | ✅ | 0.x / 1.0 |
| Jenkins | ✅ | 2.x LTS |

Design baselines, not hard limits — see `docs/connectors/` for
per-connector compatibility notes.

## Add a connection

```sh
muxcat redis conn add local --host 127.0.0.1 --set-default
muxcat redis conn add offline --host redis.example.com --skip-test
```

By default, `conn add` runs the same checks as `conn test` before saving.
A failed test leaves the configuration and default connection unchanged.
Use `--skip-test` to save offline. Local validation still applies.
The interactive form defaults to testing unless you explicitly skip it.
For SQLite, testing with `--ensure-db` can create the file during setup.

## Inspect local configuration

```sh
muxcat conn ls --json
muxcat doctor --json
muxcat connector describe redis --json
muxcat tui
```

The connection list omits endpoints and credentials. Doctor checks local
references and credential decryption offline. The interactive browser
shows connections and command flags without running backend commands.

## Test connections

```sh
muxcat conn test
muxcat conn test --connector redis --timeout 5s
muxcat conn test --concurrency 8 --failed-only --json
```

This contacts all configured services, including non-default connections.
Up to four checks run at once by default. Each connection's saved timeout
takes precedence over `--timeout`. Use `--concurrency 1` for sequential checks.
For a single connection, run `muxcat redis conn test local`.

The report is sorted by connector and name. Any failure returns a nonzero
exit code. JSON keeps the rows and `data.summary` even on failure.
`--failed-only` and `--limit` affect the displayed rows only. A damaged
configuration file counts as one failed check.

Batch checks open existing SQLite files read-only, even with `ensureDb`.
MQTT uses a fresh client ID to protect active sessions. If the broker
requires a specific ID, verify it with `muxcat mqtt conn test local`.

## Read wide results

Use `--output markdown` or `--output md` to list fields vertically under
a heading for each record. Multiline values appear in code blocks.

```sh
muxcat mysql query "SHOW CREATE TABLE users" --output md
muxcat o2 fields app_logs
muxcat o2 query "SELECT * FROM app_logs" --last 2h --limit 3 --output markdown
```

## Stream query results

MySQL, Postgres and SQLite support incremental output for result sets.

```sh
muxcat sqlite query "SELECT id, name FROM users" --stream jsonl --limit 0
muxcat postgres query "SELECT id FROM users" --stream tsv
```

JSONL writes an array per row in column order. TSV includes column names
and quotes fields when needed. Both respect the row limit, with zero
disabling it. Streams have no envelope and can be incomplete on failure.
Check the exit code. Use `--output plain` to override a JSON default.

## Update a saved credential

Choose the command for your connection and enter the new value at the
masked prompt. These commands update the encrypted credential in muxcat
without contacting the server or changing the default connection.

| Credential | Example | Script input |
|---|---|---|
| Password | `muxcat redis conn set-passwd local` | `--password-stdin` |
| Jenkins API token | `muxcat jenkins conn set-token local` | `--token-stdin` |
| Elasticsearch API key | `muxcat elasticsearch conn set-apikey local` | `--apikey-stdin` |
| EMQX API secret | `muxcat emqx conn set-secret local` | `--api-secret-stdin` |

All connectors with password authentication support `set-passwd`.
For EMQX, add `--api-key` to replace the public identifier along with
the secret. The dashboard login stays unchanged.

For scripts, pipe one non-empty line from a secret provider. For example,
if the script already has the password in `NEW_PASSWORD`, use

```sh
printf '%s' "$NEW_PASSWORD" | muxcat redis conn set-passwd local --password-stdin
```

Use `muxcat redis conn test local` to check the connection afterward.

## Rotate stored credentials

Run `muxcat config key rotate --out ./muxcat-new` with the original master
key available. The destination must be new and its parent must exist.
The command verifies each re-encrypted credential and exports registered
connector documents and global settings under a new file-backed key.
Keep both directories private. Referenced files such as certificates and
databases remain in place.

After a successful export, set `MUXCAT_HOME` to the new directory and run
`muxcat doctor`. Restore the prior setting and original key source to roll
back. Avoid editing connections during export.
