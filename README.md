# blackbear [![GoDoc][doc-img]][doc] [![Build][ci-img]][ci] [![GoReport][report-img]][report] [![Security][security-img]][security]
A Go light framework helps to develop your application faster.

## Features:

* `logging` - a structured logger library, support console, JSON, Graylog output/handles
* `config` - config management library, supporting JSON/YAML files, env vars, stoppable symlink-aware file watching with fatal end-reason reporting (`ErrWatchEnded` / `WatchErr()`), multi-listener change notifications, strict struct scanning, and strict YAML decoding
* `web` - a HTTP web framework (deprecated)
* `request` - a HTTP Client library.  The syntax looks like SuperAgent
* `cache` - a cache lirary 
* `cast` - a library to convert between different go types in a consistent and easy way
* `fsm` - a finite-state machine pattern

[doc-img]: https://godoc.org/github.com/nite-coder/blackbear?status.svg
[doc]: https://pkg.go.dev/github.com/nite-coder/blackbear?tab=doc
[ci-img]: https://github.com/nite-coder/blackbear/actions/workflows/build.yml/badge.svg
[ci]: https://github.com/nite-coder/blackbear/actions
[report-img]: https://goreportcard.com/badge/github.com/nite-coder/blackbear
[report]: https://goreportcard.com/report/github.com/nite-coder/blackbear
[security-img]: https://github.com/nite-coder/blackbear/actions/workflows/codeql-analysis.yml/badge.svg
[security]: https://github.com/nite-coder/blackbear/security


## Installation

```
go get -u github.com/nite-coder/blackbear
```

## Examples

* [Samples](https://github.com/nite-coder/blackbear-samples)
* [Demo](https://github.com/nite-coder/blackbear-demo)