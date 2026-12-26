# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project
adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Security

- `Compile` now validates function bodies, constant expressions, indices, limits, exports and segments as
  WebAssembly 1.0 requires. Before, it accepted modules with type errors. Malformed integers, UTF-8 names,
  value types and section lengths are rejected too.

### Changed

- Modules that WebAssembly 1.0 does not allow, such as a global initialised from another global of the same
  module, no longer compile.

### Fixed

- `f32.copysign` keeps the payload of a NaN.
- The conformance test runs the official suite. It used to count every command as passed without running it.

### Added

- `Instance.Global` reads an exported global.
- Add pure Go WebAssembly MVP interpreter with fuel metering and sandboxed linear memory.
- Initial project structure from the factory utility template.
