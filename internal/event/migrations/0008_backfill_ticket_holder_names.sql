-- Orders created before 0006 have no buyer email, so the holder name copied from
-- it during the 0007 backfill is empty. Give those tickets a readable placeholder
-- instead of a blank name on the public verification page.
UPDATE event_tickets
SET attendee_name = 'Pemegang Tiket'
WHERE source = 'backfill' AND btrim(attendee_name) = '';
