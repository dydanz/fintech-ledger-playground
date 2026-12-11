BEGIN;

ALTER TABLE transfers
    DROP COLUMN routing_mode,
    DROP COLUMN routing_shadow;
DROP TABLE route_health;

COMMIT;
