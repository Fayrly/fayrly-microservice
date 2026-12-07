-- One row per ticket unit, so every attendee gets their own QR token.
CREATE TABLE event_tickets (
    id              uuid PRIMARY KEY,
    order_id        uuid NOT NULL REFERENCES event_ticket_orders(id) ON DELETE CASCADE,
    event_id        uuid NOT NULL REFERENCES events(id),
    ticket_type_id  uuid NOT NULL REFERENCES event_ticket_types(id),
    token           text NOT NULL UNIQUE,
    attendee_name   text NOT NULL DEFAULT '',
    attendee_email  text NOT NULL DEFAULT '',
    attendee_phone  text NOT NULL DEFAULT '',
    source          text NOT NULL DEFAULT 'checkout',
    checked_in_at   timestamptz,
    checked_in_by   text,
    created_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX event_tickets_order_idx ON event_tickets (order_id);
CREATE INDEX event_tickets_event_idx ON event_tickets (event_id);

-- Backfill already paid orders: one ticket per unit, named after the buyer.
-- No email is sent for these; the QR is valid as soon as it is opened.
INSERT INTO event_tickets (id, order_id, event_id, ticket_type_id, token,
                           attendee_name, attendee_email, attendee_phone, source, created_at)
SELECT gen_random_uuid(), o.id, o.event_id, o.ticket_type_id,
       replace(gen_random_uuid()::text || gen_random_uuid()::text, '-', ''),
       split_part(o.buyer_email, '@', 1), o.buyer_email, '', 'backfill', o.created_at
FROM event_ticket_orders o
CROSS JOIN LATERAL generate_series(1, o.quantity) AS unit
WHERE o.status = 'paid';
