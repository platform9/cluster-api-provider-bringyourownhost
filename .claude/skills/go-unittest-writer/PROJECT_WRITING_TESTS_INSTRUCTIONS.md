# Go Testing Patterns - Complete Guide

Comprehensive guide for writing unit, integration, and E2E tests in Go projects. Based on patterns from cloud-extensions repository.

## Table of Contents

- [Testing Stack](#testing-stack)
- [Unit Test Pattern](#1-unit-test-pattern)
- [Table-Driven Test Pattern](#2-table-driven-test-pattern)
- [Integration Test with Fake Clients](#3-integration-test-with-fake-clients)
- [Integration Test with Envtest Sandbox](#4-integration-test-with-envtest-sandbox)
- [Mock Pattern](#5-mock-pattern)
- [Webhook Validation Test Pattern](#6-webhook-validation-test-pattern)
- [E2E Test Pattern](#7-e2e-test-pattern)
- [Test Fixture Management](#8-test-fixture-management)
- [Assertion Best Practices](#9-assertion-best-practices)
- [Setup and Cleanup Patterns](#10-setup-and-cleanup-patterns)
- [Testing Async Operations](#11-testing-async-operations)
- [Quick Reference](#quick-reference)
- [Complete Example](#complete-example-testing-a-kubernetes-controller)

---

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

- **testify/require** - Assertions that stop test on failure
- **testify/assert** - Assertions that continue on failure
- **fake clients** - Lightweight Kubernetes client mocks
- **envtest** - Real Kubernetes API server for integration tests

---

## 1. Unit Test Pattern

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

---

## 2. Table-Driven Test Pattern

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
- Name each test case descriptively
- Use `t.Run()` for subtests
- Test both success and error paths

---

## 3. Integration Test with Fake Clients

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

---

## 4. Integration Test with Envtest Sandbox

Full integration test with real Kubernetes API server.

```go
// test_helpers.go
type Sandbox struct {
    Ctx    context.Context
    Config *rest.Config
    Client client.Client
    Env    *envtest.Environment
}

func NewSandbox(t *testing.T) *Sandbox {
    testEnv := &envtest.Environment{
        CRDDirectoryPaths: []string{
            filepath.Join("config", "crd", "bases"),
        },
    }

    cfg, err := testEnv.Start()
    require.NoError(t, err)

    // Automatic cleanup
    t.Cleanup(func() {
        require.NoError(t, testEnv.Stop())
    })

    k8sClient, err := client.New(cfg, client.Options{Scheme: scheme})
    require.NoError(t, err)

    return &Sandbox{
        Ctx:    context.Background(),
        Config: cfg,
        Client: k8sClient,
        Env:    testEnv,
    }
}

// Convenience methods
func (s *Sandbox) Create(obj client.Object) error {
    return s.Client.Create(s.Ctx, obj)
}

func (s *Sandbox) Get(key client.ObjectKey, obj client.Object) error {
    return s.Client.Get(s.Ctx, key, obj)
}
```

```go
// my_controller_test.go
func TestReconciler_Sandbox(t *testing.T) {
    sandbox := NewSandbox(t)

    // Create test resources
    resource := &MyResource{
        ObjectMeta: metav1.ObjectMeta{
            Namespace: "default",
            Name:      "test",
        },
    }
    require.NoError(t, sandbox.Create(resource))

    // Create reconciler
    reconciler := NewMyReconciler(sandbox.Client, scheme)

    // Execute
    result, err := reconciler.Reconcile(sandbox.Ctx, reconcile.Request{
        NamespacedName: client.ObjectKeyFromObject(resource),
    })

    // Verify
    require.NoError(t, err)
    require.Equal(t, ctrl.Result{}, result)

    got := &MyResource{}
    require.NoError(t, sandbox.Get(client.ObjectKeyFromObject(resource), got))
    assert.Equal(t, "Ready", got.Status.State)
}
```

**Key Points:**
- Use `t.Cleanup()` for automatic teardown
- Create sandbox helper for reusability
- Use real CRDs from your project
- Suitable for full reconciliation loop testing

---

## 5. Mock Pattern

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

---

## 6. Webhook Validation Test Pattern

Test admission webhooks with table-driven approach.

```go
func TestValidator_ValidateCreate(t *testing.T) {
    testCases := []struct {
        name     string
        resource *MyResource
        wantErr  string
    }{
        {
            name: "valid resource",
            resource: &MyResource{
                ObjectMeta: metav1.ObjectMeta{Name: "test"},
                Spec:       MySpec{Field: "valid"},
            },
            wantErr: "",
        },
        {
            name: "invalid field",
            resource: &MyResource{
                ObjectMeta: metav1.ObjectMeta{Name: "test"},
                Spec:       MySpec{Field: ""},
            },
            wantErr: "field cannot be empty",
        },
    }

    for _, tc := range testCases {
        t.Run(tc.name, func(t *testing.T) {
            validator := NewMyValidator()
            warnings, err := validator.ValidateCreate(context.Background(), tc.resource)

            require.Nil(t, warnings)

            if tc.wantErr == "" {
                require.NoError(t, err)
            } else {
                require.Error(t, err)
                assert.Contains(t, err.Error(), tc.wantErr)
            }
        })
    }
}
```

**Key Points:**
- Table-driven for multiple validation scenarios
- Test both valid and invalid cases
- Use string matching or error type checking

---

## 7. E2E Test Pattern

Test against real clusters with kubectl operations.

```go
func TestE2E(t *testing.T) {
    // Skip unless explicitly enabled
    if os.Getenv("RUN_E2E_TESTS") == "" {
        t.Skip("skipping e2e test")
    }

    t.Run("cluster is accessible", func(t *testing.T) {
        cmd := exec.Command("kubectl", "get", "nodes")
        output, err := cmd.CombinedOutput()
        require.NoError(t, err, string(output))
        require.Contains(t, string(output), "Ready")
    })

    t.Run("resource creation and verification", func(t *testing.T) {
        // Apply resource
        cmd := exec.Command("kubectl", "apply", "-f", "testdata/resource.yaml")
        output, err := cmd.CombinedOutput()
        require.NoError(t, err, string(output))

        // Wait for resource to be ready
        Eventually(t, func() bool {
            cmd := exec.Command("kubectl", "get", "myresource", "test", "-o", "jsonpath={.status.state}")
            output, err := cmd.CombinedOutput()
            return err == nil && string(output) == "Ready"
        }, 2*time.Minute)
    })
}

// Eventually helper for polling
func Eventually(t *testing.T, condition func() bool, timeout time.Duration) {
    deadline := time.Now().Add(timeout)
    for time.Now().Before(deadline) {
        if condition() {
            return
        }
        time.Sleep(100 * time.Millisecond)
    }
    t.Fatal("condition not met within timeout")
}
```

**Key Points:**
- Use environment variables to control execution
- Skip by default with `t.Skip()`
- Use Eventually for async operations
- Test against real clusters (kind, minikube, etc.)

---

## 8. Test Fixture Management

Organize complex test fixtures efficiently.

```go
// Simple fixtures
func newTestResource() *MyResource {
    return &MyResource{
        ObjectMeta: metav1.ObjectMeta{
            Namespace: "default",
            Name:      "test",
        },
        Spec: MySpec{
            Field1: "value1",
            Field2: "value2",
        },
    }
}

// Multiple related fixtures
func testFixtures() []client.Object {
    return []client.Object{
        &MyResource{
            ObjectMeta: metav1.ObjectMeta{
                Namespace: "default",
                Name:      "resource1",
            },
        },
        &corev1.Secret{
            ObjectMeta: metav1.ObjectMeta{
                Namespace: "default",
                Name:      "secret1",
            },
            Data: map[string][]byte{
                "key": []byte("value"),
            },
        },
    }
}

// Table-driven with fixture mutations
func TestWithMutations(t *testing.T) {
    testCases := []struct {
        name    string
        mutate  func(*MyResource)
        wantErr bool
    }{
        {
            name:   "default",
            mutate: func(r *MyResource) {},
        },
        {
            name: "with custom field",
            mutate: func(r *MyResource) {
                r.Spec.Field1 = "custom"
            },
        },
    }

    for _, tc := range testCases {
        t.Run(tc.name, func(t *testing.T) {
            resource := newTestResource()
            tc.mutate(resource)
            // Test with mutated resource
        })
    }
}
```

**Key Points:**
- Use factory functions for fixtures
- Return slices for multiple related objects
- Use mutation functions for table-driven tests
- **Keep helpers minimal**: if a parameter uses its zero/default value in the majority of test cases, remove that parameter from the helper. For the rare edge case, construct the object inline in the test case itself (see SKILL.md "Test Helper Design" for an example)

---

## 9. Assertion Best Practices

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

---

## 10. Setup and Cleanup Patterns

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
- No manual cleanup needed in tests

---

## 11. Testing Async Operations

```go
func Eventually(t *testing.T, condition func() bool, timeout time.Duration) {
    deadline := time.Now().Add(timeout)
    ticker := time.NewTicker(100 * time.Millisecond)
    defer ticker.Stop()

    for {
        select {
        case <-ticker.C:
            if condition() {
                return
            }
        case <-time.After(time.Until(deadline)):
            t.Fatal("condition not met within timeout")
        }
    }
}

// Usage
func TestAsyncOperation(t *testing.T) {
    service := NewMyService()
    service.StartAsync()

    Eventually(t, func() bool {
        status := service.GetStatus()
        return status == "Ready"
    }, 5*time.Second)
}

// With custom assertions in Eventually
func TestAsyncWithDetails(t *testing.T) {
    service := NewMyService()
    service.StartAsync()

    Eventually(t, func() bool {
        status, err := service.GetDetailedStatus()
        // Use non-failing assertions
        if err != nil {
            return false
        }
        return status.State == "Ready" && status.Ready == true
    }, 5*time.Second)
}
```

**Key Points:**
- Use polling with timeout for async operations
- Check conditions periodically (100-500ms)
- Return bool from condition function
- Use non-failing checks inside condition

---

## Quick Reference

### Test Type Selection

| Test Type | When to Use | Tools |
|-----------|-------------|-------|
| **Unit** | Pure functions, single component | testify |
| **Integration (Fake)** | Controllers, light integration | fake.NewClientBuilder() |
| **Integration (Envtest)** | Full reconciliation loops | envtest.Environment |
| **E2E** | End-to-end system validation | kubectl, real clusters |

### Common Imports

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

### Naming Conventions

```
Files:     *_test.go
Functions: Test<FunctionName>
           Test<Type>_<Method>
           Test<Type>_<Method>_<Scenario>
Subtests:  t.Run("descriptive name", func(t *testing.T) { ... })
```

### Running Tests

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

---

## Complete Example: Testing a Kubernetes Controller

```go
package controller

import (
    "context"
    "testing"

    "github.com/stretchr/testify/assert"
    "github.com/stretchr/testify/require"
    corev1 "k8s.io/api/core/v1"
    metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
    "sigs.k8s.io/controller-runtime/pkg/client"
    "sigs.k8s.io/controller-runtime/pkg/client/fake"
    "sigs.k8s.io/controller-runtime/pkg/reconcile"

    myv1 "example.com/api/v1"
)

func TestMyReconciler(t *testing.T) {
    testCases := []struct {
        name           string
        resource       *myv1.MyResource
        existingObjs   []client.Object
        wantErr        bool
        wantStatus     string
        wantRequeue    bool
    }{
        {
            name: "creates child resource",
            resource: &myv1.MyResource{
                ObjectMeta: metav1.ObjectMeta{
                    Namespace: "default",
                    Name:      "test",
                },
                Spec: myv1.MyResourceSpec{
                    Replicas: 3,
                },
            },
            wantStatus:  "Ready",
            wantRequeue: false,
        },
        {
            name: "updates existing child resource",
            resource: &myv1.MyResource{
                ObjectMeta: metav1.ObjectMeta{
                    Namespace: "default",
                    Name:      "test",
                },
                Spec: myv1.MyResourceSpec{
                    Replicas: 5,
                },
            },
            existingObjs: []client.Object{
                &corev1.Pod{
                    ObjectMeta: metav1.ObjectMeta{
                        Namespace: "default",
                        Name:      "test-pod",
                    },
                },
            },
            wantStatus:  "Ready",
            wantRequeue: false,
        },
    }

    for _, tc := range testCases {
        t.Run(tc.name, func(t *testing.T) {
            // Setup: Create fake client with test objects
            objs := append(tc.existingObjs, tc.resource)
            fakeClient := fake.NewClientBuilder().
                WithObjects(objs...).
                WithStatusSubresource(tc.resource).
                Build()

            // Create reconciler
            reconciler := &MyReconciler{
                Client: fakeClient,
                Scheme: fakeClient.Scheme(),
            }

            // Execute
            ctx := context.Background()
            result, err := reconciler.Reconcile(ctx, reconcile.Request{
                NamespacedName: client.ObjectKeyFromObject(tc.resource),
            })

            // Verify error expectation
            if tc.wantErr {
                require.Error(t, err)
                return
            }
            require.NoError(t, err)

            // Verify requeue behavior
            assert.Equal(t, tc.wantRequeue, result.Requeue)

            // Verify resource status
            got := &myv1.MyResource{}
            err = fakeClient.Get(ctx, client.ObjectKeyFromObject(tc.resource), got)
            require.NoError(t, err)
            assert.Equal(t, tc.wantStatus, got.Status.State)
        })
    }
}
```

This guide provides all essential patterns for writing consistent, maintainable tests in Go projects.
