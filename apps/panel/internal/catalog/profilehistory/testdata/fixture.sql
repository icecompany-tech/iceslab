-- Synthetic fixtures. Standalone replay uses a fresh disposable database.
INSERT INTO profiles(id,name,protocol,config,enabled,updated_at) VALUES
('ca145111-0000-4000-8000-000000000001','Profile history legacy QA','xray','{"managedTestField":"excluded-fixture-value"}',true,'2026-12-10 01:02:03.456789Z'),
('ca145111-0000-4000-8000-000000000002','Profile history edited QA','xray','{"managedTestField":"excluded-fixture-value"}',true,'2026-12-10 01:02:03.456789Z'),
('ca145111-0000-4000-8000-000000000003','Profile history other QA','xray','{}',true,'2026-12-10 01:02:03.456789Z');
INSERT INTO profile_revisions(profile_id,revision,created_at,kind,source,actor_type,actor_name,restored_from,protected_version,document)
SELECT 'ca145111-0000-4000-8000-000000000002'::uuid,i,'2026-12-10 02:03:04.321Z'::timestamptz+i*interval '1 second',
CASE i WHEN 1 THEN 'created' WHEN 32 THEN 'restored' ELSE 'updated' END, CASE WHEN i%2=1 THEN 'console' ELSE NULL END,
CASE WHEN i%2=1 THEN 'apiToken' ELSE 'admin' END, CASE WHEN i IN (2,3) THEN NULL ELSE 'Fixture editor' END,CASE WHEN i=32 THEN 1 ELSE NULL END,CASE WHEN i=32 THEN 2 ELSE 1 END,
CASE WHEN i=32 THEN '{"name":"New","enabled":true,"description":null,"engine":"singbox","config":{"network":"raw","realityDest":"test.example","realityServerNames":["b","a"]}}'::jsonb
ELSE '{"name":"Old","enabled":true,"description":null,"engine":null,"config":{"network":"ws","path":"/old","realityServerNames":["a","b"]}}'::jsonb END
FROM generate_series(1,32) i;

