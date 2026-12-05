DROP TABLE pmrg.registration_verifications;
DELETE FROM pmrg.outbox_events WHERE event_type = 'registration_verification';
