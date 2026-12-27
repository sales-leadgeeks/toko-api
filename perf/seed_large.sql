-- Fills a migrated, empty database with the volume of a store after some years, for
-- EXPLAIN and load tests. Never run it on a database that is used for anything else.
--
--   psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f perf/seed_large.sql
--
-- 2 stores (90 % of the rows in "default"), 20 000 products, 50 000 customers,
-- 300 000 orders over two years, 100 000 carts, 100 000 reviews. All passwords are
-- "password123". It takes about two minutes.

\set ON_ERROR_STOP 1
-- The migrations bring a few sample products.
DO $$ BEGIN
  IF (SELECT count(*) FROM products) > 100 THEN RAISE EXCEPTION 'the database is not empty'; END IF;
END $$;
SET session_replication_role = replica; -- no triggers and foreign-key checks while loading
DO $$ BEGIN PERFORM setseed(0.42); END $$;

INSERT INTO tenants(slug, name) VALUES ('default', 'Toko Kios'), ('second', 'Second') ON CONFLICT (slug) DO NOTHING;
CREATE TEMP TABLE store AS SELECT id, (slug = 'default') AS main FROM tenants WHERE slug IN ('default', 'second');
CREATE FUNCTION pg_temp.store_of(n int) RETURNS uuid LANGUAGE sql STABLE AS $$ SELECT id FROM store WHERE main = (n % 10 <> 0) $$;

INSERT INTO categories(name, slug, tenant_id) SELECT 'Kategori ' || n, 'kategori-' || n, pg_temp.store_of(n) FROM generate_series(1, 200) n;
INSERT INTO brands(name, slug, tenant_id) SELECT 'Merek ' || n, 'merek-' || n, pg_temp.store_of(n) FROM generate_series(1, 300) n;
CREATE TEMP TABLE cat AS SELECT id, tenant_id, row_number() OVER (PARTITION BY tenant_id ORDER BY id) AS n, count(*) OVER (PARTITION BY tenant_id) AS total FROM categories;
CREATE TEMP TABLE brn AS SELECT id, tenant_id, row_number() OVER (PARTITION BY tenant_id ORDER BY id) AS n, count(*) OVER (PARTITION BY tenant_id) AS total FROM brands;

CREATE TEMP TABLE word(n int, w text);
INSERT INTO word SELECT ordinality, w FROM unnest(ARRAY['Kaos','Kemeja','Celana','Jaket','Sepatu','Sandal','Tas','Topi','Jam','Kacamata','Lampu','Meja','Kursi','Rak','Panci','Gelas','Piring','Sendok','Kabel','Mouse','Keyboard','Monitor','Laptop','Tablet','Buku','Pensil','Tinta','Kopi','Teh','Gula','Madu','Sabun','Sampo','Handuk','Bantal','Selimut','Karpet','Tirai','Ember','Sapu']) WITH ORDINALITY u(w, ordinality);

INSERT INTO products(tenant_id, title, slug, description, brand_id, category_id, price, compare_at, in_stock, status, badges, created_at)
SELECT t.id, a.w || ' ' || b.w || ' ' || x.i, 'produk-' || x.i, 'Bahan ' || b.w || ' untuk ' || a.w || ', nyaman dipakai setiap hari.',
       brn.id, cat.id, (10 + (random() * 990)::int) * 1000, CASE WHEN x.i % 5 = 0 THEN 1200000 END, x.i % 12 <> 0,
       CASE WHEN x.i % 25 = 0 THEN 'draft' ELSE 'published' END, CASE WHEN x.i % 7 = 0 THEN ARRAY['new'] ELSE '{}' END, now() - random() * interval '730 days'
FROM generate_series(1, 20000) x(i)
JOIN LATERAL (SELECT pg_temp.store_of(x.i) AS id) t ON true
JOIN word a ON a.n = 1 + x.i % 40
JOIN word b ON b.n = 1 + (x.i / 40) % 40
JOIN cat ON cat.tenant_id = t.id AND cat.n = 1 + x.i % cat.total
JOIN brn ON brn.tenant_id = t.id AND brn.n = 1 + x.i % brn.total;
INSERT INTO product_variants(product_id, tenant_id, sku, price, stock, attributes, weight_gram)
SELECT p.id, p.tenant_id, p.slug || '-' || v, p.price + v * 1000, CASE WHEN p.in_stock THEN (random() * 200)::int ELSE 0 END, jsonb_build_object('ukuran', v), 300
FROM products p, generate_series(1, 3) v;
INSERT INTO product_images(product_id, url, sort_order) SELECT p.id, 'https://img.example.test/' || p.slug || '-' || i || '.jpg', i FROM products p, generate_series(0, 2) i;

