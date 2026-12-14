---
name: go-unittest-writer
description: "Comprehensive guide for writing unit, integration, and E2E tests in Go projects using testify, controller-runtime fake clients, and envtest. Covers testing patterns for Kubernetes controllers, reconcilers, webhooks, table-driven tests, mocks, async operations, and sandbox environments. Includes Go testing best practices, assertions with require/assert, test fixtures, cleanup patterns, and running tests with race detector. Triggers on: write tests, add tests, create tests, unit test, integration test, E2E test, test coverage, testing pattern, test reconciler, test controller, test webhook, table-driven test, mock pattern, envtest, fake client, sandbox testing, testify, test assertions, test fixtures."
---

# Writing Tests in Go

## Purpose

Provides comprehensive guidance for writing unit, integration, and E2E tests in Go projects, specifically for Kubernetes controllers and operators. Based on established patterns from cloud-extensions repository.

## When to Use This Skill

Activate this skill when:
- Writing new tests for controllers, reconcilers, or webhooks
- Adding test coverage to existing code
- Creating table-driven tests for multiple scenarios
- Testing async operations or Kubernetes resources
- Setting up integration tests with fake clients or envtest
- Implementing mock patterns for external dependencies
- Writing E2E tests for full system validation
- Improving test assertions and fixtures

## Test Framework — Mandatory Rule

**Always use vanilla Go tests (`testing.T` + testify). Never use Ginkgo/Gomega.**

Even if the package already has a Ginkgo suite (`RunSpecs`, `Describe`, `It`, `Expect`), add new tests as plain `func TestXxx(t *testing.T)` functions. They coexist fine with a Ginkgo suite runner.

Banned: `github.com/onsi/ginkgo`, `github.com/onsi/gomega`, `Describe`, `It`, `Expect`, `BeNil`, `HaveOccurred`, etc.

## Coverage Floor — Mandatory Rule

A plan's test list is a floor, not a ceiling. Before a code task is done:

- Every function or helper introduced during implementation has a direct unit test, even if the plan never named it.
- Every risk the plan marks as mitigated (for example "Step N guards against this") has a regression test asserting the mitigation holds.
- A no-op guard must be tested to NOT act.

## Testing Stack

```go
import (
    "testing"
    "github.com/stretchr/testify/require"
    "github.com/stretchr/testify/assert"
    "sigs.k8s.io/controller-runtime/pkg/client/fake"
    "sigs.k8s.io/controller-runtime/pkg/envtest"
)
```

**Core Libraries:**
- **testify/require** - Assertions that stop test on failure
- **testify/assert** - Assertions that continue on failure
- **fake clients** - Lightweight Kubernetes client mocks
- **envtest** - Real Kubernetes API server for integration tests

## Quick Reference: Test Type Selection

| Test Type | When to Use | Tools |
|-----------|-------------|-------|
| **Unit** | Pure functions, single component | testify |
| **Integration (Fake)** | Controllers, light integration | fake.NewClientBuilder() |
| **Integration (Envtest)** | Full reconciliation loops | envtest.Environment |
| **E2E** | End-to-end system validation | kubectl, real clusters |

## Common Test Patterns

### 1. Unit Test Pattern

Test pure functions with no external dependencies.

```go
func TestBuildSpec(t *testing.T) {
    // Setup: Create test fixtures
    input := &MyResource{
        Name: "test",
        Spec: MySpec{Replicas: 3},
    }

    // Execute: Call function under test
    result := BuildSpec(input)

    // Verify: Assert outcomes
    require.Equal(t, "test", result.Name)
    require.Equal(t, 3, result.Replicas)
}
```

**Key Points:**
- Simple setup → execute → verify structure
- No mocks needed for pure functions
- Use `require` for critical assertions

### 2. Table-Driven Test Pattern

Test multiple scenarios efficiently.

```go
func TestValidation(t *testing.T) {
    testCases := []struct {
        name    string
        input   string
        want    string
        wantErr bool
    }{
        {
            name:    "valid input",
            input:   "valid",
            want:    "VALID",
            wantErr: false,
        },
        {
            name:    "empty input",
            input:   "",
            wantErr: true,
        },
    }

    for _, tc := range testCases {
        t.Run(tc.name, func(t *testing.T) {
            got, err := Validate(tc.input)

            if tc.wantErr {
                require.Error(t, err)
                return
            }

            require.NoError(t, err)
            assert.Equal(t, tc.want, got)
        })
    }
}
```

