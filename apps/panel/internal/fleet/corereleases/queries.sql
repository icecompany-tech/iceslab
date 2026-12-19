-- name: InventoryInputs :one
SELECT jsonb_build_object(
 'entries', (SELECT COALESCE(jsonb_agg(jsonb_build_object('id',id,'name',name,'adapter',adapter,'source',source,'repository',repository) ORDER BY created_at,id),'[]') FROM core_catalog_entries),
 'policies', (SELECT COALESCE(jsonb_object_agg(catalog_id,jsonb_build_object('recommended',recommended,'repository',repository)),'{}') FROM xray_catalog_policies),
 'label', (SELECT recommended FROM core_release_sources WHERE engine='hysteria'),
 'hysteria', (SELECT jsonb_build_object('label',r.label,'repository',r.repository,'manifest',r.manifest) FROM catalog_releases r JOIN core_release_sources s ON s.engine=r.engine AND s.recommended=r.label WHERE r.engine='hysteria' AND r.published),
 'nodes', (SELECT COALESCE(jsonb_agg(jsonb_build_object('protocol',protocol,'singbox',singbox_engine,'intended',intended_engines,'versions',core_versions,'recipes',core_recipes)),'[]') FROM nodes WHERE deleted_at IS NULL)
)::jsonb AS data;

-- name: CreateCatalogEntry :one
INSERT INTO core_catalog_entries(id,name,name_key,adapter,source,repository) VALUES(gen_random_uuid(),$1,$2,$3,$4,$5)
ON CONFLICT DO NOTHING RETURNING id;

-- name: HysteriaSources :one
SELECT repository,enabled,prereleases,auto_publish,interval_hours,recommended,checked_at,last_error FROM core_release_sources WHERE engine='hysteria';

-- name: InitHysteria :exec
INSERT INTO core_release_sources(engine) VALUES('hysteria') ON CONFLICT DO NOTHING;

-- name: HysteriaReleases :many
SELECT id,label,version,origin,tag,repository,published,issue,revision,manifest FROM catalog_releases
WHERE engine='hysteria' ORDER BY created_at DESC;

-- name: SetHysteriaSource :execrows
UPDATE core_release_sources SET repository = @repo, enabled = @enabled, prereleases = @prereleases, auto_publish = @publish,interval_hours = @hours,
checked_at=CASE WHEN repository <> @repo THEN NULL ELSE checked_at END, last_error=CASE WHEN repository <> @repo THEN NULL ELSE last_error END
WHERE engine='hysteria' AND (lease_until IS NULL OR lease_until < statement_timestamp());

-- name: SetHysteriaRecommendation :exec
UPDATE core_release_sources SET recommended=$1 WHERE engine='hysteria';

-- name: PublishHysteria :execrows
UPDATE catalog_releases SET published=true,revision=revision+1 WHERE id=$1 AND engine='hysteria' AND NOT published AND revision=$2;

-- name: ManagedEntry :one
SELECT id,name,adapter,source,repository FROM core_catalog_entries WHERE id=$1;
-- name: WizardEntries :many
SELECT id,name,adapter,source,repository FROM core_catalog_entries WHERE adapter=$1 ORDER BY name_key,id;
-- name: ManagedPolicy :one
SELECT repository,enabled,prereleases,interval_hours,arches,recommended,checked_at,last_run,last_error FROM xray_catalog_policies WHERE catalog_id=$1;
-- name: ManagedReleases :many
SELECT version,tag,repository,origin,visibility,assets FROM xray_catalog_versions WHERE catalog_id=$1 ORDER BY version;
-- name: InitManagedPolicy :exec
INSERT INTO xray_catalog_policies(catalog_id,repository,arches,recommended) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING;
-- name: LockManagedPolicy :one
SELECT catalog_id FROM xray_catalog_policies WHERE catalog_id=$1 FOR UPDATE;
-- name: SetManagedVisibility :exec
INSERT INTO xray_catalog_versions(catalog_id,version,origin,tag,repository,visibility) VALUES($1,$2,$3,$4,$5,$6)
ON CONFLICT(catalog_id,version) DO UPDATE SET visibility=excluded.visibility;
-- name: SetManagedRecommendation :exec
UPDATE xray_catalog_policies SET recommended=$2 WHERE catalog_id=$1;
-- name: SetManagedSource :execrows
UPDATE xray_catalog_policies SET repository = @repo, enabled = @enabled, prereleases = @prereleases, interval_hours = @hours, arches = @arches,
checked_at=CASE WHEN lower(repository) IS DISTINCT FROM lower(@repo) THEN NULL ELSE checked_at END,
last_run=CASE WHEN lower(repository) IS DISTINCT FROM lower(@repo) THEN NULL ELSE last_run END,
last_error=CASE WHEN lower(repository) IS DISTINCT FROM lower(@repo) THEN NULL ELSE last_error END
WHERE catalog_id = @id AND (lease_until IS NULL OR lease_until<=statement_timestamp());
-- name: SaveCustomManagedVersion :exec
INSERT INTO xray_catalog_versions(catalog_id,version,origin,tag,visibility,assets) VALUES($1,$2,'custom',$3,$4,$5)
ON CONFLICT(catalog_id,version) DO UPDATE SET assets=excluded.assets;


