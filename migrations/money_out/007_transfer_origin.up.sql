-- 007_transfer_origin.up.sql (MOM orchestrator O1.1, T§7.4, T§10.1)
-- Who a transfer is for and what class of service it has, from the
-- command's optional origin. A transfer from before 007 reads as no client
-- and instant, the only class there was; its sla_deadline stays NULL.
BEGIN;

ALTER TABLE transfers
    ADD COLUMN client_id     TEXT        NOT NULL DEFAULT '' CHECK (client_id ~ '^[a-z0-9_-]{0,64}$'),
    ADD COLUMN service_class TEXT        NOT NULL DEFAULT 'instant' CHECK (service_class IN ('instant','standard','high_value')),
    ADD COLUMN sla_deadline  TIMESTAMPTZ;

COMMIT;