-- Titles go through the search triggers once more, with triggers on.
SET session_replication_role = DEFAULT;
UPDATE products SET title = title;
SET session_replication_role = replica;

INSERT INTO users(name, email, password_hash, roles, email_verified_at, created_at)
SELECT 'Pelanggan ' || n, 'c' || n || '@example.test', '$argon2id$v=19$m=65536,t=3,p=2$c2VlZHNlZWRzZWVkc2VlZA$AAAA', '{customer}', now(), now() - random() * interval '730 days'
FROM generate_series(1, 50000) n;
CREATE TEMP TABLE usr AS SELECT id, row_number() OVER (ORDER BY id) AS n FROM users WHERE email LIKE 'c%@example.test';
CREATE UNIQUE INDEX ON usr(n);
ANALYZE usr; -- autovacuum never sees temporary tables
INSERT INTO tenant_memberships(tenant_id, user_id, role, status) SELECT pg_temp.store_of(n::int), id, 'CUSTOMER', 'ACTIVE' FROM usr;

CREATE TEMP TABLE prd AS SELECT v.id AS variant_id, p.id AS product_id, p.tenant_id, p.title, p.slug, v.price, row_number() OVER (PARTITION BY p.tenant_id ORDER BY v.id) AS n, count(*) OVER (PARTITION BY p.tenant_id) AS total FROM product_variants v JOIN products p ON p.id = v.product_id;
CREATE UNIQUE INDEX ON prd(tenant_id, n);
ANALYZE prd;
CREATE TEMP TABLE total AS SELECT tenant_id, max(total) AS total FROM prd GROUP BY 1;

CREATE TEMP TABLE ord AS
SELECT gen_random_uuid() AS id, u.id AS user_id, pg_temp.store_of(u.n::int) AS tenant_id, x.n, now() - (random() ^ 2) * interval '730 days' AS at,
       (CASE WHEN r < 0.80 THEN 'DELIVERED' WHEN r < 0.84 THEN 'SHIPPED' WHEN r < 0.87 THEN 'PAID' WHEN r < 0.88 THEN 'PACKED' WHEN r < 0.94 THEN 'EXPIRED' WHEN r < 0.995 THEN 'CANCELLED' ELSE 'PENDING_PAYMENT' END)::order_status AS status
FROM (SELECT n, random() AS r, 1 + floor((random() ^ 2) * 49999)::bigint AS who FROM generate_series(1, 300000) n) x JOIN usr u ON u.n = x.who;
ANALYZE ord;
INSERT INTO orders(id, user_id, tenant_id, status, currency, pricing_subtotal, pricing_total, created_at, updated_at, order_number)
SELECT id, user_id, tenant_id, status, 'IDR', 200000, 220000, at, at + interval '1 day', 'ORD-' || to_char(at, 'YYYYMMDD') || '-' || n FROM ord;
INSERT INTO order_items(order_id, product_id, variant_id, title, slug, qty, unit_price, subtotal)
SELECT o.id, p.product_id, p.variant_id, p.title, p.slug, 1, p.price, p.price
FROM (SELECT ord.id, ord.tenant_id, 1 + abs(hashint8(ord.n * 7 + i)::bigint) % (CASE WHEN ord.n % 3 = 0 THEN 500 ELSE t.total END) AS pick
      FROM ord CROSS JOIN generate_series(1, 2) i JOIN total t ON t.tenant_id = ord.tenant_id) o
