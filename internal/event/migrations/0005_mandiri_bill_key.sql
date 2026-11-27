ALTER TABLE event_ticket_orders
    ADD COLUMN IF NOT EXISTS bill_key    text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS biller_code text NOT NULL DEFAULT '';
