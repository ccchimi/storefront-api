CREATE TABLE price_lists (
    code        text PRIMARY KEY,
    name        text NOT NULL,
    discount_bp int  NOT NULL DEFAULT 0 CHECK (discount_bp BETWEEN 0 AND 9000)
);

CREATE TABLE accounts (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name         text   NOT NULL,
    tax_id       text   NOT NULL UNIQUE CHECK (tax_id ~ '^[0-9]{11}$'),
    price_list   text   NOT NULL REFERENCES price_lists,
    credit_limit bigint NOT NULL CHECK (credit_limit >= 0),
    payment_days int    NOT NULL CHECK (payment_days BETWEEN 0 AND 180),
    suspended    boolean NOT NULL DEFAULT false
);

CREATE TABLE users (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    email         text NOT NULL,
    name          text NOT NULL,
    password_hash text NOT NULL,
    role          text NOT NULL CHECK (role IN ('buyer', 'sales', 'warehouse', 'admin')),
    account_id    bigint REFERENCES accounts,
    -- Buyers act for one account; staff act for none.
    CHECK ((role = 'buyer') = (account_id IS NOT NULL))
);
CREATE UNIQUE INDEX users_email ON users (lower(email));

CREATE TABLE sessions (
    token_hash text PRIMARY KEY,
    user_id    bigint NOT NULL REFERENCES users ON DELETE CASCADE,
    expires_at timestamptz NOT NULL
);

CREATE TABLE login_attempts (
    email text NOT NULL,
    at    timestamptz NOT NULL
);
CREATE INDEX login_attempts_email ON login_attempts (email, at);

CREATE TABLE products (
    sku       text PRIMARY KEY CHECK (sku ~ '^[A-Z0-9-]{3,20}$'),
    name      text NOT NULL,
    category  text NOT NULL,
    -- Net of VAT, per unit. The caps keep every total far from overflowing.
    price     bigint NOT NULL CHECK (price BETWEEN 1 AND 100000000),
    pack_size int    NOT NULL CHECK (pack_size BETWEEN 1 AND 1000),
    -- Whole cases. Reserved cases belong to submitted orders but are still on the shelf.
    on_hand   int NOT NULL DEFAULT 0,
    reserved  int NOT NULL DEFAULT 0,
    CHECK (reserved >= 0 AND reserved <= on_hand)
);

CREATE TABLE price_breaks (
    sku         text NOT NULL REFERENCES products,
    min_cases   int  NOT NULL CHECK (min_cases > 1),
    discount_bp int  NOT NULL CHECK (discount_bp BETWEEN 1 AND 9000),
    PRIMARY KEY (sku, min_cases)
);

CREATE TABLE negotiated_prices (
    price_list text   NOT NULL REFERENCES price_lists,
    sku        text   NOT NULL REFERENCES products,
    price      bigint NOT NULL CHECK (price BETWEEN 1 AND 100000000),
    PRIMARY KEY (price_list, sku)
);

CREATE TABLE orders (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    account_id    bigint NOT NULL REFERENCES accounts,
    created_by    bigint NOT NULL REFERENCES users,
    status        text   NOT NULL CHECK (status IN
        ('draft', 'pending_approval', 'approved', 'partially_shipped', 'completed', 'rejected', 'cancelled')),
    reference     text   NOT NULL DEFAULT '',
    holds         text[] NOT NULL DEFAULT '{}',
    decided_by    bigint REFERENCES users,
    decision_note text   NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL,
    submitted_at  timestamptz
);
CREATE INDEX orders_account ON orders (account_id, id DESC);
CREATE INDEX orders_pending ON orders (submitted_at) WHERE status = 'pending_approval';

CREATE TABLE order_lines (
    order_id    bigint NOT NULL REFERENCES orders ON DELETE CASCADE,
    sku         text   NOT NULL REFERENCES products,
    cases       int    NOT NULL CHECK (cases BETWEEN 1 AND 10000),
    -- Frozen when the order is submitted. While it's a draft, prices are live.
    name        text,
    pack_size   int,
    unit_price  bigint,
    discount_bp int,
    shipped     int NOT NULL DEFAULT 0 CHECK (shipped >= 0),
    dropped     int NOT NULL DEFAULT 0 CHECK (dropped >= 0),
    returned    int NOT NULL DEFAULT 0 CHECK (returned >= 0 AND returned <= shipped),
    PRIMARY KEY (order_id, sku),
    CHECK (shipped + dropped <= cases)
);

CREATE TABLE shipments (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    order_id   bigint NOT NULL REFERENCES orders,
    created_by bigint NOT NULL REFERENCES users,
    amount     bigint NOT NULL CHECK (amount > 0),
    created_at timestamptz NOT NULL
);
CREATE INDEX shipments_order ON shipments (order_id);

CREATE TABLE shipment_lines (
    shipment_id bigint NOT NULL REFERENCES shipments,
    sku         text   NOT NULL REFERENCES products,
    cases       int    NOT NULL CHECK (cases > 0),
    PRIMARY KEY (shipment_id, sku)
);

-- What each account owes. Charges are positive; payments and credits, negative.
CREATE TABLE account_entries (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    account_id bigint NOT NULL REFERENCES accounts,
    kind       text   NOT NULL CHECK (kind IN ('charge', 'payment', 'credit')),
    amount     bigint NOT NULL CHECK ((kind = 'charge') = (amount > 0) AND amount <> 0),
    detail     text   NOT NULL,
    order_id   bigint REFERENCES orders,
    due_at     timestamptz CHECK ((kind = 'charge') = (due_at IS NOT NULL)),
    created_at timestamptz NOT NULL
);
CREATE INDEX account_entries_account ON account_entries (account_id, id DESC);

CREATE TABLE stock_movements (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    sku        text NOT NULL REFERENCES products,
    cases      int  NOT NULL CHECK (cases <> 0),
    reason     text NOT NULL CHECK (reason IN ('receipt', 'shipment', 'return')),
    detail     text NOT NULL,
    user_id    bigint NOT NULL REFERENCES users,
    created_at timestamptz NOT NULL
);
CREATE INDEX stock_movements_sku ON stock_movements (sku, id DESC);

CREATE TABLE idempotency_keys (
    user_id     bigint NOT NULL REFERENCES users,
    key         text   NOT NULL,
    fingerprint text   NOT NULL,
    status      int,
    body        bytea,
    created_at  timestamptz NOT NULL,
    PRIMARY KEY (user_id, key)
);

CREATE TABLE events (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    type            text  NOT NULL,
    payload         jsonb NOT NULL,
    created_at      timestamptz NOT NULL,
    attempts        int   NOT NULL DEFAULT 0,
    next_attempt_at timestamptz,
    delivered_at    timestamptz,
    last_error      text
);
CREATE INDEX events_due ON events (next_attempt_at) WHERE next_attempt_at IS NOT NULL;
