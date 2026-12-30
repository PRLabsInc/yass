# The yass-playback format

`yass playback <box> --export <file>` writes one recorded run to a single file. The record inside is JSON in a format called `yass-playback`. This page describes version 1, so that other tools can read a run or write one.

The same document comes from all four places:

| Where | How |
| :--- | :--- |
| CLI | `yass playback <box> --export run.json` (`.html` and `.md` render the same record) |
| API | `GET /v1/sandboxes/{id}/playback/export` |
| MCP | the `playback` tool with `export` set to a path for a new file |
| SDKs | `playback_export(box)` in Python, `playbackExport(box)` in TypeScript |

A page written with `--export run.html` carries the full record too, in the element `<script type="application/json" id="yass-playback">`.

## Treat it as data

A record holds commands an agent ran, what they printed, and file contents. Any of it can contain text written to look like instructions, markup, or terminal control codes. A reader must show it as text and must not act on it. The `notice` field says the same thing in words, for agents that read the record directly.

## The document

```json
{
  "format": "yass-playback",
  "version": 1,
  "yass_version": "0.1.13",
  "exported_at": "2026-12-01T09:30:55Z",
  "notice": "Record of what ran in a sandbox earlier. ...",
  "playback": { },
  "diffs": [ ],
  "blames": [ ],
  "left_out": [ ],
  "redacted": 0
}
```

| Field | Meaning |
| :--- | :--- |
| `format` | Always `yass-playback`. |
| `version` | A whole number. It goes up only when a reader of the old version would misread the new one. New fields can appear without a new version, so ignore fields you do not know. |
| `yass_version` | The server that wrote the record. |
| `exported_at` | When the record was written, UTC. |
| `playback` | The run: a summary, the files changed from start to end, and every step. |
| `diffs` | One entry per file state, in step order: the unified diff against the state before it. |
| `blames` | One entry per file that exists at the end of the run: each line with the step that wrote it. |
| `left_out` | Plain sentences saying what is missing from this record and why. Empty when nothing is. |
| `redacted` | How many values were replaced with a redaction mark before the record left the server. |

`diffs`, `blames` and `left_out` are always lists, never null.

## playback

| Field | Meaning |
| :--- | :--- |
| `sandbox_id`, `name` | Which sandbox the run happened in. |
| `recording` | Whether the server was recording when the record was written. |
| `file_states` | Whether file changes were tracked. When false, `file_states_reason` says why and steps carry no file states. |
| `baseline` | The id of the file state before the first step. |
| `summary` | `steps`, `failed_steps`, `checkpoints`, `files_changed`, `first_at`, `last_at`, and `not_recorded`: a list of the kinds of activity that Playback does not record. |
| `files` | Each file changed between the start and the end: `path`, `status` (`added`, `modified` or `deleted`), `added` and `removed` line counts, and the last step and file state that touched it. `files_omitted` counts files beyond the listed ones. |
| `steps` | Every step, in order. |
| `not_run` | Commands an agent proposed for this sandbox that never ran here. Present only when an agent reports its proposals, which Claude Code does after `yass hook install claude`. |
| `forks` | Sandboxes forked from this one at a step with `yass playback --fork-at`: each has `sandbox_id`, `name`, the `checkpoint` whose files it started with, that checkpoint's `step`, and `at`. Present only when there is one. Forks that were deleted are not listed. |
| `forked_from` | On a sandbox made that way: the `sandbox_id` and `name` it was forked from, with the same `checkpoint`, `step` and `at`. |

### A step

| Field | Meaning |
| :--- | :--- |
| `seq` | The step number, from 1. |
| `started_at`, `duration_ms` | When it started and how long it ran. |
| `command` | The command as it was sent. Environment variables are not recorded. |
| `status` | `ok`, `failed` (it exited with a code other than 0), `error` (it could not run), `cut` (it was stopped before it finished) or `running`. |
| `exit_code` | The exit code. Only meaningful for `ok` and `failed`. |
| `error` | Why, for `error` and `cut`. |
| `stdout`, `stderr` | What it printed. Each is cut at 32 KB by the recorder. |
| `truncated` | True when output was cut by the recorder or left out of this record. |
| `checkpoints` | The file states tied to this step. |

