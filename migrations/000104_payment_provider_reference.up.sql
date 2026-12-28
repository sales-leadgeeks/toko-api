SET LOCAL lock_timeout = '5s';
-- The id a payment has at the provider when it is not the id of the order. Midtrans takes
-- an order id for one payment only, so every further link of an order gets its own.
ALTER TABLE payments ADD COLUMN IF NOT EXISTS provider_reference text;
