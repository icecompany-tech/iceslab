-- Synthetic catalog fixtures. Apply only on the isolated corerelease_test database.
INSERT INTO core_catalog_entries (id,name,name_key,adapter,source,repository) VALUES
('ca145111-0000-4000-8000-000000000007','Fixture Xray','fixture xray','xray','custom',NULL);
INSERT INTO xray_catalog_policies(catalog_id,repository,recommended) VALUES
('ca145111-0000-4000-8000-000000000007',NULL,'26.2.2');
INSERT INTO xray_catalog_versions(catalog_id,version,tag,origin,visibility,assets) VALUES
('ca145111-0000-4000-8000-000000000007','26.2.2','v26.2.2','custom','always',
jsonb_build_array(jsonb_build_object('arch','amd64','file','a.zip','url','https://github.com/example/testing/releases/download/v26.2.2/a.zip','sha256',repeat('1',64),'issue',NULL,'verified',true)));
INSERT INTO core_release_sources(engine,recommended) VALUES('hysteria','hy-fixture');
INSERT INTO catalog_releases(id,engine,label,version,origin,tag,revision,published,manifest,created_at) VALUES
('ca145111-0000-4000-8000-000000000008','hysteria','hy-fixture','2.3.2','custom',NULL,2,true,jsonb_build_array(jsonb_build_object('arch','arm64','file','hy','url','https://github.com/example/testing/releases/download/v2/hy','sha256',repeat('2',64),'verified',true)),'2026-11-10T01:00:00Z'),
('ca145111-0000-4000-8000-000000000009','hysteria','old-file','2.3.1','custom',NULL,1,true,jsonb_build_array(jsonb_build_object('arch','amd64','file','hy','sha256',repeat('3',64),'verified',true)),'2026-11-09T01:00:00Z');
INSERT INTO nodes(id,address,name,status,heartbeat_secret,updated_at,protocol,intended_engines,core_versions) VALUES
('ca145111-0000-4000-8000-000000000010','fixture.invalid','catalog-fixture','unknown','fixture',now(),'xray',ARRAY['xray','hysteria'],'{"xray":"ca145111-0000-4000-8000-000000000007@26.2.2"}');
