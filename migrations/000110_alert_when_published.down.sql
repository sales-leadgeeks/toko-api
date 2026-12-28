SET LOCAL lock_timeout = '5s';
DROP TRIGGER IF EXISTS trg_product_alert_published ON products;
DROP FUNCTION IF EXISTS product_alert_published();