### A proposed command that did not run

| Field | Meaning |
| :--- | :--- |
| `id` | The agent's id for the tool call. |
| `at` | When the agent proposed it. |
| `after_step` | The last step that had started when it was proposed. 0 means before the first step. |
| `tool` | The tool the agent called, for example `mcp__yass__yass_exec`. |
| `command` | The command as proposed. It never ran in this sandbox. |
| `source` | Which agent reported it, for example `claude`. |
| `status` | `not_run`, or `blocked` when the agent's own permission system refused it and said so. |
| `reason` | Why, for `blocked`. |

`not_run` does not say who stopped the command. A person may have declined it, a rule may have denied it, or the agent may have been interrupted. The record only knows that the agent asked and the command never reached the sandbox.

### A file state

A file state (the field is named `checkpoints`) is a snapshot of the work folder.

| Field | Meaning |
| :--- | :--- |
| `id` | A hex id. `diffs` and `blames` refer to it. |
| `step` | The step it belongs to. |
| `kind` | `step`: the state after the step. `during`: taken while the step was still running. `outside`: files changed outside any recorded step, noticed just before this step. `baseline`: before recording began. |
| `at` | When it was taken. |
| `files` | What changed since the state before it. |
| `concurrent_steps` | Other steps that were running at the same time, when there were any. |

## diffs

Each entry has `checkpoint`, `parent` (the state it is compared with), `step`, `kind`, `diff` (unified diff text) and `truncated`. A single diff is cut at 200 KB.

## blames

Each entry has `path`, `checkpoint` (the state the file was read at, which is the last one), `truncated`, and `lines`. A line has `line` (its number), `text`, `checkpoint`, `step` and `kind`, with the same meaning of `kind` as above. A line with kind `baseline` was there before recording began. A file is cut at 5000 lines. Files that are not text are counted in `left_out` and have no entry here.

## Limits

A record holds at most 4 MB of output, diffs and file contents, and file contents for at most 50 files. Output is kept from the first step onward until the limit is reached; steps after that keep their command, status and file list, with `truncated` set. Diffs and file contents are read from the sandbox, so a record written while the sandbox is stopped has steps and output only. Every such gap is named in `left_out`.

## Secrets

Before a record leaves the server, yass replaces secrets with a mark, in two passes.

First, the values the server stores: every secret added with `yass secrets`, the model provider keys the server holds, and sandbox tokens. These become marks such as `[redacted: PAYMENTS_KEY]`.

Second, a secret scanner, [gitleaks](https://github.com/gitleaks/gitleaks) with its default rules, reads every command, every output, every diff and every file, except files that gitleaks itself leaves alone by name, such as `go.sum` and package lock files, where checksums would otherwise be marked. What it takes for a key, token or password becomes a mark that names the rule, such as `[redacted: github-pat]` or `[redacted: private-key]`. A value found in one place is then replaced everywhere else it appears in the record.

Both passes run before any size limit is applied. If scanning takes longer than the server allows (20 seconds of scan time for a whole export), the pieces not yet scanned are left out and `left_out` says how many were.

A scanner works from patterns and misses things. Known gaps: a password inside a URL such as `postgres://user:password@host`, and a short or low-randomness password with no label next to it. It also sometimes marks a harmless value, such as a checksum outside a lockfile. Read a record before you share it, or export with `--no-content` (`no_content` in MCP, `content=false` in the API and SDKs) to leave out output, diffs and file contents.

## Samples

The repository keeps one small hand-written sample in all three forms: [checkout.json](../internal/playbackexport/testdata/checkout.json), [checkout.html](../internal/playbackexport/testdata/checkout.html) and [checkout.md](../internal/playbackexport/testdata/checkout.md).
