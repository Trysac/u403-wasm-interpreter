# Testing Strategy

## Test Tiers
1. **Unit Tests**: Exercise each exported function, boundary conditions, error paths, and acceptance criteria literals.
2. **Property Tests**: Fixed seed tests via `testing/quick` and continuous fuzzing via `FuzzCompile` targets located in `testdata/fuzz`.
3. **Tagged conformance** (`//go:build conformance`): runs the official WebAssembly 1.0 suite. Before
   2026-12-26 this test only counted the commands and never ran them.

## Conformance suite

`ci/conformance-setup.sh` downloads the suite of [WebAssembly/spec](https://github.com/WebAssembly/spec)
at a pinned commit, the last one before the 2.0 proposals, and converts its 74 scripts with a WABT release
pinned by SHA-256 (linux/amd64). The test runs every command through the public API and compares results
bit by bit.

```sh
export WASM_SPEC_JSON_DIR="$(bash ci/conformance-setup.sh)"
go test -tags conformance -run TestWastConformance -v .
```

Result on 2026-12-26: 18,759 of 18,907 commands. Another 498 are about the text format, which this library
does not read, and are not run.

## Conformance exclusions

The 148 commands that fail are listed one by one in `testdata/conformance-exclusions.txt`; the test fails if
any other command does, or if one of them starts to pass. All have the same cause: the host can only
provide functions. A module that imports a table, a memory or a global does not instantiate, and the
signature of an imported function is not checked when linking.
