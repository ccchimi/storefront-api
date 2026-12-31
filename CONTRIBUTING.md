# Contributing

Thanks for taking the time to look at this project. Bug reports, questions and pull requests are all welcome.

Everyone taking part is expected to follow the [Code of Conduct](CODE_OF_CONDUCT.md).

## Reporting a bug

Open an issue with:

- what you did (the request, ideally as a `curl` command),
- what you expected,
- what happened instead, including the response body and any server log lines.

The version (`storefront version`) and your OS help too.

## Setting up

You need Go 1.27 or newer and Docker, for PostgreSQL.

```sh
git clone https://github.com/ccchimi/storefront-api.git
cd storefront-api
docker compose up -d db
export TEST_DATABASE_URL="postgres://storefront:development-only@127.0.0.1:5433/storefront?sslmode=disable"
go test ./...
```

Without `TEST_DATABASE_URL`, the tests that need a database are skipped.

The `Makefile` has shortcuts for the common tasks (`make test`, `make race`, `make cover`, `make vet`, `make fmt`).

## Making a change

1. For anything bigger than a small fix, open an issue first so we can agree on the approach before you spend time on it.
2. Create a branch from `main`.
3. Make the change, with tests.
4. Before pushing, run what CI runs:

   ```sh
   gofmt -l .        # should print nothing
   go vet ./...
   go test -race ./...
   ```

5. Add a line under `[Unreleased]` in [CHANGELOG.md](CHANGELOG.md).
6. Open a pull request describing what changed and why.

## Guidelines

- **Tests come with the change.** Behaviour that matters through the API belongs in `internal/api`, where each test gets its own PostgreSQL database and stock and charges are cross-checked when it ends. Small, self-contained logic can have unit tests next to it.
- **Keep failure paths honest.** Reserved stock must always match open orders, and a retried request must never ship or charge twice. If a change touches orders, add a test for the way it could go wrong, not only the happy path.
- **Lock in the same order:** order, account, products by SKU. That's what keeps the API free of deadlocks.
- **No state in memory.** Several instances have to be able to run side by side.
- **The contract is part of the change.** Update `internal/api/openapi.yaml`; a test compares it with the code.
- **Money is integer cents** (`money.Cents`). Don't introduce floats for amounts.
- **SQL uses bound parameters**, never string concatenation with user input.
- **Errors use the shared format** from `wholesale.Error`, with a stable code.
- **Dependencies:** the project uses the standard library, pgx and the Prometheus client. Please discuss a new dependency in an issue first.
- **Comments explain why**, not what the next line does.

## Commit messages

Write a short summary line in the imperative ("Add order export", not "Added" or "Adds"), then a blank line and a few lines on the reason for the change if it isn't obvious.

## License

By contributing, you agree that your contributions are licensed under the [MIT License](LICENSE).
