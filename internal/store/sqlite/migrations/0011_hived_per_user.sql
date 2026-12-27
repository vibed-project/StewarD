-- Several users per hiveD agent (ADR-0015, amended): each owner may have
-- one binding of a hiveD agent that is not revoked, where before only one
-- owner could. A run token picks the binding of the person it names.
DROP INDEX client_keys_hived_active;
CREATE UNIQUE INDEX client_keys_hived_active ON client_keys (hived_hive, hived_colony, hived_agent, owner_id)
    WHERE origin = 'hived' AND status <> 'revoked';
