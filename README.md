# Storefront API

[![CI](https://github.com/ccchimi/storefront-api/actions/workflows/ci.yml/badge.svg)](https://github.com/ccchimi/storefront-api/actions/workflows/ci.yml)
[![Coverage](https://img.shields.io/endpoint?url=https://raw.githubusercontent.com/ccchimi/storefront-api/badges/coverage.json)](https://github.com/ccchimi/storefront-api/actions/workflows/ci.yml)
[![Docker](https://github.com/ccchimi/storefront-api/actions/workflows/docker.yml/badge.svg)](https://github.com/ccchimi/storefront-api/actions/workflows/docker.yml)
[![CodeQL](https://github.com/ccchimi/storefront-api/actions/workflows/codeql.yml/badge.svg)](https://github.com/ccchimi/storefront-api/actions/workflows/codeql.yml)
[![Go version](https://img.shields.io/github/go-mod/go-version/ccchimi/storefront-api)](go.mod)
[![License: MIT](https://img.shields.io/github/license/ccchimi/storefront-api)](LICENSE)

An ordering API for a wholesale distributor, in Go and PostgreSQL.

Shops buy by the case and pay later. Each one has its own prices and a credit limit, orders may need somebody's approval, deliveries come in parts, and what's delivered is what gets charged. The hard part is keeping stock, credit and debt consistent when several people act at once or a request is sent twice, and that's what most of the code and the tests are about.

> Portfolio project. The company, its customers and the prices are made up.

## Quick start

Requires Docker, and Go 1.27+ for the demo.

```sh
docker compose up -d --build
go run ./cmd/demo
```

```
Rosa submits the order       status=pending_approval holds=[over_credit_limit] total=870000.00
Sales approves it            status=approved holds=[over_credit_limit] total=870000.00
The warehouse ships a part   order_status=partially_shipped amount=435000.00
and then the rest            order_status=completed amount=435000.00
Two cases come back          amount=29000.00
Rosa pays                    balance=0.00
```

The API is on `localhost:8000`, its contract at [`/openapi.yaml`](internal/api/openapi.yaml), and Prometheus metrics on `localhost:9100/metrics`.

Demo users, all with the password `demo-mayorista`:

| User | Role | |
|---|---|---|
| `compras@elceibo.test` | buyer | 5% list discount, 30 days to pay |
| `rosa@donarosa.test` | buyer | Public prices, small credit limit, 7 days |
| `compras@litoral.test` | buyer | 12% discount and negotiated prices, 45 days |
| `ventas@distribuidora.test` | sales | Orders for any account, approvals, payments |
| `deposito@distribuidora.test` | warehouse | Stock, shipments, returns |
| `admin@distribuidora.test` | admin | Everything, plus accounts, credit, prices and users |

```sh
curl -s localhost:8000/v2/sessions -d '{"email": "compras@elceibo.test", "password": "demo-mayorista"}'
```

## How an order moves

```mermaid
stateDiagram-v2
    [*] --> draft
    draft --> approved: submit
    draft --> pending_approval: submit, over limit or overdue
    pending_approval --> approved: approve
    pending_approval --> rejected: reject
    pending_approval --> cancelled: 72 h without an answer
    approved --> partially_shipped: ship
    approved --> completed: ship everything
    partially_shipped --> completed: ship the rest, or close
    approved --> cancelled: cancel
```

- **Draft:** prices are live and nothing is reserved.
- **Submit:** prices freeze, stock is reserved and credit is checked. If something is short, the answer lists every product that is.
- **Ship:** the account is charged for what left, due according to its payment terms.
- **Return:** credited at the price paid. Damaged goods don't go back into stock.

## Decisions

**One lock order.** Every operation locks the order, then the account, then the products sorted by SKU. Two people can't use the same credit or the same last case, and since everybody locks in the same order there are no deadlocks. Orders from one account take turns; different accounts only wait if they share a product.

**Idempotency without an "in progress" state.** The key is inserted in the same transaction as the operation. A simultaneous retry waits on the unique index and then gets the first response. If the first one fails, the key disappears with it, so there's nothing to clean up after a crash.

**Credit counts what's promised, not only what's owed.** The check adds the balance, the approved orders still to ship and the new one. An overdue balance holds the order even if there's credit left. An order over the limit isn't refused: it waits for a person, who has to say why they approve it.

**The best discount wins.** A negotiated price replaces the list discount, and volume discounts don't add up. Rounding happens on the unit price, so partial shipments always add up to the order total.

**`expected_total`.** The buyer can send the total they saw. If a price changed in between, they get `price_changed` instead of a surprise.

**Money is a string in JSON and integer cents inside.** A float never touches it.

**Events are saved with the change and sent later.** They're signed, retried with growing waits, and can arrive twice or out of order. The receiver should ignore repeated IDs.

**Migrations are a separate command,** so the API doesn't need permission to alter tables.

## Configuration

| Variable | |
|---|---|
| `DATABASE_URL` | PostgreSQL connection. Required |
| `ADDR` | API address, `:8000` by default |
| `METRICS_ADDR` | Metrics address. Off if empty |
| `WEBHOOK_URL`, `WEBHOOK_SECRET` | Where to send events and the key that signs them |

Commands: `serve`, `migrate`, `seed`, `version`.

## Tests

```sh
docker compose up -d db
export TEST_DATABASE_URL="postgres://storefront:development-only@127.0.0.1:5433/storefront?sslmode=disable"
go test ./...
```

Each test gets its own database and goes through HTTP. When it ends, three things are checked whatever the test was about: reserved stock matches the open orders, stock changes match the recorded movements, and charges match what was shipped.

The concurrent ones cover the last cases in stock, a shared credit limit, repeated keys, cancelling while shipping, and orders with the same products in opposite order. I removed the locks one at a time to make sure a test fails for each.

On my laptop, with everything in Docker, 16 clients of the same account create and submit about 200 orders per second. That's the worst case, since they all take turns.

## Known limits

- **No VAT or invoices.** Prices are net, and a shipment produces a charge, not a legal document.
- **One warehouse.**
- **Anyone can lock an email out of logging in** by failing on purpose for ten minutes. The next step would be to combine it with a limit per IP.
- **Undelivered webhooks** stop after ten attempts and stay in the `events` table. There's no endpoint to resend them.

## History

Version 1 was a small retail store on SQLite. It's still available as [v1.0.0](https://github.com/ccchimi/storefront-api/tree/v1.0.0).

## License

[MIT](LICENSE)
