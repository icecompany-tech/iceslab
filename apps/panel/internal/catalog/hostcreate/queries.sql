-- name: HostBinding :one
SELECT b.id, b.node_id, b.port, b.public_port, p.protocol, p.config, p.engine
FROM profile_node_bindings b JOIN profiles p ON p.id = b.profile_id
WHERE b.id = @id FOR SHARE OF b,p;

-- name: HostProfile :one
SELECT protocol, config, engine, awg_protocol FROM profiles WHERE id = @id FOR SHARE;

-- name: BindingAtPort :one
SELECT id, public_port FROM profile_node_bindings
WHERE profile_id = @profile_id AND node_id = @node_id AND port = @port
ORDER BY id LIMIT 1 FOR SHARE;

-- name: BindingSocketOwner :one
SELECT p.name FROM profile_node_bindings b JOIN profiles p ON p.id = b.profile_id
WHERE b.node_id = @node_id AND b.port = @port AND b.transport = @transport FOR SHARE OF b,p;

-- name: InsertHostBinding :one
INSERT INTO profile_node_bindings (profile_id,node_id,port,transport,enabled)
VALUES (@profile_id,@node_id,@port,@transport,true)
ON CONFLICT (node_id,port,transport) DO NOTHING
RETURNING id;

-- name: InsertHost :one
INSERT INTO hosts (binding_id,remark,priority,enabled,address_override,port_override,sni_override,
host_header_override,path_override,fingerprint_override,alpn,allow_insecure,security_layer,
disable_for_formats,server_description,is_hidden,updated_at)
VALUES (@binding_id,@remark,@priority,@enabled,sqlc.narg(address_override),sqlc.narg(port_override),
sqlc.narg(sni_override),sqlc.narg(host_header_override),sqlc.narg(path_override),sqlc.narg(fingerprint_override),
@alpn,@allow_insecure,@security_layer,@disable_for_formats,sqlc.narg(server_description),@is_hidden,now())
RETURNING id,created_at,updated_at;

-- name: OccupiedAdapters :many
SELECT b.id AS binding_id,p.id AS profile_id,p.name,p.protocol,p.engine,p.awg_protocol,

jsonb_build_object('mtu', p.config -> 'mtu', 'subnet', p.config -> 'subnet') AS config,
jsonb_build_object('mtu', b.overrides -> 'mtu', 'hasMtu', COALESCE(b.overrides ? 'mtu', false)) AS overrides,
COALESCE((SELECT h.remark FROM hosts h WHERE h.binding_id = b.id ORDER BY h.priority ASC LIMIT 1),p.name)::text AS held_by
FROM profile_node_bindings b JOIN profiles p ON p.id = b.profile_id WHERE b.node_id = @node_id AND p.protocol = @protocol;

-- name: LockHostForRemoval :one
SELECT b.id AS binding_id, b.node_id FROM profile_node_bindings b
JOIN hosts h ON h.binding_id=b.id WHERE h.id=$1 FOR UPDATE OF b,h;

-- name: RemoveHost :exec
DELETE FROM hosts WHERE id=$1;

-- name: RemoveEmptyHostBinding :exec
DELETE FROM profile_node_bindings b WHERE b.id=$1
AND NOT EXISTS (SELECT 1 FROM hosts h WHERE h.binding_id=b.id);

-- name: HostEditScope :one
SELECT b.profile_id,b.node_id FROM hosts h JOIN profile_node_bindings b ON b.id=h.binding_id WHERE h.id= @id;

-- name: BindingEditScope :one
SELECT profile_id,node_id FROM profile_node_bindings WHERE id= @id;

-- name: LockHostScopeNode :one
SELECT name FROM nodes WHERE id= @id FOR UPDATE;

-- name: EditableHost :one
SELECT sqlc.embed(h),b.profile_id,b.node_id,b.port,b.public_port,b.overrides,p.name AS profile_name FROM hosts h
JOIN profile_node_bindings b ON b.id=h.binding_id JOIN profiles p ON p.id=b.profile_id
WHERE h.id= @id FOR UPDATE OF b,h;

-- name: CountBindingHosts :one
SELECT count(*)::int FROM hosts WHERE binding_id= @id;

-- name: SplitHostBinding :one
INSERT INTO profile_node_bindings(profile_id,node_id,port,transport,enabled,public_host,public_port,overrides)
SELECT profile_id,node_id,@port::int,@transport::text,enabled,public_host,NULL,COALESCE(overrides,'null'::jsonb)
FROM profile_node_bindings AS source WHERE source.id = @source
ON CONFLICT (node_id,port,transport) DO NOTHING RETURNING id;

-- name: MoveHostBinding :exec
UPDATE profile_node_bindings SET port= @port::int,transport= @transport::text,
 public_port=CASE WHEN public_port=port THEN NULL ELSE public_port END,
 updated_at=date_trunc('milliseconds',clock_timestamp()),link_changed_at=date_trunc('milliseconds',clock_timestamp())
WHERE id= @id;

-- name: EditHost :one
UPDATE hosts SET binding_id= @binding_id,remark= @remark,priority= @priority,enabled= @enabled,address_override=sqlc.narg(address_override),
 port_override=sqlc.narg(port_override),sni_override=sqlc.narg(sni_override),host_header_override=sqlc.narg(host_header_override),
 path_override=sqlc.narg(path_override),fingerprint_override=sqlc.narg(fingerprint_override),alpn= @alpn::text[],
 allow_insecure= @allow_insecure,security_layer= @security_layer,disable_for_formats= @disable_for_formats::text[],server_description=sqlc.narg(server_description),
 is_hidden= @is_hidden,updated_at=CASE WHEN @touched::bool THEN date_trunc('milliseconds',clock_timestamp()) ELSE updated_at END,
 link_changed_at=CASE WHEN @changed::bool THEN date_trunc('milliseconds',clock_timestamp()) ELSE link_changed_at END
WHERE id= @id RETURNING updated_at;

-- name: LockBulkReceipt :one
SELECT digest, result, created_at FROM host_bulk_receipts
WHERE actor_key = @actor_key AND request_key = @request_key FOR UPDATE;

-- name: DeleteBulkReceipt :exec
DELETE FROM host_bulk_receipts WHERE actor_key = @actor_key AND request_key = @request_key;

-- name: InsertBulkReceipt :one
INSERT INTO host_bulk_receipts (actor_key, request_key, digest, result)
VALUES (@actor_key, @request_key, @digest, @result::jsonb)
ON CONFLICT (actor_key, request_key) DO NOTHING
RETURNING true AS inserted;

-- name: CompleteBulkReceipt :execrows
UPDATE host_bulk_receipts SET result = @result::jsonb
WHERE actor_key = @actor_key AND request_key = @request_key;
