-- hiveD agent bindings (ADR-0015): client keys with origin 'hived' name
-- the hive, colony and agent of a run token and hold no secret. At most
-- one binding of a hiveD agent is not revoked, across all owners.
ALTER TABLE client_keys DROP CONSTRAINT client_keys_origin_check;
ALTER TABLE client_keys
    ADD COLUMN hived_hive   text,
    ADD COLUMN hived_colony text,
    ADD COLUMN hived_agent  text;
ALTER TABLE client_keys ADD CONSTRAINT client_keys_origin_check
    CHECK (origin IN ('stdio', 'issued', 'hived'));
ALTER TABLE client_keys ADD CONSTRAINT client_keys_hived_check
    CHECK ((origin = 'hived') = (hived_hive IS NOT NULL AND hived_colony IS NOT NULL AND hived_agent IS NOT NULL));
CREATE UNIQUE INDEX client_keys_hived_active ON client_keys (hived_hive, hived_colony, hived_agent)
    WHERE origin = 'hived' AND status <> 'revoked';
