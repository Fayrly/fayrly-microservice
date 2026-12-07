ALTER TABLE event_ticket_orders ADD COLUMN IF NOT EXISTS buyer_email text NOT NULL DEFAULT '';