**Key Points:**
- Use struct slices for test cases
- Name each test case descriptively (see Test names)
- Always set `wantErr: false` explicitly, even though it is the default. It makes the case readable.
- Struct literals with more than two fields go on separate lines, one field per line. One or two fields may stay on one line. See "Struct literals: more than two fields go on separate lines" below.

  Bad: three fields and a nested struct on one line.

  ```go
  {name: "403 then success", first: proxyReply{status: 403, body: "forbidden"}, wantErr: true},
  ```

  Good: one field per line, including the nested struct.

  ```go
  {
      name: "403 then success",
      first: proxyReply{
          status: 403,
          body:   "forbidden",
      },
      wantErr: true,
  },
  ```
- Keep the test body free of conditional logic. Prefer a few `t.Run` groups (happy, error, special) over one loop body with switch or if branches.
- Use `t.Run()` for subtests
- Test both success and error paths
- Define helper closures inside the test function when they are only used by that test
- Keep helper functions minimal: if a parameter uses its zero/default value in most test cases, omit that parameter from the helper and construct the object inline for the one-off edge case (see Test Helper Design below)

### Test Helper Design

Helpers should reflect the common case. Do not add parameters for rare variations.

```go
// BAD: isDefault is false in 7 out of 8 test cases, adding noise everywhere
func newFoo(name string, isDefault bool) *Foo { ... }

// GOOD: helper covers the common case only
newFoo := func(name string) *Foo {
    return &Foo{ObjectMeta: metav1.ObjectMeta{Name: name}}
}

// For the single edge case, construct the object inline in the test case
{
    name: "uses default Foo",
    foos: []*Foo{{
        ObjectMeta: metav1.ObjectMeta{
            Name:   "default-foo",
            Labels: map[string]string{"default": "true"},
        },
    }},
},
```

### Scope a test function to the unit, not to one output

A test function covers one unit under test, normally one function or method. When a single call produces several observable outputs, write one table-driven test whose rows vary the input, and assert every output in each row. Do not split into one test function per field or per output.

The clue you have split wrongly: two test functions build the same object and call the same function, or a subtest sits under a name that does not describe what it asserts.

Bad — two functions duplicate setup and never cover both fields set together:

```go
func TestDefaulter_CreatedBy(t *testing.T) {
    obj := &BootstrapKubeconfig{}
    Default(obj, req)
    assert.Equal(t, "alice", obj.Spec.CreatedBy)
}

func TestDefaulter_TokenExpiresAt(t *testing.T) {
    obj := &BootstrapKubeconfig{}
    Default(obj, req)
    assert.NotZero(t, obj.Spec.TokenExpiresAt)
}
```

Good — one table over the one call, asserting both outputs per row:

```go
func TestDefaulter_Default(t *testing.T) {
    testCases := []struct {
        name          string
        req           admission.Request
        wantCreatedBy string
        wantExpirySet bool
        wantErr       bool
    }{
        {
            name:          "sets creator and expiry",
            req:           validReq,
            wantCreatedBy: "alice",
            wantExpirySet: true,
        },
        {
            name:    "missing request errors",
            req:     admission.Request{},
            wantErr: true,
        },
    }

    for _, tc := range testCases {
        t.Run(tc.name, func(t *testing.T) {
            obj := &BootstrapKubeconfig{}
            err := Default(obj, tc.req)

            if tc.wantErr {
                require.Error(t, err)
                return
            }
            require.NoError(t, err)
            assert.Equal(t, tc.wantCreatedBy, obj.Spec.CreatedBy)
            assert.Equal(t, tc.wantExpirySet, !obj.Spec.TokenExpiresAt.IsZero())
        })
    }
}
```

Keep a separate test function when it exercises a genuinely different path, such as an error or precondition failure, rather than a different output of the same successful call. Name the function for that path, not for the field it happens to check.

This does not mean merge everything that touches the same struct. Do not merge tests of different functions just because they share a type, and do not build one giant table over unrelated behaviours. The test is whether one call of one unit produces the things being asserted in a row.

### Test names

Name a case after the situation, not the outcome. `wantErr: true` already says it is an error, so "is an error" is redundant.

```go
// BAD: the outcome is in the name
{name: "state file host identity that does not parse is an error", wantErr: true},

// GOOD: the situation
{name: "invalid identity in state file", wantErr: true},
```

A test name claims only what its assertions check. To check, remove the mechanism the name mentions (an allowlist entry, a check). If the test still passes, the name overclaims. Rename it to the observable outcome, or add an assertion that fails without the mechanism.

