// This module boundary exists solely to keep `go test ./...` at the repo root
// from descending into frontend/node_modules/*/golang/** (e.g. the `flatted`
// npm package ships a Go package). The frontend is a TypeScript/Next.js app;
// there are no Go sources here to test.
module github.com/bytestrix/InfraCanvas/frontend

go 1.25.0
