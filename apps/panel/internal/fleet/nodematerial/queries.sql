-- name: CompleteAuthority :one
SELECT * FROM keygen_ca WHERE id = 1 AND panel_client_cert_pem IS NOT NULL AND panel_client_key_pem IS NOT NULL FOR SHARE;

-- name: LockAuthority :one
SELECT * FROM keygen_ca WHERE id = 1 FOR UPDATE;

-- name: InsertAuthority :execrows
INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem) VALUES(1,$1,$2,$3,$4)
ON CONFLICT(id) DO NOTHING;

-- name: BackfillPanelClient :execrows
UPDATE keygen_ca SET panel_client_cert_pem=$1,panel_client_key_pem=$2 WHERE id=1
AND panel_client_cert_pem IS NULL AND panel_client_key_pem IS NULL;