```go
// BAD: the row only asserts wantAllow, and the ownership check is disabled
{name: "username with no host segment skips the ownership check", wantAllow: true},

// GOOD: names the outcome the row asserts
{name: "username with exactly 2 segments is allowed", wantAllow: true},
```

When a row pins temporary or known-wrong behavior, say so in the name, not only in a comment. A reader of the test output should see it.

```go
// BAD: the name says denied, the row expects allowed
{name: "agent encoding a different host is denied", wantAllow: true},

// GOOD: the name matches what the row pins
{name: "agent encoding a different host is still allowed", wantAllow: true},
```

### 3. Integration Test with Fake Clients

Lightweight integration tests without real API server.

```go
func TestReconciler(t *testing.T) {
    // Setup: Create test resource
    resource := &MyResource{
        ObjectMeta: metav1.ObjectMeta{
            Namespace: "default",
            Name:      "test",
        },
        Spec: MySpec{Field: "value"},
    }

    // Create fake client
    fakeClient := fake.NewClientBuilder().
        WithObjects(resource).
        WithStatusSubresource(resource).
        Build()

    // Create reconciler with fake client
    reconciler := NewMyReconciler(fakeClient, scheme)

    // Execute
    ctx := context.Background()
    result, err := reconciler.Reconcile(ctx, reconcile.Request{
        NamespacedName: client.ObjectKeyFromObject(resource),
    })

    // Verify
    require.NoError(t, err)
    require.Equal(t, ctrl.Result{RequeueAfter: 60 * time.Second}, result)

    // Verify resource state
    got := &MyResource{}
    err = fakeClient.Get(ctx, client.ObjectKeyFromObject(resource), got)
    require.NoError(t, err)
    assert.Equal(t, "expected-value", got.Status.State)
}
```

**Key Points:**
- Use `fake.NewClientBuilder()` for Kubernetes clients
- Include `WithStatusSubresource()` for resources with status
- Verify both return values and resource state

### 4. Mock Pattern

Mock external dependencies with interface-based mocks.

```go
// Define interface
type S3Client interface {
    ListObjects(ctx context.Context, input *s3.ListObjectsInput) (*s3.ListObjectsOutput, error)
}

// Mock implementation
type MockS3Client struct {
    ListObjectsFunc func(ctx context.Context, input *s3.ListObjectsInput) (*s3.ListObjectsOutput, error)
    Calls           []*s3.ListObjectsInput  // Track calls
}

func (m *MockS3Client) ListObjects(ctx context.Context, input *s3.ListObjectsInput) (*s3.ListObjectsOutput, error) {
    m.Calls = append(m.Calls, input)
    if m.ListObjectsFunc != nil {
        return m.ListObjectsFunc(ctx, input)
    }
    return &s3.ListObjectsOutput{}, nil
}

// Usage in test
func TestWithMock(t *testing.T) {
    mockS3 := &MockS3Client{
        ListObjectsFunc: func(ctx context.Context, input *s3.ListObjectsInput) (*s3.ListObjectsOutput, error) {
            return &s3.ListObjectsOutput{
                Contents: []s3Types.Object{{Key: aws.String("test")}},
            }, nil
        },
    }

    service := NewMyService(mockS3)
    result, err := service.DoSomething(context.Background())

    require.NoError(t, err)
    require.Len(t, mockS3.Calls, 1)
    assert.Equal(t, "test-bucket", *mockS3.Calls[0].Bucket)
}
```

**Key Points:**
- Define interfaces for dependencies
- Store calls for verification
- Return predefined outputs
- Verify interactions after execution

## Struct literals: more than two fields go on separate lines

A struct literal with more than two fields puts one field per line. This includes table-driven test rows. A literal with one or two fields may stay on one line.

Bad:

```go
{name: "update CSRs", attrs: csr("update"), wantAllow: false},
```

Good:

```go
{
    name:      "update CSRs",
    attrs:     csr("update"),
    wantAllow: false,
},
```

## Assertion Best Practices

### Compare whole objects

- Compare entire objects instead of asserting one property at a time.
- When you assert all or most properties, build an expected object and compare it in one assertion. The expected state then lives in one place.
- Asserting one or two properties among many is fine.
- This applies to Ginkgo and vanilla tests, and to helpers that take an `expected` argument.

```go
// BAD
assert.Equal(t, "a", got.Name)
assert.Equal(t, 3, got.Replicas)
assert.Equal(t, "ready", got.Phase)

// GOOD
want := Foo{
    Name:     "a",
    Replicas: 3,
    Phase:    "ready",
}
assert.Equal(t, want, got)
```

