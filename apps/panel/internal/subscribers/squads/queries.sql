-- name: AllSquads :many
SELECT g.id, g.name, g.hwid_device_limit, g.routing_preset, g.custom_routing_preset_id,
       ARRAY(SELECT gp.profile_id::text FROM group_profiles gp
             WHERE gp.group_id = g.id ORDER BY gp.profile_id)::text[] AS profile_ids,
       ARRAY(SELECT gh.host_id::text FROM group_hosts gh
             WHERE gh.group_id = g.id ORDER BY gh.host_id)::text[] AS host_ids
FROM groups g
ORDER BY g.id;
