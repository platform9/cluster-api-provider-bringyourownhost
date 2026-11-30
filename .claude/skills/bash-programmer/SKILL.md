---
name: bash-programmer
description: Write reliable Bash scripts following Platform9 conventions. Use whenever creating, editing, or reviewing shell scripts (`.sh`, `.bash`) — covers structured output, progress logging, JSON/YAML parsing with jq/yq, shellcheck/shfmt verification, and avoiding clever tricks. Trigger on tasks like "write a bash script", "automate this with a shell script", "parse this JSON in bash", "review this script", or any work involving shell automation, log scraping, or batch processing.
---

# Bash Programmer

Conventions for writing Bash in Platform9 repositories. Bash is for glue and automation — keep it boring and verifiable. If a script is growing logic-heavy enough that these rules feel cramped, that's a signal to reach for Python or Go instead.

Match the surrounding project's conventions first. The rules below are the defaults when there is no established pattern.

## Output discipline

- **Prefer writing structured output to a JSON file** over dumping to stdout, especially for scripts whose output will be analyzed later or compared across runs. A file is greppable, diffable, and survives terminal scrollback.
- Keep stdout to **minimal progress indicators**: one line per significant action with a timestamp and what is being done. No fancy progress bars, spinners, or animated output — they break in CI logs and obscure real errors.
- Pick one log destination per script. If the script writes to a file, **flush after each command** rather than buffering until the end — a script that crashes halfway should still leave evidence of where it got to.

Wire stdout and stderr to the log file **once** at the top of the script rather than `tee`-ing every line:

```bash
exec > >(tee -a "$LOG_FILE") 2>&1

log() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*"; }
log "starting cluster scan"
```

Why: redirecting once at the top means every command's output reaches both the terminal and the log file automatically — including commands added later that forget their own redirect. Per-command `tee`/`>>` wrapping hides failures silently if a command is missed (this is what broke `dev/vcluster/manage.sh` before it switched to this pattern in commit 4dd5dee8).

Use `date -u +%FT%TZ`, not `date -Iseconds` — the latter is GNU-only and silently breaks on macOS/BSD.

The reader should be able to tell from a glance whether the script is alive, stuck, or done.

## Structure

- Target **Bash 4+** (`#!/usr/bin/env bash`). Associative arrays, `mapfile`/`readarray`, and `${var,,}` need it. macOS ships Bash 3.2 — if a script must run on stock macOS, say so explicitly and avoid Bash 4 features.
- Use a `main` function instead of top-level statements

- Set strict mode at the top of every script:

  ```bash
  #!/usr/bin/env bash
  set -Eeuo pipefail
  shopt -s nullglob
  ```

  `-E` propagates ERR traps into functions and subshells, `-e` exits on error, `-u` errors on unset variables, `-o pipefail` makes piped commands fail correctly, `nullglob` makes unmatched globs expand to nothing instead of the literal pattern.

  **Know `set -e`'s footguns.** It does **not** trigger inside `if`, `while`, `until` conditions, or in any command on the left of `&&`/`||`. `if some_function; then …` swallows every failure inside `some_function`. When you need a function to abort on the first error even when called from a conditional, structure the caller differently — don't rely on `-e` alone.
- Declare function-local variables with `local` (or `local -r` for read-only). Under `set -u`, leaking globals from a function is a silent correctness bug.
- Use `mktemp -d` for temp files/dirs and clean up with `trap`:

  ```bash
  tmpdir=$(mktemp -d)
  trap 'rm -rf "$tmpdir"' EXIT
  ```

  This is the idiomatic pattern, not a clever trick.
- Read lines safely with `while IFS= read -r line; do …; done < "$file"`. Plain `read line` mangles leading whitespace and backslashes.
- Check for a binary with `command -v foo >/dev/null` — not `which`, which is non-POSIX and unreliable.
- Quote every variable expansion (`"$var"`, not `$var`) unless you have a specific reason to want word-splitting.
- Prefer `[[ ... ]]` over `[ ... ]` — it has saner quoting rules and supports pattern matching.

### Skeleton