```go
func TestAssertions(t *testing.T) {
    // require: Stop on failure (for setup/critical checks)
    result, err := criticalOperation()
    require.NoError(t, err)
    require.NotNil(t, result)

    // assert: Continue on failure (for multiple independent checks)
    assert.Equal(t, "expected", result.Field1)
    assert.Equal(t, 42, result.Field2)
    assert.True(t, result.IsValid)

    // Error checking with message matching
    err = operationThatFails()
    require.Error(t, err)
    assert.Contains(t, err.Error(), "expected error message")

    // Error type checking
    var targetErr *MyCustomError
    require.ErrorAs(t, err, &targetErr)
    assert.Equal(t, "details", targetErr.Details)

    // Collection assertions
    require.Len(t, result.Items, 3)
    assert.Contains(t, result.Items, "expected-item")
    assert.ElementsMatch(t, []string{"a", "b", "c"}, result.Items)
}
```

**Key Points:**
- `require` for critical assertions (setup, prerequisites)
- `assert` for multiple independent checks
- Use specific assertions (Contains, ElementsMatch, etc.)
- Check error types with `ErrorAs` when needed

### Comparing slices and collections

Never build a manual map or loop to assert membership across a collection. Use `assert.ElementsMatch` when order does not matter, or `assert.Equal` on sorted slices when it does.

Bad — manual loop hides intent and misses length mismatches:

```go
got := make(map[string]struct{}, len(items))
for _, item := range items {
    got[item.Name] = struct{}{}
}
for _, want := range wantNames {
    assert.Contains(t, got, want)
}
```

Good — one call, clear failure message, checks both content and length:

```go
assert.ElementsMatch(t, wantNames, extractNames(items))
```

Extract the field into a plain slice with a small helper (call `t.Helper()` inside it) and pass that slice to `ElementsMatch`. This keeps the assertion line readable and the extraction logic reusable.

## Setup and Cleanup Patterns

```go
func TestWithSetup(t *testing.T) {
    // Use t.Cleanup for automatic cleanup
    tmpDir := createTempDir(t)
    t.Cleanup(func() {
        os.RemoveAll(tmpDir)
    })

    // Or use defer for simple cases
    server := httptest.NewServer(handler)
    defer server.Close()

    // Test code here
}

// Shared setup for multiple tests
func setupTest(t *testing.T) (*MyService, *MockDependency) {
    mock := &MockDependency{}
    service := NewMyService(mock)

    t.Cleanup(func() {
        service.Close()
    })

    return service, mock
}

func TestSomething(t *testing.T) {
    service, mock := setupTest(t)
    // Test code
}
```

**Key Points:**
- Prefer `t.Cleanup()` over `defer`
- Cleanup runs in reverse order (LIFO)
- Create helper functions for shared setup

## Common Imports

```go
import (
    "context"
    "testing"
    "time"

    "github.com/stretchr/testify/assert"
    "github.com/stretchr/testify/require"

    corev1 "k8s.io/api/core/v1"
    metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
    "k8s.io/apimachinery/pkg/types"

    "sigs.k8s.io/controller-runtime/pkg/client"
    "sigs.k8s.io/controller-runtime/pkg/client/fake"
    "sigs.k8s.io/controller-runtime/pkg/envtest"
    "sigs.k8s.io/controller-runtime/pkg/reconcile"
)
```

## Naming Conventions

```
Files:     *_test.go
Functions: Test<FunctionName>
           Test<Type>_<Method>
           Test<Type>_<Method>_<Scenario>
Subtests:  t.Run("descriptive name", func(t *testing.T) { ... })
```

## Running Tests

```bash
# All tests
go test ./...

# Specific package
go test ./internal/controller/...

# With verbose output
go test -v ./...

# With race detector
go test -race ./...

# E2E tests with environment variable
RUN_E2E_TESTS=1 go test ./test/e2e/...

# Run specific test
go test -run TestMyFunction ./internal/pkg/
```

## Additional Resources

For detailed information on advanced testing patterns, see:

- [PROJECT_WRITING_TESTS_INSTRUCTIONS.md](./PROJECT_WRITING_TESTS_INSTRUCTIONS.md) - Complete testing guide with all patterns
  - Integration tests with envtest sandbox
  - E2E test patterns
  - Webhook validation tests
  - Test fixture management
  - Testing async operations
  - Complete controller testing examples

---

**Skill Status**: Production Ready ✅
**Line Count**: < 500 (following 500-line rule) ✅
**Progressive Disclosure**: Reference file for advanced patterns ✅