-- name: LockHyRelease :one
SELECT id,label,version,origin,tag,repository,published,issue,revision,manifest FROM catalog_releases WHERE id=$1 AND engine='hysteria' FOR UPDATE;
-- name: SaveHysteriaDraft :execrows
UPDATE catalog_releases SET label = @label,version = @version,manifest = @manifest,published = @published,issue = sqlc.narg(issue),revision=revision+1 WHERE id = @id AND revision = @revision AND engine='hysteria';
-- name: InsertHysteriaDraft :one
INSERT INTO catalog_releases(id,engine,origin,label,version,manifest,published,issue)VALUES(gen_random_uuid(),'hysteria','custom',$1,$2,$3,$4,$5) RETURNING id;


-- name: ManagedLeaseInfo :one
SELECT scan_id,lease_until FROM xray_catalog_policies WHERE catalog_id=$1;
-- name: StartManagedScan :execrows
UPDATE xray_catalog_policies SET scan_id=$2, lease_until=statement_timestamp()+interval '10 minutes'
WHERE catalog_id=$1 AND (lease_until IS NULL OR lease_until<=statement_timestamp());
-- name: FinishManagedScan :exec
UPDATE xray_catalog_policies SET checked_at=statement_timestamp(),last_run=$3,last_error=$4,lease_until=NULL,scan_id=NULL WHERE catalog_id=$1 AND scan_id=$2;
-- name: UpdateManagedRun :exec
UPDATE xray_catalog_policies SET last_run=$2 WHERE catalog_id=$1;
-- name: DiscoverManaged :exec
INSERT INTO xray_catalog_versions(catalog_id,version,tag,repository,assets,origin,visibility)
VALUES($1,$2,$3,$4,$5,'discovered','auto') ON CONFLICT DO NOTHING;
-- name: RegisterManaged :exec
INSERT INTO xray_catalog_versions(catalog_id,version,tag,repository,assets,origin,visibility)
VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(catalog_id,version) DO UPDATE SET assets=excluded.assets,origin=excluded.origin,visibility=excluded.visibility;
-- name: StartHyScan :execrows
UPDATE core_release_sources SET scan_id=$1,lease_until=statement_timestamp()+interval '10 minutes' WHERE engine='hysteria' AND (lease_until IS NULL OR lease_until<statement_timestamp());
-- name: HeartbeatHyScan :execrows
UPDATE core_release_sources SET lease_until=statement_timestamp()+interval '10 minutes' WHERE engine='hysteria' AND scan_id=$1;
-- name: FinishHyScan :exec
UPDATE core_release_sources SET checked_at=CASE WHEN sqlc.narg(issue)::text IS NULL THEN sqlc.arg(started)::timestamptz ELSE checked_at END,last_error=sqlc.narg(issue),lease_until=NULL,scan_id=NULL WHERE engine='hysteria' AND scan_id=sqlc.arg(lease);
-- name: HyTracked :many
SELECT source_key,published,issue FROM catalog_releases WHERE engine='hysteria' AND origin='github' AND lower(repository)=lower(sqlc.arg(repo)::text);
-- name: HySourceRelease :one
SELECT id,version,revision,published,issue,manifest FROM catalog_releases WHERE source_key=$1 FOR UPDATE;
-- name: RefreshHyRelease :exec
UPDATE catalog_releases SET manifest=$2,issue=$3,published=$4,revision=revision+1 WHERE id=$1 AND NOT published;
-- name: MarkHyIssue :exec
UPDATE catalog_releases SET issue=$2 WHERE id=$1 AND published;
-- name: DiscoverHyRelease :exec
INSERT INTO catalog_releases(id,engine,origin,label,version,source_key,tag,repository,manifest,published,issue)
VALUES(gen_random_uuid(),'hysteria','github',CASE WHEN EXISTS(SELECT 1 FROM catalog_releases WHERE engine='hysteria' AND label = @version) THEN @fallback::text ELSE @version END,@version,@key,@tag,@repo,@manifest,@published,sqlc.narg(issue));


-- name: DueManagedCatalogs :many
SELECT catalog_id FROM xray_catalog_policies WHERE enabled ORDER BY catalog_id;

-- name: ReadNodeCoreRecipes :one
SELECT core_recipes FROM nodes WHERE id = sqlc.arg(id)::uuid AND deleted_at IS NULL;

-- name: LockNodeCoreRecipes :one
SELECT core_recipes FROM nodes WHERE id = sqlc.arg(id)::uuid AND deleted_at IS NULL FOR UPDATE;

-- name: UpdateNodeCoreRecipes :exec
UPDATE nodes SET core_recipes = sqlc.arg(recipes)::jsonb, updated_at=now() WHERE id = sqlc.arg(id)::uuid;
