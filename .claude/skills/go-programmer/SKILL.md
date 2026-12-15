---
name: go-programmer
description: Write idiomatic Go code following Platform9 backend conventions. Use whenever editing, reviewing, or generating Go (`.go`) source — covers import grouping, error handling, structured logging, and table-driven testing patterns. Trigger on tasks like "write a Go function", "add error wrapping", "fix this Go test", "log this", "review this Go change", or any work inside a Go module.
---

# Go Programmer

Conventions for writing Go in Platform9 backend repositories. Follow these unless the surrounding file/package has a clearly established different convention — in which case, match the file and call it out.

Package choices (errors library, logger, assertion library, etc.) are **per-project**. Match what the module already uses; do not introduce a new dependency to satisfy these guidelines.

## Baseline references

- https://go.dev/wiki/CodeReviewComments
- https://go.dev/doc/effective_go

Use these for best practices when in doubt or when conflicting patterns are
seen — they aren't required reading for every task. The conventions below
already distill the parts that matter most; check the links only when a
situation isn't covered here.

## Imports

Group imports in sections separated by a single blank line, in this order:

1. Standard library
2. Third-party
3. Kubernetes (`k8s.io/...`, `sigs.k8s.io/...`) — only if this is a Kubernetes project
4. Internal (same module — usually shares the module's root import path)

Skip group 3 entirely for non-Kubernetes projects; do not leave an empty section.

Example (Kubernetes project):

```go
import (
	"context"
	"fmt"

	"github.com/google/uuid"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"example.com/project/internal/foo"
)
```

`goimports` will not produce these splits on its own; verify manually.

## Error handling

- Default to `fmt.Errorf("…: %w", err)` for wrapping. Use a project-specific wrapper only when the module already standardizes on one (e.g. `pkg/errors`) — don't introduce a new dependency.
- Use `%w` to wrap (preserves the error chain), `%v` only when you intentionally want to flatten. Mixing them up breaks `errors.Is`/`errors.As`.
- Inspect errors with `errors.Is(err, target)` for sentinel comparisons and `errors.As(err, &typedErr)` for typed extraction. Never use `==` on a possibly-wrapped error.
- Use `errors.New("…")` for static strings; reserve `fmt.Errorf` for cases that actually need formatting or wrapping.
- Error messages start lower-case and have no trailing punctuation (Go convention).
- Add **specific** context — the value, the operation, the identifier. Avoid generic "error doing X".
- Never log an error you are also returning. Pick one. Returning is preferred; the caller logs at the boundary.

Bad:

```go
if err != nil {
	logger.Error("error reading config", err)
	return err
}
```

Good:

```go
if err != nil {
	return fmt.Errorf("read config from %q: %w", path, err)
}
```

### Happy path on the left

Error cases return early; the non-error code stays at column 0. This is the single most consistent rule in idiomatic Go — failures handled and dispatched, success flows through unindented.

```go
v, err := load(path)
if err != nil {
	return fmt.Errorf("load %q: %w", path, err)
}
// use v at column 0
```

## Logging

- Use the logger the project already uses.
- Levels: info for normal flow events, warn for recoverable anomalies, error for failures the caller cannot handle.
- Prefer structured fields over formatting values into the message string.
- Do not log errors that are being returned (see above).

## Tests

- Use [`stretchr/testify`](https://github.com/stretchr/testify) for assertions. Match the project's existing helpers; don't mix styles within a file.
  - `require` — for assertions where continuing the test makes no sense (the equivalent of `t.Fatalf`). Use for setup, preconditions, error checks where a non-nil error invalidates everything that follows.
  - `assert` — for assertions where the test should continue and report every failure (the equivalent of `t.Errorf`). Use for independent property checks on the result.
- Never inline a function call inside an assertion. Assign the result first, then assert. This keeps failure messages readable and the call auditable on its own line.

Bad:

```go
require.NoError(t, r.Client.Get(ctx, key, obj))
```

Good:

```go
err := r.Client.Get(ctx, key, obj)
require.NoError(t, err)
```

- Never use raw boolean comparisons (`!=`, `==`) as assertion subjects. Use `assert.Equal`, `assert.NotEqual`, `assert.True`, or `assert.False` directly on the values being compared. This gives testify the actual values to print on failure.

Bad:

```go
wrote := rv1 != rv0
assert.Equal(t, wantWrite, wrote)
```

Good:

```go
if wantWrite {
    assert.NotEqual(t, rv0, rv1, "reconcile should have written")
} else {
    assert.Equal(t, rv0, rv1, "reconcile should not have written")
}
```

- Use table-driven tests when there are **multiple** cases sharing the same shape. For a single case, write it directly — a one-row table is noise.
- Call `t.Helper()` at the top of any test helper function so failures point to the caller, not into the helper.
- Use `t.Parallel()` for tests with no shared state. Run sub-tests in parallel by calling it inside `t.Run` too.
- Never `time.Sleep` to wait for async state. Use `require.Eventually` / `assert.Eventually` with a timeout and a tick interval.
- In tests, use `context.Background()` when the test owns the lifetime, or `t.Context()` (Go 1.24+) when available. Use `context.TODO()` only as a placeholder marking "I don't know which context goes here yet" — it flags a follow-up.

Table-driven template:

```go
testCases := []struct {
	name  string
	input string
	want  string
}{
	{
		name:  "descriptive name of test 1",
		input: "input of test 1",
		want:  "output of test 1",
	},
}

for _, tc := range testCases {
	t.Run(tc.name, func(t *testing.T) {
		got, err := funcBeingTested(tc.input)
		require.NoError(t, err)
		assert.Equal(t, tc.want, got)
	})
}
```

Table cases: a case struct with more than two fields goes on multiple lines, one field per line. Two fields may stay on one line.

Field names in struct literals are lower-case Go identifiers (`name`, `input`, `want`) — not quoted JSON-style keys.

## Comments

- Comment the **why**, not the **what**. Code already says what.
- Exported identifiers get a doc comment starting with the identifier name (standard Go convention).
- Declaration comments are full sentences. They begin with the name of the thing and end in a period, even when that seems redundant, so godoc renders well ([Code Review Comments](https://go.dev/wiki/CodeReviewComments#comment-sentences)).
- Don't address the user/reviewer in comments ("I changed this because…"). That belongs in the commit message or PR.
- State the rule the code enforces, and the reason when the reason is not obvious. Don't describe an absence ("no X exists yet"), the history, or how another component works.
- Name the thing. Write "the identity stored on the existing host", not "the old one" or "as above".
- Don't name a mechanism the code doesn't use. If the code only compares identities, say identity, not the certificate or the webhook that wrote it. Naming it leaks design into the comment and goes stale when that mechanism changes.
- Keep it to one or two short sentences. If it needs more, the code needs a clearer name or structure.

Before, in a validating webhook:

```go
case v1.Create:
	// No stored identity exists yet on create, so the name is compared, and
	// the object must carry the identity the stamping webhook wrote.
case v1.Update:
	// The stored identity names the certificate that created the host. The
	// requester controls the new object, so only the old one counts.
```

After:

```go
case v1.Create:
	// A new host is named after its identity, so the name must match the
	// identity of the requester.
case v1.Update:
	// The requester controls the new object, so authorize against the
	// identity stored on the existing host instead.
```

## Declaration placement

- Define a type's methods in the same file as the type.
- Define package-level errors, constants and vars at the top of the file where they belong. Do not scatter them through the file.

## One const block and one var block per file

Put all package-level constants of a file in one `const ( ... )` block, and all package-level variables in one `var ( ... )` block, at the top of the file after the imports. Do not scatter `const` or `var` declarations between functions, and do not split them over several blocks.

## Naming

- Use `any` instead of `interface{}` (post-Go 1.18).
- Avoid package-name stutter: `foo.Bar`, not `foo.FooBar`. Same for fields of nested structs.
- Short scopes get short names (`i`, `err`, `ctx`); package-level identifiers get descriptive names.

## Single-use helpers

Don't extract a function (or name a local variable) purely to give a single `if`/one-line-body an identity, when it's called from exactly one place and has no independent conceptual meaning. Inline it at the call site — the indirection costs a reader a jump without buying clarity or reuse.

Being single-use is not sufficient reason to inline, though. Keep a function separate when it's a coherent, independently meaningful unit: it has its own clear responsibility, non-trivial internal logic, or a natural unit-test boundary distinct from its caller — even with only one caller today. Rule of thumb: would a standalone unit test for this function tell you something a test of the caller wouldn't? If yes, keep it separate. If the only way to exercise it meaningfully is by driving the caller, that's a sign it should be inlined.

Bad:

```go
func hasMinLength(s string) bool {
	return len(s) >= 8
}

func hasDigit(s string) bool {
	for _, r := range s {
		if unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

func validatePassword(s string) error {
	if !hasMinLength(s) {
		return errors.New("password too short")
	}
	if !hasDigit(s) {
		return errors.New("password needs a digit")
	}
	return nil
}
```

Good:

```go
func validatePassword(s string) error {
	if len(s) < 8 {
		return errors.New("password too short")
	}
	if !strings.ContainsFunc(s, unicode.IsDigit) {
		return errors.New("password needs a digit")
	}
	return nil
}
```

`validatePassword` itself stays a separate function even though it may have only one caller: it has its own name, sequences multiple checks, and is independently testable without driving whatever calls it.

This applies to tests too: when consolidating table-driven tests, fold a deleted single-use helper's test cases into the surviving table instead of dropping coverage, and inline a single-use local variable at its one use site instead of naming it.

## No one-line wrapper functions

Do not write a function whose body only forwards to another call or returns one expression. Each wrapper adds a hop that a reader has to follow, and the call chain gets longer without adding logic. Call the target directly.

A small function is fine when it holds logic of its own and has more than one caller.

## Receivers

- Pick one receiver style per type — pointer or value, not both. Mixing leads to subtle bugs around interface satisfaction and copy semantics.
- Default to pointer receivers if the type has any mutating methods, holds a `sync.Mutex`, or is large enough that copying is wasteful. Value receivers are fine for small, immutable value types (e.g. `time.Time`-like).
- Receiver names are short (1-2 letters) and consistent across all methods of the same type.

## Defer discipline

- `defer f.Close()` silently discards the close error. For writers (files, gzip, network), check the close error explicitly — a write that buffered fine can still fail to flush.
- Don't `defer` inside a loop. The deferred call runs at function return, so the resource is held for the rest of the loop and the rest of the function. Pull the body into a helper that returns, then defer there.
- `defer foo(x)` evaluates `x` at the defer statement, not when the deferred call runs. If you need the current value at exit, capture it in a closure: `defer func() { foo(x) }()`.

## Concurrency

- Always check goroutine lifetime: who cancels it, when does it exit?
- Pass `context.Context` as the first parameter to functions that block, do I/O, or spawn goroutines.
- Never store a `context.Context` in a struct (per Code Review Comments).
- Anything with goroutines or shared state must pass `go test -race ./...` — see Verification.

## Style guide

### Indentation

Good:

```go
func doSomething(t *testing.T, rules []any, pairs []map[string]string) *Bar {
    // body
}
```

Bad:

```go
func doSomething(
    t *testing.T,
    rules []any,
    pairs []map[string]string
) *Bar {
    // body
}
```

This is not readable. Exception: Maybe split if the line length is longer than 150 chars.

### Struct literals

Always expand struct literals with 2 or more fields to one field per line.

Good:

```go
baristav1alpha1.Port{
    Name:              "http",
    PortMin:           80,
    PortMax:           80,
    Protocol:          "tcp",
    RemoteAddressPool: "0.0.0.0/0",
}
```

Bad:

```go
baristav1alpha1.Port{Name: "http", PortMin: 80, PortMax: 80, Protocol: "tcp", RemoteAddressPool: "0.0.0.0/0"}
```

Exception: table case literals follow the Tests rule (two fields may stay on one line).

Single-field struct literals may stay on one line when the context is trivial (e.g. `metav1.ObjectMeta{Name: "foo"}`).


## Verification before claiming done

Before declaring Go work complete, run from the module root:

```
go build ./...
go vet ./...
go test ./...
go test -race ./...   # required if the change touches goroutines or shared state
go mod tidy           # required if imports were added/removed
```

If a project has a `Makefile`, prefer its target (`make test`, `make lint`) so the agreed flags/lint config are used. Report the actual command and outcome — never claim success without running it.

## Go 1.26

Go 1.26 onwards you can do:

```
ptr := new(x)
```

Instead of:

```
import "k8s.io/utils/ptr"

ptr := ptr.To(x)
```

Only use new(x) if the project is already on Go 1.26 and later.
