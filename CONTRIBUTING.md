# Contributing

Read [docs/PLAN.md](docs/PLAN.md) for the design and [CLAUDE.md](CLAUDE.md) for code conventions; both apply to humans and coding agents alike.

## Contributor License Agreement

The [upstream draft CLA](CLA.md) is retained for reference. This repository accepts contributions under the project license.

## Development

Requirements: Go 1.26+, Node.js 22, pnpm 10.34.7, [sqlc](https://sqlc.dev), [golangci-lint](https://golangci-lint.run) v2.

Follow the [native build instructions](README.md#二次开发) or the [Kubernetes deployment guide](deploy/k8s/README.md).

```sh
go build ./... && go vet ./... && golangci-lint run
go test ./...                    # DB tests need AICM_TEST_DATABASE_URL
sqlc generate                    # after editing migrations/ or internal/db/queries/
./scripts/check-licenses.sh      # SPDX header on every Go file
```

Commits follow [Conventional Commits](https://www.conventionalcommits.org) (`feat:`, `fix:`, `docs:`, `chore:` …), one task per branch, squash-merged.

## License

The project uses the [Sustainable Use License 1.0](LICENSE) (SPDX `SUL-1.0`). Code ported from another project needs an entry in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) in the same change.
