SET LOCAL lock_timeout = '5s';
-- Alerts wait while their product is not published. When it is, look at them again: it may
-- have become cheaper or available meanwhile.
CREATE OR REPLACE FUNCTION product_alert_published() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO product_alert_events (tenant_id, product_id, variant_id, alert_type)
    SELECT DISTINCT s.tenant_id, s.product_id, NULL::uuid, s.alert_type
    FROM product_alert_subscriptions s
    WHERE s.tenant_id = NEW.tenant_id AND s.product_id = NEW.id AND s.notified_at IS NULL;
    RETURN NULL;
END;
$$;

-- OR REPLACE lets the shop go on reading; dropping it first would not.
CREATE OR REPLACE TRIGGER trg_product_alert_published
    AFTER UPDATE OF status ON products
    FOR EACH ROW
    WHEN (OLD.status <> 'published' AND NEW.status = 'published')
    EXECUTE FUNCTION product_alert_published();