```bash
#!/usr/bin/env bash
set -Eeuo pipefail
shopt -s nullglob

LOG_FILE=${LOG_FILE:-/tmp/script.log}
exec > >(tee -a "$LOG_FILE") 2>&1

log() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*"; }

cleanup() { rm -rf "${tmpdir:-}"; }
trap cleanup EXIT

main() {
  local tmpdir
  tmpdir=$(mktemp -d)
  log "starting"
  # ...
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  main "$@"
fi
```

## Parsing JSON and YAML

- **Use `jq` for JSON, `yq` for YAML.** They are designed for this; they handle escaping, nesting, and edge cases correctly.
- **Python one-liners (`python3 -c 'import json...'`) are banned** for JSON/YAML parsing. They are unreadable, slow to start, and depend on whichever Python happens to be on PATH. The only exception is when `jq`/`yq` are genuinely unavailable in the target environment — and that should be called out in a comment.
- Avoid stitching `grep`/`sed`/`awk` together as a substitute for a real JSON/YAML parser — they work until a field contains a quote, a newline, or a Unicode character. For plain-text field extraction they're still the right call (see "awk and sed" below).

Good:

```bash
node_count=$(jq -r '.nodes | length' "$STATUS_FILE")
```

Bad:

```bash
node_count=$(grep -c '"name"' "$STATUS_FILE")
```

## awk and sed

`awk` and `sed` are well suited for simple, single-command field extraction from plain text — reach for them directly, don't avoid them for the sake of it. They're not meant for editing JSON, YAML, or structured logs in place; that's what `jq`/`yq` are for.

The thing to actually avoid is chaining several of them together (or with `grep`) into one sprawling pipeline to fake a non-trivial transformation (multi-line, conditional, stateful) — a small Python or Go script reads better than a pipeline like that a week later.

## Parameters and configuration

- **Do not add optional parameters by default.** Start with the smallest set of required arguments that make the script do its job. Add a flag only when a concrete second caller needs different behavior — never speculatively.
- Less configuration is better: fewer flags means fewer code paths, fewer combinations to test, and a predictable invocation that the reader can scan in one glance.
- Every optional flag is cognitive load — for the author, the reviewer, and the next person who has to debug it at 2am. `--verbose`, `--dry-run`, `--force`, `--output-format` are not free; justify each one.
- Prefer environment variables with sensible defaults (`FOO=${FOO:-default}`) over flag parsing when the value is rarely overridden. They stay out of the help text and out of the way.
- If you find yourself reaching for `getopts` or a hand-rolled `--long-flag` parser, that is a signal the script is doing too much. Split it or move it to Python/Go.

Why: left unchecked, an LLM asked to write a script tends to make it speculatively configurable — flags and optional args nobody asked for yet. Which flags a script actually needs is better left to a human's judgement call; without this rule, YAGNI flags accumulate fast.

## Reliability over cleverness

- Prefer dumber, reliable Bash over clever tricks. Process substitution and named pipes have a place, but only when the simpler form genuinely doesn't work. (`trap … EXIT` for cleanup is *not* a clever trick — it's the standard pattern; see Structure.)
- Fail loudly. A script that exits 0 after silently skipping its real work is worse than one that errors out.
- Avoid premature parallelism with `&` and `wait` unless the workload actually needs it — serial scripts are easier to debug and their failure mode is obvious.
- Don't hand-roll retry/backoff loops unless required. If they are required, cap the retries and log every attempt.

## Verification before claiming done

Run both before declaring a Bash script complete:

```bash
shellcheck path/to/script.sh
shfmt -i 2 -w path/to/script.sh   # 2-space indent, write in place
```

Fix every `shellcheck` warning or explicitly suppress it with a `# shellcheck disable=SCxxxx` comment and a one-line reason. Drive-by suppressions without a reason are not acceptable — the next reader has no way to tell whether the suppression is still valid.

If the project has a `Makefile` or pre-commit config that already wires up `shellcheck`/`shfmt`, use that target so flags stay consistent. Report the actual command and outcome — never claim success without running it.
