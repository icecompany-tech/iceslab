-- +goose Up
CREATE SCHEMA IF NOT EXISTS panel;

CREATE TABLE panel.awg_devices (
    device_id uuid PRIMARY KEY,
    owner_id uuid NOT NULL,
    profile_id uuid NOT NULL,
    public_key text NOT NULL UNIQUE
        CHECK (public_key ~ '^[A-Za-z0-9+/]{42}[AEIMQUYcgkosw048]=$'
            AND public_key <> 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA='),
    peer_ip inet NOT NULL CHECK (family(peer_ip) = 4 AND masklen(peer_ip) = 32),
    revision bigint NOT NULL DEFAULT 1,
    revoked boolean NOT NULL DEFAULT false,
    UNIQUE (profile_id, peer_ip),
    CHECK ((revision = 1 AND NOT revoked) OR (revision = 2 AND revoked))
);

CREATE INDEX awg_devices_owner_profile ON panel.awg_devices (owner_id, profile_id, device_id);

-- +goose Down
DROP TABLE panel.awg_devices;
