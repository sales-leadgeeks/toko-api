-- Support tickets. is_staff callers see every ticket of the store, customers their
-- own.

-- name: CreateSupportTicket :one
INSERT INTO support_tickets (tenant_id, user_id, order_id, subject)
VALUES (sqlc.arg(tenant_id), sqlc.arg(user_id), sqlc.narg(order_id), sqlc.arg(subject))
RETURNING id;

-- name: ListSupportTickets :many
-- unread counts the messages of the other side after the last sign that this side
-- read the ticket: it said so, or it wrote. Staff who deleted their account have no
-- author_id any more; the customer always has one.
WITH page AS (
  SELECT * FROM support_tickets x
  WHERE x.tenant_id = sqlc.arg(tenant_id) AND (sqlc.arg(is_staff)::boolean OR x.user_id = sqlc.arg(user_id))
    AND (sqlc.narg(status)::text IS NULL OR x.status = sqlc.narg(status)::text)
  ORDER BY x.updated_at DESC, x.id
  LIMIT sqlc.narg(limit_value)::int OFFSET sqlc.arg(offset_value)::int
)
SELECT t.id, t.subject, t.status, t.priority, t.order_id, t.created_at, t.updated_at,
       m.last_message_at::timestamptz AS last_message_at, m.unread
FROM page t
CROSS JOIN LATERAL (
  SELECT max(x.created_at) AS last_message_at,
         count(*) FILTER (WHERE (x.author_id IS NOT DISTINCT FROM t.user_id) = sqlc.arg(is_staff)::boolean AND x.created_at > GREATEST(
           CASE WHEN sqlc.arg(is_staff)::boolean THEN t.staff_read_at ELSE t.customer_read_at END,
           (SELECT max(own.created_at) FROM support_messages own
            WHERE own.ticket_id = t.id AND (own.author_id IS NOT DISTINCT FROM t.user_id) <> sqlc.arg(is_staff)::boolean),
           '-infinity'::timestamptz)) AS unread
  FROM support_messages x WHERE x.ticket_id = t.id
) m
ORDER BY t.updated_at DESC, t.id;

-- name: CountSupportTickets :one
SELECT COUNT(*) FROM support_tickets t
WHERE t.tenant_id = sqlc.arg(tenant_id) AND (sqlc.arg(is_staff)::boolean OR t.user_id = sqlc.arg(user_id))
  AND (sqlc.narg(status)::text IS NULL OR t.status = sqlc.narg(status)::text);

-- name: GetSupportTicket :one
SELECT id, user_id, status FROM support_tickets
WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id) AND (sqlc.arg(is_staff)::boolean OR user_id = sqlc.arg(user_id));

-- name: LockSupportTicket :one
-- Messages of a ticket are written one after the other, so their times are in the
-- order they become visible.
SELECT id, user_id, status FROM support_tickets
WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id) AND (sqlc.arg(is_staff)::boolean OR user_id = sqlc.arg(user_id))
FOR UPDATE;

-- name: AddSupportMessage :one
INSERT INTO support_messages (ticket_id, author_id, body, created_at)
VALUES (sqlc.arg(ticket_id), sqlc.arg(author_id), sqlc.arg(body), clock_timestamp())
RETURNING id;

-- name: SetSupportTicketStatus :execrows
UPDATE support_tickets SET status = sqlc.arg(status), updated_at = now()
WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id);

-- name: MarkSupportTicketRead :execrows
UPDATE support_tickets
SET staff_read_at = CASE WHEN sqlc.arg(is_staff)::boolean THEN clock_timestamp() ELSE staff_read_at END,
    customer_read_at = CASE WHEN sqlc.arg(is_staff)::boolean THEN customer_read_at ELSE clock_timestamp() END
WHERE id = sqlc.arg(id) AND tenant_id = sqlc.arg(tenant_id) AND (sqlc.arg(is_staff)::boolean OR user_id = sqlc.arg(user_id));

-- name: ListSupportMessages :many
-- The last 200, but not more than about 200,000 characters. after is the message the reader
-- already has.
SELECT latest.id, latest.ticket_id, latest.author_id, latest.body, latest.created_at, latest.by_customer
FROM (
  SELECT m.id, m.ticket_id, m.author_id, m.body, m.created_at, (m.author_id IS NOT DISTINCT FROM t.user_id)::boolean AS by_customer,
         sum(length(m.body)) OVER (ORDER BY m.created_at DESC, m.id DESC) - length(m.body) AS newer
  FROM support_messages m
  JOIN support_tickets t ON t.id = m.ticket_id
  WHERE m.ticket_id = sqlc.arg(ticket_id) AND t.tenant_id = sqlc.arg(tenant_id)
    AND (sqlc.narg(after)::uuid IS NULL
         OR (m.created_at, m.id) > (SELECT a.created_at, a.id FROM support_messages a WHERE a.id = sqlc.narg(after)::uuid AND a.ticket_id = m.ticket_id))
  ORDER BY m.created_at DESC, m.id DESC
  LIMIT 200
) latest
WHERE latest.newer < 200000
ORDER BY latest.created_at, latest.id;

-- name: SupportTicketStates :many
-- What the event streams watch. The streams checked who may read these tickets.
SELECT t.id, t.status, t.updated_at, t.customer_read_at, t.staff_read_at,
       (SELECT m.id FROM support_messages m WHERE m.ticket_id = t.id ORDER BY m.created_at DESC, m.id DESC LIMIT 1) AS last_message_id
FROM support_tickets t
WHERE t.id = ANY(sqlc.arg(ids)::uuid[]);

-- name: SupportMessageExists :one
SELECT EXISTS (SELECT 1 FROM support_messages WHERE id = sqlc.arg(id) AND ticket_id = sqlc.arg(ticket_id));
