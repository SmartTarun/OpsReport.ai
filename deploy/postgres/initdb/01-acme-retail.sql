-- Acme Retail: an invented shop. Every person, address and order is made up.
SELECT setseed(0.42);

CREATE SCHEMA sales;
CREATE SCHEMA inventory;
COMMENT ON SCHEMA sales IS 'Online shop orders';

CREATE TABLE sales.customers (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  name text NOT NULL,
  email text NOT NULL UNIQUE,
  region text NOT NULL,
  loyalty_tier text,
  created_at timestamptz NOT NULL
);
COMMENT ON TABLE sales.customers IS 'Shop accounts (fictional)';
COMMENT ON COLUMN sales.customers.loyalty_tier IS 'Empty until the first 5 orders';

INSERT INTO sales.customers (name, email, region, loyalty_tier, created_at)
SELECT f || ' ' || l, lower(f || '.' || l || n) || '@example.com',
  (ARRAY['North','South','East','West'])[1 + floor(random() * 4)::int],
  (ARRAY['bronze','silver','gold',NULL,NULL])[1 + floor(random() * 5)::int],
  timestamptz '2025-01-01 08:00+00' + random() * interval '500 days'
FROM (SELECT n,
    (ARRAY['Ada','Ben','Chloe','Dev','Elif','Finn','Grace','Hugo','Ines','Jonas','Kira','Leo','Mina','Noor','Omar','Priya'])[1 + floor(random() * 16)::int] AS f,
    (ARRAY['Sample','Example','Demo','Placeholder','Mock','Testa','Fiction','Invented'])[1 + floor(random() * 8)::int] AS l
  FROM generate_series(1, 500) n) x;

CREATE TABLE inventory.products (
  sku text PRIMARY KEY,
  name text NOT NULL,
  category text NOT NULL,
  price numeric(10,2) NOT NULL CHECK (price > 0),
  attributes jsonb NOT NULL DEFAULT '{}'
);
INSERT INTO inventory.products (sku, name, category, price, attributes)
SELECT 'ACME-' || lpad(n::text, 3, '0'), adj || ' ' || noun, cat, round((5 + random() * 195)::numeric, 2), jsonb_build_object('colour', colour, 'weight_g', 100 + n * 35)
FROM (SELECT n,
    (ARRAY['Classic','Compact','Deluxe','Everyday','Foldable'])[1 + n % 5] AS adj,
    (ARRAY['Backpack','Kettle','Desk Lamp','Notebook','Water Bottle','Headphones','Umbrella','Chair'])[1 + n % 8] AS noun,
    (ARRAY['Travel','Kitchen','Home','Office','Travel','Electronics','Travel','Home'])[1 + n % 8] AS cat,
    (ARRAY['black','blue','green','red'])[1 + n % 4] AS colour
  FROM generate_series(1, 40) n) x;

CREATE TABLE inventory.stock (
  sku text NOT NULL REFERENCES inventory.products,
  warehouse text NOT NULL,
  quantity integer NOT NULL,
  counted_on date NOT NULL,
  PRIMARY KEY (sku, warehouse)
);
INSERT INTO inventory.stock
SELECT sku, w, floor(random() * 300)::int, date '2026-11-30' FROM inventory.products, unnest(ARRAY['Riverside','Hilltop']) w;

CREATE TABLE sales.orders (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  customer_id bigint NOT NULL REFERENCES sales.customers,
  status text NOT NULL,
  placed_at timestamptz NOT NULL,
  note text
);
INSERT INTO sales.orders (customer_id, status, placed_at, note)
SELECT 1 + floor(random() * 500)::int, (ARRAY['placed','paid','shipped','delivered','delivered','returned'])[1 + floor(random() * 6)::int],
  timestamptz '2026-06-01 00:00+00' + random() * interval '180 days', CASE WHEN n % 25 = 0 THEN 'Leave at reception' END
FROM generate_series(1, 5000) n;

CREATE TABLE sales.order_items (
  order_id bigint NOT NULL REFERENCES sales.orders,
  line integer NOT NULL,
  sku text NOT NULL REFERENCES inventory.products,
  quantity integer NOT NULL,
  unit_price numeric(10,2) NOT NULL,
  PRIMARY KEY (order_id, line)
);
INSERT INTO sales.order_items
SELECT x.id, x.line, p.sku, x.quantity, p.price
FROM (SELECT o.id, line, 1 + floor(random() * 4)::int AS quantity, 'ACME-' || lpad((1 + floor(random() * 40)::int)::text, 3, '0') AS sku
      FROM sales.orders o, generate_series(1, 2) line) x JOIN inventory.products p USING (sku);

CREATE VIEW sales.monthly_revenue AS
SELECT date_trunc('month', o.placed_at AT TIME ZONE 'UTC')::date AS month, count(DISTINCT o.id) AS orders, sum(i.quantity * i.unit_price) AS revenue
FROM sales.orders o JOIN sales.order_items i ON i.order_id = o.id WHERE o.status <> 'returned' GROUP BY 1;
COMMENT ON VIEW sales.monthly_revenue IS 'Revenue without returned orders';

-- Deliberately not granted to the reader: the console shows it as "no access".
CREATE TABLE sales.payment_tokens (order_id bigint PRIMARY KEY REFERENCES sales.orders, token text NOT NULL);

ANALYZE;

-- The role to use from Oprelease: it can read the shop's data and nothing else.
CREATE ROLE fde_reader LOGIN PASSWORD 'acme-reader-local-only' NOSUPERUSER NOCREATEDB NOCREATEROLE CONNECTION LIMIT 20;
GRANT CONNECT ON DATABASE acme_retail TO fde_reader;
GRANT USAGE ON SCHEMA sales, inventory TO fde_reader;
GRANT SELECT ON ALL TABLES IN SCHEMA sales, inventory TO fde_reader;
REVOKE ALL ON sales.payment_tokens FROM fde_reader;
