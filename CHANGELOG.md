# Changelog

All notable changes to this project are documented here.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project follows [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [2.0.0] - 2026-12-31

The project is now an ordering API for a wholesale distributor. It shares almost no code with 1.x, and neither the API nor the database is compatible.

### Added

- Customer accounts with a CUIT, a price list, a credit limit and payment terms.
- List discounts, negotiated prices and volume discounts. Stock and orders are in whole cases.
- Orders that go from draft to approval, partial shipments and returns, with stock reserved on submission.
- Credit check on submission; orders over the limit or from accounts with overdue balance wait for approval.
- Account statements: charges on shipment, payments and credits for returns.
- Roles for buyers, sales, warehouse and administration.
- Signed webhooks, delivered from an outbox with retries.
- PostgreSQL with versioned migrations, Prometheus metrics, JSON logs and an OpenAPI 3.1 contract.
- `migrate` and `seed` commands.

### Changed

- Amounts are decimal strings and errors follow RFC 9457.
- Login throttling lives in the database, so it holds across instances.

### Removed

- The retail cart and checkout, simulated card payments and emails, and SQLite.

### Before the rewrite

### Added

- This changelog.
- Contributing guide.
- Code of conduct (Contributor Covenant).
- Issue forms for bug reports and feature requests, and a pull request template.
- Security policy.
- Dependabot updates for Go modules, GitHub Actions and the Docker base images.
- CodeQL code scanning for the Go code and the GitHub Actions workflows.

### Fixed

- Line breaks in request paths are stripped before logging, so a crafted URL can't forge log lines.
- The cart quantity is narrowed from `int64` to `int` only after its range check.
- The Docker workflow now runs with a read-only token.

## [1.0.0] - 2026-11-24

First release.

### Added

- HTTP API for logging in, searching products, managing a cart, checking out and browsing order history.
- SQLite persistence through a pure-Go driver, with the schema applied and demo data seeded on start.
- All-or-nothing checkout: the customer is charged first, then the order, items, stock decrement, invoice and email record are written in a single transaction. A failed write after a successful charge is refunded.
- Per-product locks plus a conditional stock update and a `CHECK (stock >= 0)` constraint, so the last unit is never sold twice.
- `Idempotency-Key` support on checkout: retries replay the original response, keys are scoped per user, persisted across restarts, and released when a request fails.
- Sliding-window rate limits for failed logins (per email), checkouts (per user) and product listings (per IP), answered with `429` and `Retry-After`.
- Strict request validation with a single error format that names every invalid field.
- Confirmation emails sent in the background; shutdown waits for pending deliveries.
- Product listing cache, invalidated after every checkout.
- PBKDF2 password hashing and hashed session tokens.
- `-version` flag, with the version set at build time.
- Integration tests covering concurrency, restarts and failure paths.
- Dockerfile with a static, non-root image.
- CI with formatting, vet, race-detector tests and a coverage badge; a Docker workflow that builds and smoke-tests the image.
- Release binaries for Linux, macOS and Windows with SHA-256 checksums.

[Unreleased]: https://github.com/ccchimi/storefront-api/compare/v2.0.0...HEAD
[2.0.0]: https://github.com/ccchimi/storefront-api/compare/v1.0.0...v2.0.0
[1.0.0]: https://github.com/ccchimi/storefront-api/releases/tag/v1.0.0