JOIN prd p ON p.tenant_id = o.tenant_id AND p.n = o.pick;
ANALYZE order_items;
INSERT INTO payments(order_id, tenant_id, provider, status, amount, channel, created_at, updated_at, expires_at)
SELECT id, tenant_id, 'midtrans', (CASE status WHEN 'EXPIRED' THEN 'EXPIRED' WHEN 'CANCELLED' THEN 'FAILED' WHEN 'PENDING_PAYMENT' THEN 'PENDING' ELSE 'PAID' END)::payment_status, 220000, 'bank_transfer', at, at, at + interval '1 day' FROM ord;
INSERT INTO inventory_reservations(tenant_id, order_id, product_id, variant_id, qty, status, expires_at, created_at)
SELECT o.tenant_id, o.id, i.product_id, i.variant_id, sum(i.qty), (CASE WHEN o.status IN ('EXPIRED', 'CANCELLED') THEN 'RELEASED' WHEN o.status = 'PENDING_PAYMENT' THEN 'RESERVED' ELSE 'COMMITTED' END)::inventory_reservation_status, o.at + interval '1 day', o.at
FROM ord o JOIN order_items i ON i.order_id = o.id GROUP BY o.tenant_id, o.id, i.product_id, i.variant_id, o.status, o.at;
INSERT INTO shipments(order_id, tenant_id, status, courier, tracking_number, last_event_at) SELECT id, tenant_id, (CASE status WHEN 'DELIVERED' THEN 'DELIVERED' ELSE 'SHIPPED' END)::shipment_status, 'jne', 'JNE' || n, at + interval '3 days' FROM ord WHERE status IN ('DELIVERED', 'SHIPPED');
INSERT INTO domain_events(topic, aggregate_id, payload, tenant_id, occurred_at, dispatched_at) SELECT t, id, '{}', tenant_id, at, at FROM ord CROSS JOIN unnest(ARRAY['order.created', 'order.paid']) t;
INSERT INTO notifications(tenant_id, user_id, type, title, body, created_at, read_at) SELECT tenant_id, user_id, 'order_paid', 'Pembayaran diterima', '', at, CASE WHEN n % 3 <> 0 THEN at END FROM ord;

INSERT INTO reviews(product_id, user_id, rating, comment, tenant_id, created_at)
SELECT DISTINCT ON (p.product_id, u.id) p.product_id, u.id, 1 + (random() * 4)::int, 'Bagus', p.tenant_id, now() - random() * interval '700 days'
FROM (SELECT x.n, t.tenant_id, 1 + (x.n * 31) % t.total AS pick FROM generate_series(1, 100000) x(n) JOIN total t ON t.tenant_id = pg_temp.store_of(x.n)) r
JOIN usr u ON u.n = 1 + (r.n * 7919::bigint) % 50000 JOIN prd p ON p.tenant_id = r.tenant_id AND p.n = r.pick ON CONFLICT DO NOTHING;
CREATE TEMP TABLE crt AS SELECT gen_random_uuid() AS id, u.id AS user_id, pg_temp.store_of(x.n) AS tenant_id, x.n, now() - random() * interval '60 days' AS at FROM generate_series(1, 100000) x(n) LEFT JOIN usr u ON u.n = x.n;
INSERT INTO carts(id, user_id, anon_id, tenant_id, created_at, updated_at, expires_at) SELECT id, user_id, CASE WHEN user_id IS NULL THEN 'anon-' || n END, tenant_id, at, at, at + interval '7 days' FROM crt;
ANALYZE crt;
INSERT INTO cart_items(cart_id, product_id, variant_id, title, slug, qty, unit_price, subtotal) SELECT c.id, p.product_id, p.variant_id, p.title, p.slug, 1, p.price, p.price FROM crt c JOIN total t ON t.tenant_id = c.tenant_id JOIN prd p ON p.tenant_id = c.tenant_id AND p.n = 1 + c.n % t.total;
INSERT INTO favorites(tenant_id, user_id, product_id) SELECT DISTINCT p.tenant_id, u.id, p.product_id FROM usr u JOIN total t ON t.tenant_id = pg_temp.store_of(u.n::int) JOIN prd p ON p.tenant_id = t.tenant_id AND p.n = 1 + (u.n * 13) % t.total ON CONFLICT DO NOTHING;
INSERT INTO user_privacy_preferences(user_id, cart_reminders) SELECT id, n % 4 = 0 FROM usr;

-- The trigger that keeps them was off.
INSERT INTO product_ratings(product_id, tenant_id, reviews, stars)
SELECT r.product_id, p.tenant_id, count(*), sum(r.rating) FROM reviews r JOIN products p ON p.id = r.product_id GROUP BY 1, 2;

SET session_replication_role = DEFAULT;
VACUUM ANALYZE;
