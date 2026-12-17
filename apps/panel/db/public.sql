-- CreateSchema
CREATE SCHEMA IF NOT EXISTS "public";

-- CreateTable
CREATE TABLE "binding_public_port_a150_backup" (
    "binding_id" UUID NOT NULL,
    "public_port" INTEGER NOT NULL,
    "saved_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "binding_public_port_a150_backup_pkey" PRIMARY KEY ("binding_id")
);

-- CreateTable
CREATE TABLE "host_port_override_a150_backup" (
    "host_id" UUID NOT NULL,
    "port_override" INTEGER NOT NULL,
    "saved_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "host_port_override_a150_backup_pkey" PRIMARY KEY ("host_id")
);

-- CreateTable
CREATE TABLE "admin_audit_events" (
    "id" BIGSERIAL NOT NULL,
    "at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "actor_kind" VARCHAR(16) NOT NULL,
    "actor_id" UUID,
    "actor_label" VARCHAR(64) NOT NULL,
    "action" VARCHAR(64) NOT NULL,
    "target_kind" VARCHAR(32) NOT NULL,
    "target_id" UUID,
    "target_label" VARCHAR(128) NOT NULL,
    "outcome" VARCHAR(16) NOT NULL,
    "refusal" VARCHAR(64),
    "detail" JSONB,
    "source_network" VARCHAR(64),

    CONSTRAINT "admin_audit_events_pkey" PRIMARY KEY ("id")
);

-- Durable idempotency receipts for transactional bulk host creation.
CREATE TABLE "host_bulk_receipts" (
    "actor_key" VARCHAR(128) NOT NULL,
    "request_key" VARCHAR(128) NOT NULL,
    "digest" CHAR(64) NOT NULL,
    "result" JSONB NOT NULL,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "host_bulk_receipts_pkey" PRIMARY KEY ("actor_key", "request_key")
);

-- CreateTable
CREATE TABLE "admin_users" (
    "id" UUID NOT NULL,
    "username" VARCHAR(64) NOT NULL,
    "password_hash" VARCHAR(128) NOT NULL,
    "role" VARCHAR(32) NOT NULL DEFAULT 'admin',
    "totp_secret" VARCHAR(64),
    "totp_enabled" BOOLEAN NOT NULL DEFAULT false,
    "totp_last_used_step" INTEGER,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL,
    "deleted_at" TIMESTAMPTZ(6),

    CONSTRAINT "admin_users_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "api_tokens" (
    "id" UUID NOT NULL,
    "name" VARCHAR(64) NOT NULL,
    "token_hash" VARCHAR(255) NOT NULL,
    "scopes" JSONB NOT NULL DEFAULT '[]',
    "operations" JSONB,
    "revision" INTEGER NOT NULL DEFAULT 1,
    "last_used_at" TIMESTAMPTZ(6),
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "created_by_admin_id" UUID,

    CONSTRAINT "api_tokens_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "keygen_ca" (
    "id" INTEGER NOT NULL DEFAULT 1,
    "cert_pem" TEXT NOT NULL,
    "private_key_pem" TEXT NOT NULL,
    "panel_client_cert_pem" TEXT,
    "panel_client_key_pem" TEXT,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "keygen_ca_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "cascades" (
    "id" UUID NOT NULL,
    "name" VARCHAR(64) NOT NULL,
    "enabled" BOOLEAN NOT NULL DEFAULT true,
    "mode" VARCHAR(16) NOT NULL DEFAULT 'chain',
    "hide_hops_from_sub" BOOLEAN NOT NULL DEFAULT true,
    "auto_profile" BOOLEAN NOT NULL DEFAULT false,
    "entry_policy_id" UUID,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL,
    "next_direction_tag" INTEGER NOT NULL DEFAULT 1,

    CONSTRAINT "cascades_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "cascade_hops" (
    "id" UUID NOT NULL,
    "cascade_id" UUID NOT NULL,
    "node_id" UUID NOT NULL,
    "position" INTEGER NOT NULL,
    "entry_protocol" VARCHAR(32),
    "link_protocol" VARCHAR(32),
    "link_config" JSONB,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "cascade_hops_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "cascade_positions" (
    "id" UUID NOT NULL,
    "cascade_id" UUID NOT NULL,
    "position" INTEGER NOT NULL,
    "entry_protocol" VARCHAR(32),
    "link_protocol" VARCHAR(32),
    "link_params" JSONB,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "cascade_positions_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "cascade_position_nodes" (
    "position_id" UUID NOT NULL,
    "node_id" UUID NOT NULL,

    CONSTRAINT "cascade_position_nodes_pkey" PRIMARY KEY ("position_id","node_id")
);

-- CreateTable
CREATE TABLE "cascade_directions" (
    "id" UUID NOT NULL,
    "cascade_id" UUID NOT NULL,
    "tag" INTEGER NOT NULL,
    "country_code" CHAR(2),
    "link_protocol" TEXT,
    "link_params" JSONB,
    "link_port" INTEGER,
    "outbound_id" UUID,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "cascade_directions_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "cascade_direction_nodes" (
    "direction_id" UUID NOT NULL,
    "node_id" UUID NOT NULL,

    CONSTRAINT "cascade_direction_nodes_pkey" PRIMARY KEY ("direction_id","node_id")
);

-- CreateTable
CREATE TABLE "cascade_links" (
    "id" UUID NOT NULL,
    "cascade_id" UUID NOT NULL,
    "from_node_id" UUID NOT NULL,
    "to_node_id" UUID NOT NULL,
    "direction_tag" INTEGER NOT NULL,
    "protocol" VARCHAR(32) NOT NULL,
    "config" JSONB NOT NULL,
    "port" INTEGER NOT NULL,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "cascade_links_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "cascade_tunnels" (
    "id" UUID NOT NULL,
    "cascade_id" UUID NOT NULL,
    "from_node_id" UUID NOT NULL,
    "to_node_id" UUID NOT NULL,
    "index" INTEGER NOT NULL,
    "port" INTEGER NOT NULL,
    "config" JSONB NOT NULL,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "cascade_tunnels_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "core_catalog_entries" (
    "id" UUID NOT NULL,
    "name" VARCHAR(64) NOT NULL,
    "name_key" TEXT NOT NULL,
    "adapter" TEXT NOT NULL,
    "source" TEXT NOT NULL,
    "repository" TEXT,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "core_catalog_entries_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "node_core_installations" (
    "id" UUID NOT NULL,
    "node_id" UUID NOT NULL,
    "operator_id" UUID NOT NULL,
    "engine" TEXT NOT NULL,
    "intent" JSONB NOT NULL,
    "ticket" TEXT NOT NULL,
    "expires_at" TIMESTAMPTZ(6) NOT NULL,
    "status" TEXT NOT NULL DEFAULT 'queued',
    "accepted" BOOLEAN NOT NULL DEFAULT false,
    "reachable" BOOLEAN,
    "version" TEXT,
    "tools_version" TEXT,
    "code" TEXT,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "node_core_installations_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "core_release_sources" (
    "engine" TEXT NOT NULL,
    "repository" TEXT NOT NULL DEFAULT 'apernet/hysteria',
    "enabled" BOOLEAN NOT NULL DEFAULT false,
    "prereleases" BOOLEAN NOT NULL DEFAULT false,
    "auto_publish" BOOLEAN NOT NULL DEFAULT false,
    "interval_hours" INTEGER NOT NULL DEFAULT 6,
    "recommended" TEXT,
    "checked_at" TIMESTAMPTZ(6),
    "scan_id" TEXT,
    "lease_until" TIMESTAMPTZ(6),
    "last_error" TEXT,

    CONSTRAINT "core_release_sources_pkey" PRIMARY KEY ("engine")
);

-- CreateTable
CREATE TABLE "catalog_releases" (
    "id" UUID NOT NULL,
    "engine" TEXT NOT NULL,
    "label" TEXT NOT NULL,
    "version" TEXT NOT NULL,
    "origin" TEXT NOT NULL,
    "source_key" TEXT,
    "tag" TEXT,
    "repository" TEXT,
    "revision" INTEGER NOT NULL DEFAULT 1,
    "published" BOOLEAN NOT NULL DEFAULT false,
    "issue" TEXT,
    "manifest" JSONB NOT NULL,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "catalog_releases_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "core_release_blobs" (
    "sha256" TEXT NOT NULL,
    "bytes" BYTEA NOT NULL,

    CONSTRAINT "core_release_blobs_pkey" PRIMARY KEY ("sha256")
);

-- CreateTable
CREATE TABLE "dashboard_client_traffic_days" (
    "date" DATE NOT NULL,
    "total_bytes" BIGINT NOT NULL,
    "to_users_bytes" BIGINT,
    "from_users_bytes" BIGINT,

    CONSTRAINT "dashboard_client_traffic_days_pkey" PRIMARY KEY ("date")
);

-- CreateTable
CREATE TABLE "geo_sets" (
    "id" UUID NOT NULL,
    "name" VARCHAR(32) NOT NULL,
    "kind" VARCHAR(16) NOT NULL,
    "rule_name" VARCHAR(100),
    "rule_entries" TEXT[] DEFAULT ARRAY[]::TEXT[],
    "rule_revision" INTEGER NOT NULL DEFAULT 0,
    "source_type" VARCHAR(16) NOT NULL,
    "source_tag" VARCHAR(64),
    "url" TEXT,
    "sha256_source" VARCHAR(16),
    "sha256_manual" CHAR(64),
    "refresh_hours" INTEGER,
    "filename" VARCHAR(255),
    "format" VARCHAR(16) NOT NULL DEFAULT 'dat',
    "status" VARCHAR(16) NOT NULL DEFAULT 'checking',
    "checked_at" TIMESTAMPTZ(6),
    "error" TEXT,
    "current_version_id" UUID,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL,

    CONSTRAINT "geo_sets_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "geo_set_versions" (
    "id" UUID NOT NULL,
    "geo_set_id" UUID NOT NULL,
    "version" VARCHAR(64) NOT NULL,
    "sha256" CHAR(64) NOT NULL,
    "size_bytes" INTEGER NOT NULL,
    "fetched_at" TIMESTAMPTZ(6) NOT NULL,
    "tags" JSONB NOT NULL,
    "source_sha256" CHAR(64) NOT NULL,
    "etag" VARCHAR(512),
    "last_modified" VARCHAR(64),
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "geo_set_versions_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "geo_blobs" (
    "sha256" CHAR(64) NOT NULL,
    "data" BYTEA NOT NULL,
    "size_bytes" INTEGER NOT NULL,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "geo_blobs_pkey" PRIMARY KEY ("sha256")
);

-- CreateTable
CREATE TABLE "node_geo_pins" (
    "node_id" UUID NOT NULL,
    "geo_set_id" UUID NOT NULL,
    "version_id" UUID NOT NULL,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL,

    CONSTRAINT "node_geo_pins_pkey" PRIMARY KEY ("node_id","geo_set_id")
);

-- CreateTable
CREATE TABLE "named_outbounds" (
    "id" UUID NOT NULL,
    "name" VARCHAR(64) NOT NULL,
    "type" VARCHAR(16) NOT NULL,
    "country_code" CHAR(2),
    "config" JSONB NOT NULL,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL,

    CONSTRAINT "named_outbounds_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "node_policies" (
    "id" UUID NOT NULL,
    "name" VARCHAR(64) NOT NULL,
    "description" TEXT,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL,

    CONSTRAINT "node_policies_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "node_policy_rules" (
    "id" UUID NOT NULL,
    "policy_id" UUID NOT NULL,
    "position" INTEGER NOT NULL,
    "enabled" BOOLEAN NOT NULL DEFAULT true,
    "match_domain" TEXT[],
    "match_ip" TEXT[],
    "match_port" VARCHAR(64),
    "match_protocol" TEXT[],
    "match_network" VARCHAR(8),
    "action_kind" VARCHAR(16) NOT NULL,
    "action_direction_id" UUID,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL,

    CONSTRAINT "node_policy_rules_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "nodes" (
    "source_id" VARCHAR(128),
    "id" UUID NOT NULL,
    "name" VARCHAR(64) NOT NULL,
    "address" VARCHAR(255) NOT NULL,
    "protocol" VARCHAR(32) NOT NULL DEFAULT 'xray',
    "hysteria_tls" JSONB,
    "awg3_geometry" JSONB,
    "public_key" BYTEA,
    "country_code" CHAR(2),
    "status" VARCHAR(16) NOT NULL DEFAULT 'unknown',
    "last_status_change" TIMESTAMPTZ(6),
    "last_status_message" TEXT,
    "core_version" VARCHAR(32),
    "core_restarts" JSONB,
    "cores" JSONB,
    "core_versions" JSONB NOT NULL DEFAULT '{}',
    "core_recipes" JSONB NOT NULL DEFAULT '{}',
    "last_inbound_sync_at" TIMESTAMPTZ(6),
    "last_inbound_sync_error" JSONB,
    "desired_revision" BIGINT NOT NULL DEFAULT 0,
    "applied_revision" BIGINT NOT NULL DEFAULT 0,
    "config_changed_at" TIMESTAMPTZ(6),
    "cert_not_after" TIMESTAMPTZ(6),
    "cert_from_handshake" BOOLEAN NOT NULL DEFAULT false,
    "policy_drawn" JSONB,
    "chain_status" JSONB,
    "chain_sent_at" TIMESTAMPTZ(6),
    "geo" JSONB,
    "consumption_multiplier_tenths" INTEGER NOT NULL DEFAULT 10,
    "region_id" UUID,
    "max_users" INTEGER,
    "policy_id" UUID,
    "dns" JSONB,
    "domain" VARCHAR(255),
    "hardening" JSONB,
    "warp_enabled" BOOLEAN NOT NULL DEFAULT false,
    "warp_account" JSONB,
    "singbox_engine" BOOLEAN NOT NULL DEFAULT false,
    "intended_engines" TEXT[] DEFAULT ARRAY[]::TEXT[],
    "heartbeat_secret" BYTEA NOT NULL,
    "chain_secret" BYTEA,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL,
    "link_changed_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "deleted_at" TIMESTAMPTZ(6),

    CONSTRAINT "nodes_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "regions" (
    "id" UUID NOT NULL DEFAULT gen_random_uuid(),
    "name" VARCHAR(64) NOT NULL,
    "code" VARCHAR(16) NOT NULL,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL,

    CONSTRAINT "regions_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "node_bootstrap_tokens" (
    "id" UUID NOT NULL,
    "node_id" UUID NOT NULL,
    "token" VARCHAR(64) NOT NULL,
    "expires_at" TIMESTAMPTZ(6) NOT NULL,
    "consumed_at" TIMESTAMPTZ(6),
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "node_bootstrap_tokens_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "node_user_usage_history" (
    "node_id" UUID NOT NULL,
    "user_id" UUID NOT NULL,
    "date" DATE NOT NULL,
    "bytes_in" BIGINT NOT NULL DEFAULT 0,
    "bytes_out" BIGINT NOT NULL DEFAULT 0,

    CONSTRAINT "node_user_usage_history_pkey" PRIMARY KEY ("node_id","date","user_id")
);

-- CreateTable
CREATE TABLE "node_usage_history" (
    "node_id" UUID NOT NULL,
    "hour" TIMESTAMPTZ(6) NOT NULL,
    "download_bytes" BIGINT NOT NULL DEFAULT 0,
    "upload_bytes" BIGINT NOT NULL DEFAULT 0,

    CONSTRAINT "node_usage_history_pkey" PRIMARY KEY ("node_id","hour")
);

-- CreateTable
CREATE TABLE "node_minute_traffic" (
    "node_id" UUID NOT NULL,
    "minute" TIMESTAMPTZ(6) NOT NULL,
    "bytes" BIGINT NOT NULL,

    CONSTRAINT "node_minute_traffic_pkey" PRIMARY KEY ("node_id","minute")
);

-- CreateTable
CREATE TABLE "node_stats_poll_cursors" (
    "node_id" UUID NOT NULL,
    "observation_id" UUID,
    "scheduled_at" TIMESTAMPTZ(6),
    "lease_token" UUID,
    "lease_until" TIMESTAMPTZ(6),

    CONSTRAINT "node_stats_poll_cursors_pkey" PRIMARY KEY ("node_id")
);

-- CreateTable
CREATE TABLE "node_user_traffic_snapshot" (
    "node_id" UUID NOT NULL,
    "user_id" UUID NOT NULL,
    "protocol" VARCHAR(32) NOT NULL DEFAULT '',
    "engine" VARCHAR(32) NOT NULL DEFAULT '',
    "cum_in" BIGINT NOT NULL DEFAULT 0,
    "cum_out" BIGINT NOT NULL DEFAULT 0,
    "updated_at" TIMESTAMPTZ(6) NOT NULL,

    CONSTRAINT "node_user_traffic_snapshot_pkey" PRIMARY KEY ("node_id","user_id","protocol","engine")
);

-- CreateTable
CREATE TABLE "torrent_samples" (
    "node_id" UUID NOT NULL,
    "sample_id" CHAR(32) NOT NULL,
    "user_id" UUID NOT NULL,
    "at" TIMESTAMPTZ(6) NOT NULL,
    "attempts" INTEGER NOT NULL,
    "policy_threshold" INTEGER,
    "policy_window_hours" INTEGER,
    "observed_count" BIGINT,
    "action" VARCHAR(16) NOT NULL DEFAULT 'record',

    CONSTRAINT "torrent_samples_pkey" PRIMARY KEY ("node_id","sample_id")
);

-- CreateTable
CREATE TABLE "profiles" (
    "source_id" VARCHAR(128),
    "id" UUID NOT NULL DEFAULT gen_random_uuid(),
    "name" VARCHAR(64) NOT NULL,
    "protocol" VARCHAR(32) NOT NULL,
    "engine" VARCHAR(16),
    "awg_protocol" SMALLINT,
    "description" TEXT,
    "config" JSONB NOT NULL,
    "enabled" BOOLEAN NOT NULL DEFAULT true,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "link_changed_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "profiles_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "profile_revisions" (
    "profile_id" UUID NOT NULL,
    "revision" INTEGER NOT NULL,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "kind" VARCHAR(16) NOT NULL,
    "actor_type" VARCHAR(16),
    "actor_name" VARCHAR(128),
    "source" VARCHAR(16),
    "restored_from" INTEGER,
    "document" JSONB NOT NULL,
    "protected_version" INTEGER NOT NULL DEFAULT 1,

    CONSTRAINT "profile_revisions_pkey" PRIMARY KEY ("profile_id","revision")
);

-- CreateTable
CREATE TABLE "profile_node_bindings" (
    "id" UUID NOT NULL DEFAULT gen_random_uuid(),
    "profile_id" UUID NOT NULL,
    "node_id" UUID NOT NULL,
    "port" INTEGER NOT NULL,
    "public_host" VARCHAR(253),
    "public_port" INTEGER,
    "overrides" JSONB,
    "transport" VARCHAR(3) NOT NULL,
    "enabled" BOOLEAN NOT NULL DEFAULT true,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "link_changed_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "profile_node_bindings_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "hosts" (
    "source_id" VARCHAR(128),
    "id" UUID NOT NULL DEFAULT gen_random_uuid(),
    "binding_id" UUID NOT NULL,
    "remark" VARCHAR(64) NOT NULL DEFAULT 'Default',
    "priority" INTEGER NOT NULL DEFAULT 0,
    "enabled" BOOLEAN NOT NULL DEFAULT true,
    "address_override" VARCHAR(253),
    "port_override" INTEGER,
    "sni_override" VARCHAR(253),
    "host_header_override" VARCHAR(253),
    "path_override" VARCHAR(253),
    "fingerprint_override" VARCHAR(32),
    "alpn" TEXT[] DEFAULT ARRAY[]::TEXT[],
    "allow_insecure" BOOLEAN NOT NULL DEFAULT false,
    "security_layer" VARCHAR(16) NOT NULL DEFAULT 'default',
    "disable_for_formats" TEXT[] DEFAULT ARRAY[]::TEXT[],
    "server_description" TEXT,
    "is_hidden" BOOLEAN NOT NULL DEFAULT false,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL,
    "link_changed_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "hosts_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "operator_recipes" (
    "id" TEXT NOT NULL,
    "recipe" JSONB NOT NULL,
    "source_url" TEXT,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL,

    CONSTRAINT "operator_recipes_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "recipe_hidden" (
    "id" TEXT NOT NULL,

    CONSTRAINT "recipe_hidden_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "routing_presets" (
    "id" UUID NOT NULL,
    "name" VARCHAR(64) NOT NULL,
    "rules" JSONB NOT NULL DEFAULT '[]',
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL,

    CONSTRAINT "routing_presets_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "route_policies" (
    "id" UUID NOT NULL,
    "name" VARCHAR(64) NOT NULL,
    "ordinal" INTEGER NOT NULL,
    "direct_domains" TEXT[] DEFAULT ARRAY[]::TEXT[],
    "block_domains" TEXT[] DEFAULT ARRAY[]::TEXT[],
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL,

    CONSTRAINT "route_policies_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "app_settings" (
    "key" TEXT NOT NULL,
    "value" JSONB NOT NULL,
    "is_public" BOOLEAN NOT NULL DEFAULT false,
    "updated_at" TIMESTAMPTZ(6) NOT NULL,

    CONSTRAINT "app_settings_pkey" PRIMARY KEY ("key")
);

-- CreateTable
CREATE TABLE "group_profiles" (
    "group_id" UUID NOT NULL,
    "profile_id" UUID NOT NULL,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "group_profiles_pkey" PRIMARY KEY ("group_id","profile_id")
);

-- CreateTable
CREATE TABLE "group_hosts" (
    "group_id" UUID NOT NULL,
    "host_id" UUID NOT NULL,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "group_hosts_pkey" PRIMARY KEY ("group_id","host_id")
);

-- CreateTable
CREATE TABLE "groups" (
    "source_id" VARCHAR(128),
    "id" UUID NOT NULL,
    "name" VARCHAR(64) NOT NULL,
    "description" TEXT,
    "routing_preset" VARCHAR(32),
    "custom_routing_preset_id" UUID,
    "hwid_device_limit" INTEGER,
    "display_order" SERIAL NOT NULL,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL,

    CONSTRAINT "groups_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "group_members" (
    "group_id" UUID NOT NULL,
    "user_id" UUID NOT NULL,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "group_members_pkey" PRIMARY KEY ("group_id","user_id")
);

-- CreateTable
CREATE TABLE "group_cascade_exits" (
    "id" UUID NOT NULL DEFAULT gen_random_uuid(),
    "group_id" UUID NOT NULL,
    "cascade_id" UUID NOT NULL,
    "direction_id" UUID,
    "exit_node_id" UUID,

    CONSTRAINT "group_cascade_exits_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "group_cascades_off" (
    "group_id" UUID NOT NULL,
    "cascade_id" UUID NOT NULL,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "group_cascades_off_pkey" PRIMARY KEY ("group_id","cascade_id")
);

-- CreateTable
CREATE TABLE "group_route_policies" (
    "group_id" UUID NOT NULL,
    "policy_id" UUID NOT NULL,

    CONSTRAINT "group_route_policies_pkey" PRIMARY KEY ("group_id","policy_id")
);

-- CreateTable
CREATE TABLE "subscription_events" (
    "id" BIGSERIAL NOT NULL,
    "user_id" UUID NOT NULL,
    "event_type" VARCHAR(32) NOT NULL,
    "performed_by_admin_id" UUID,
    "traffic_limit_before" BIGINT,
    "traffic_limit_after" BIGINT,
    "traffic_used_before" BIGINT,
    "traffic_used_after" BIGINT,
    "expire_at_before" TIMESTAMPTZ(6),
    "expire_at_after" TIMESTAMPTZ(6),
    "status_before" VARCHAR(16),
    "status_after" VARCHAR(16),
    "reason" TEXT,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "subscription_events_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "subscription_response_rules" (
    "id" UUID NOT NULL,
    "name" VARCHAR(64) NOT NULL,
    "ua_pattern" TEXT NOT NULL,
    "format" VARCHAR(16) NOT NULL,
    "priority" INTEGER NOT NULL DEFAULT 100,
    "enabled" BOOLEAN NOT NULL DEFAULT true,
    "template_name" VARCHAR(64),
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL,

    CONSTRAINT "subscription_response_rules_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "subscription_templates" (
    "id" UUID NOT NULL,
    "type" VARCHAR(32) NOT NULL,
    "name" VARCHAR(64) NOT NULL,
    "body" TEXT NOT NULL,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL,

    CONSTRAINT "subscription_templates_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "subscription_template_revisions" (
    "template_id" UUID NOT NULL,
    "revision" INTEGER NOT NULL,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "kind" VARCHAR(16) NOT NULL,
    "actor_type" VARCHAR(16),
    "actor_name" VARCHAR(128),
    "restored_from" INTEGER,
    "name" VARCHAR(64) NOT NULL,
    "body" TEXT NOT NULL,
    "is_built_in" BOOLEAN NOT NULL,

    CONSTRAINT "subscription_template_revisions_pkey" PRIMARY KEY ("template_id","revision")
);

-- CreateTable
CREATE TABLE "subscription_template_checks" (
    "type" VARCHAR(32) NOT NULL,
    "body_hash" VARCHAR(64) NOT NULL,
    "ok" BOOLEAN,
    "checked_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "subscription_template_checks_pkey" PRIMARY KEY ("type","body_hash")
);

-- CreateTable
CREATE TABLE "subscription_request_history" (
    "format" VARCHAR(32),
    "id" BIGSERIAL NOT NULL,
    "user_id" UUID NOT NULL,
    "request_ip" VARCHAR(45),
    "user_agent" TEXT,
    "requested_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "subscription_request_history_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "users" (
    "source_id" VARCHAR(128),
    "id" UUID NOT NULL,
    "short_id" VARCHAR(16) NOT NULL,
    "username" VARCHAR(64) NOT NULL,
    "status" VARCHAR(16) NOT NULL DEFAULT 'active',
    "expire_at" TIMESTAMPTZ(6),
    "traffic_limit_bytes" BIGINT,
    "traffic_limit_strategy" VARCHAR(16) NOT NULL DEFAULT 'no_reset',
    "subscription_token" VARCHAR(64) NOT NULL,
    "sub_revoked_at" TIMESTAMPTZ(6),
    "hysteria_password" VARCHAR(64) NOT NULL,
    "amneziawg_private_key" VARCHAR(64) NOT NULL,
    "amneziawg_public_key" VARCHAR(64) NOT NULL,
    "naive_password" VARCHAR(64) NOT NULL,
    "xray_uuid" UUID NOT NULL,
    "enabled_protocols" JSONB NOT NULL DEFAULT '["hysteria"]',
    "hwid_device_limit" INTEGER,
    "routing_preset" VARCHAR(32),
    "custom_routing_preset_id" UUID,
    "preferred_node_id" UUID,
    "description" TEXT,
    "tag" VARCHAR(64),
    "telegram_id" BIGINT,
    "email" VARCHAR(255),
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updated_at" TIMESTAMPTZ(6) NOT NULL,
    "deleted_at" TIMESTAMPTZ(6),

    CONSTRAINT "users_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "erased_user_sources" (
    "source_id_sha256" CHAR(64) NOT NULL,
    "erased_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "erased_user_sources_pkey" PRIMARY KEY ("source_id_sha256")
);

-- CreateTable
CREATE TABLE "user_traffic" (
    "user_id" UUID NOT NULL,
    "used_traffic_bytes" BIGINT NOT NULL DEFAULT 0,
    "lifetime_traffic_bytes" BIGINT NOT NULL DEFAULT 0,
    "online_at" TIMESTAMPTZ(6),
    "first_connected_at" TIMESTAMPTZ(6),
    "last_connected_node_id" UUID,
    "last_traffic_reset_at" TIMESTAMPTZ(6),

    CONSTRAINT "user_traffic_pkey" PRIMARY KEY ("user_id")
);

-- CreateTable
CREATE TABLE "amneziawg_peers" (
    "id" UUID NOT NULL,
    "profile_id" UUID NOT NULL,
    "user_id" UUID NOT NULL,
    "ip" VARCHAR(45) NOT NULL,
    "created_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "amneziawg_peers_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "hwid_user_devices" (
    "client_family" VARCHAR(64),
    "id" UUID NOT NULL DEFAULT gen_random_uuid(),
    "user_id" UUID NOT NULL,
    "hwid" VARCHAR(255) NOT NULL,
    "first_seen_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "last_seen_at" TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "label" VARCHAR(64),

    CONSTRAINT "hwid_user_devices_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "xray_catalog_policies" (
    "catalog_id" TEXT NOT NULL,
    "repository" TEXT,
    "enabled" BOOLEAN NOT NULL DEFAULT false,
    "prereleases" BOOLEAN NOT NULL DEFAULT false,
    "interval_hours" INTEGER NOT NULL DEFAULT 6,
    "arches" TEXT[] DEFAULT ARRAY['amd64', 'arm64', 'armv7']::TEXT[],
    "recommended" TEXT,
    "checked_at" TIMESTAMPTZ(6),
    "last_run" JSONB,
    "last_error" TEXT,
    "scan_id" TEXT,
    "lease_until" TIMESTAMPTZ(6),

    CONSTRAINT "xray_catalog_policies_pkey" PRIMARY KEY ("catalog_id")
);

-- CreateTable
CREATE TABLE "xray_catalog_versions" (
    "catalog_id" TEXT NOT NULL,
    "version" TEXT NOT NULL,
    "origin" TEXT NOT NULL,
    "visibility" TEXT NOT NULL DEFAULT 'auto',
    "tag" TEXT NOT NULL,
    "repository" TEXT,
    "assets" JSONB NOT NULL DEFAULT '[]',

    CONSTRAINT "xray_catalog_versions_pkey" PRIMARY KEY ("catalog_id","version")
);

-- CreateIndex
CREATE INDEX "admin_audit_events_at_id_idx" ON "admin_audit_events"("at" DESC, "id" DESC);

-- CreateIndex
CREATE INDEX "admin_audit_events_target_kind_target_id_at_idx" ON "admin_audit_events"("target_kind", "target_id", "at" DESC);

-- CreateIndex
CREATE INDEX "admin_audit_events_action_at_idx" ON "admin_audit_events"("action", "at" DESC);

-- CreateIndex
CREATE INDEX "admin_audit_events_detail_idx" ON "admin_audit_events" USING GIN ("detail" jsonb_path_ops);

-- CreateIndex
CREATE UNIQUE INDEX "admin_users_username_key" ON "admin_users"("username");

-- CreateIndex
CREATE UNIQUE INDEX "api_tokens_token_hash_key" ON "api_tokens"("token_hash");

-- CreateIndex
CREATE INDEX "api_tokens_created_by_admin_id_idx" ON "api_tokens"("created_by_admin_id");

-- CreateIndex
CREATE UNIQUE INDEX "cascades_name_key" ON "cascades"("name");

-- CreateIndex
CREATE INDEX "cascades_entry_policy_id_idx" ON "cascades"("entry_policy_id");

-- CreateIndex
CREATE INDEX "cascade_hops_node_id_idx" ON "cascade_hops"("node_id");

-- CreateIndex
CREATE UNIQUE INDEX "cascade_hops_cascade_id_position_key" ON "cascade_hops"("cascade_id", "position");

-- CreateIndex
CREATE UNIQUE INDEX "cascade_positions_cascade_id_position_key" ON "cascade_positions"("cascade_id", "position");

-- CreateIndex
CREATE INDEX "cascade_position_nodes_node_id_idx" ON "cascade_position_nodes"("node_id");

-- CreateIndex
CREATE INDEX "cascade_directions_outbound_id_idx" ON "cascade_directions"("outbound_id");

-- CreateIndex
CREATE UNIQUE INDEX "cascade_directions_cascade_id_tag_key" ON "cascade_directions"("cascade_id", "tag");

-- CreateIndex
CREATE INDEX "cascade_direction_nodes_node_id_idx" ON "cascade_direction_nodes"("node_id");

-- CreateIndex
CREATE INDEX "cascade_links_from_node_id_idx" ON "cascade_links"("from_node_id");

-- CreateIndex
CREATE INDEX "cascade_links_to_node_id_idx" ON "cascade_links"("to_node_id");

-- CreateIndex
CREATE INDEX "cascade_links_to_node_id_port_idx" ON "cascade_links"("to_node_id", "port");

-- CreateIndex
CREATE UNIQUE INDEX "cascade_links_cascade_id_from_node_id_to_node_id_direction__key" ON "cascade_links"("cascade_id", "from_node_id", "to_node_id", "direction_tag");

-- CreateIndex
CREATE UNIQUE INDEX "cascade_tunnels_index_key" ON "cascade_tunnels"("index");

-- CreateIndex
CREATE INDEX "cascade_tunnels_from_node_id_idx" ON "cascade_tunnels"("from_node_id");

-- CreateIndex
CREATE INDEX "cascade_tunnels_to_node_id_port_idx" ON "cascade_tunnels"("to_node_id", "port");

-- CreateIndex
CREATE UNIQUE INDEX "cascade_tunnels_cascade_id_from_node_id_to_node_id_key" ON "cascade_tunnels"("cascade_id", "from_node_id", "to_node_id");

-- CreateIndex
CREATE UNIQUE INDEX "core_catalog_entries_name_key_key" ON "core_catalog_entries"("name_key");

-- CreateIndex
CREATE INDEX "node_core_installations_node_id_created_at_idx" ON "node_core_installations"("node_id", "created_at");

-- CreateIndex
CREATE UNIQUE INDEX "catalog_releases_source_key_key" ON "catalog_releases"("source_key");

-- CreateIndex
CREATE UNIQUE INDEX "catalog_releases_engine_label_key" ON "catalog_releases"("engine", "label");

-- CreateIndex
CREATE UNIQUE INDEX "geo_sets_name_key" ON "geo_sets"("name");

-- CreateIndex
CREATE UNIQUE INDEX "geo_sets_rule_name_key" ON "geo_sets"("rule_name");

-- CreateIndex
CREATE UNIQUE INDEX "geo_sets_current_version_id_key" ON "geo_sets"("current_version_id");

-- CreateIndex
CREATE INDEX "geo_set_versions_sha256_idx" ON "geo_set_versions"("sha256");

-- CreateIndex
CREATE UNIQUE INDEX "geo_set_versions_geo_set_id_sha256_key" ON "geo_set_versions"("geo_set_id", "sha256");

-- CreateIndex
CREATE INDEX "node_geo_pins_geo_set_id_idx" ON "node_geo_pins"("geo_set_id");

-- CreateIndex
CREATE INDEX "node_geo_pins_version_id_idx" ON "node_geo_pins"("version_id");

-- CreateIndex
CREATE UNIQUE INDEX "named_outbounds_name_key" ON "named_outbounds"("name");

-- CreateIndex
CREATE UNIQUE INDEX "node_policies_name_key" ON "node_policies"("name");

-- CreateIndex
CREATE INDEX "node_policy_rules_policy_id_position_idx" ON "node_policy_rules"("policy_id", "position");

-- CreateIndex
CREATE INDEX "node_policy_rules_action_direction_id_idx" ON "node_policy_rules"("action_direction_id");

-- CreateIndex
CREATE INDEX "nodes_status_idx" ON "nodes"("status");

-- CreateIndex
CREATE INDEX "nodes_deleted_at_idx" ON "nodes"("deleted_at");

-- CreateIndex
CREATE INDEX "nodes_region_id_idx" ON "nodes"("region_id");

-- CreateIndex
CREATE INDEX "nodes_policy_id_idx" ON "nodes"("policy_id");

-- CreateIndex
CREATE UNIQUE INDEX "regions_name_key" ON "regions"("name");

-- CreateIndex
CREATE UNIQUE INDEX "regions_code_key" ON "regions"("code");

-- CreateIndex
CREATE UNIQUE INDEX "node_bootstrap_tokens_token_key" ON "node_bootstrap_tokens"("token");

-- CreateIndex
CREATE INDEX "node_bootstrap_tokens_node_id_idx" ON "node_bootstrap_tokens"("node_id");

-- CreateIndex
CREATE INDEX "node_bootstrap_tokens_expires_at_idx" ON "node_bootstrap_tokens"("expires_at");

-- CreateIndex
CREATE INDEX "node_user_usage_history_user_id_date_idx" ON "node_user_usage_history"("user_id", "date" DESC);

-- CreateIndex
CREATE INDEX "node_usage_history_node_id_hour_idx" ON "node_usage_history"("node_id", "hour" DESC);

-- CreateIndex
CREATE INDEX "node_usage_history_hour_idx" ON "node_usage_history"("hour" DESC);

-- CreateIndex
CREATE INDEX "node_minute_traffic_minute_idx" ON "node_minute_traffic"("minute");

-- CreateIndex
CREATE INDEX "torrent_samples_user_id_at_idx" ON "torrent_samples"("user_id", "at");

-- CreateIndex
CREATE INDEX "torrent_samples_at_idx" ON "torrent_samples"("at");

-- CreateIndex
CREATE UNIQUE INDEX "profiles_name_key" ON "profiles"("name");

-- CreateIndex
CREATE INDEX "profiles_protocol_idx" ON "profiles"("protocol");

-- CreateIndex
CREATE INDEX "profile_node_bindings_profile_id_idx" ON "profile_node_bindings"("profile_id");

-- CreateIndex
CREATE INDEX "profile_node_bindings_node_id_idx" ON "profile_node_bindings"("node_id");

-- CreateIndex
CREATE UNIQUE INDEX "profile_node_bindings_node_id_port_transport_key" ON "profile_node_bindings"("node_id", "port", "transport");

-- CreateIndex
CREATE INDEX "hosts_binding_id_priority_idx" ON "hosts"("binding_id", "priority");

-- CreateIndex
CREATE UNIQUE INDEX "routing_presets_name_key" ON "routing_presets"("name");

-- CreateIndex
CREATE UNIQUE INDEX "route_policies_name_key" ON "route_policies"("name");

-- CreateIndex
CREATE UNIQUE INDEX "route_policies_ordinal_key" ON "route_policies"("ordinal");

-- CreateIndex
CREATE INDEX "group_profiles_profile_id_idx" ON "group_profiles"("profile_id");

-- CreateIndex
CREATE INDEX "group_hosts_host_id_idx" ON "group_hosts"("host_id");

-- CreateIndex
CREATE UNIQUE INDEX "groups_name_key" ON "groups"("name");

-- CreateIndex
CREATE INDEX "groups_custom_routing_preset_id_idx" ON "groups"("custom_routing_preset_id");

-- CreateIndex
CREATE INDEX "group_members_user_id_idx" ON "group_members"("user_id");

-- CreateIndex
CREATE INDEX "group_cascade_exits_cascade_id_idx" ON "group_cascade_exits"("cascade_id");

-- CreateIndex
CREATE INDEX "group_cascade_exits_exit_node_id_idx" ON "group_cascade_exits"("exit_node_id");

-- CreateIndex
CREATE INDEX "group_cascade_exits_direction_id_idx" ON "group_cascade_exits"("direction_id");

-- CreateIndex
CREATE UNIQUE INDEX "group_cascade_exits_group_id_direction_id_key" ON "group_cascade_exits"("group_id", "direction_id");

-- CreateIndex
CREATE UNIQUE INDEX "group_cascade_exits_group_id_cascade_id_exit_node_id_key" ON "group_cascade_exits"("group_id", "cascade_id", "exit_node_id");

-- CreateIndex
CREATE INDEX "group_cascades_off_cascade_id_idx" ON "group_cascades_off"("cascade_id");

-- CreateIndex
CREATE INDEX "group_route_policies_policy_id_idx" ON "group_route_policies"("policy_id");

-- CreateIndex
CREATE INDEX "subscription_events_user_id_created_at_idx" ON "subscription_events"("user_id", "created_at" DESC);

-- CreateIndex
CREATE INDEX "subscription_events_event_type_idx" ON "subscription_events"("event_type");

-- CreateIndex
CREATE UNIQUE INDEX "subscription_response_rules_name_key" ON "subscription_response_rules"("name");

-- CreateIndex
CREATE INDEX "subscription_response_rules_priority_idx" ON "subscription_response_rules"("priority");

-- CreateIndex
CREATE UNIQUE INDEX "subscription_templates_type_name_key" ON "subscription_templates"("type", "name");

-- CreateIndex
CREATE INDEX "subscription_template_checks_type_checked_at_idx" ON "subscription_template_checks"("type", "checked_at" DESC);

-- CreateIndex
CREATE INDEX "subscription_request_history_user_id_requested_at_idx" ON "subscription_request_history"("user_id", "requested_at" DESC);

-- CreateIndex
CREATE UNIQUE INDEX "users_short_id_key" ON "users"("short_id");

-- CreateIndex
CREATE UNIQUE INDEX "users_subscription_token_key" ON "users"("subscription_token");

-- CreateIndex
CREATE INDEX "users_username_idx" ON "users"("username");

-- CreateIndex
CREATE INDEX "users_status_idx" ON "users"("status");

-- CreateIndex
CREATE INDEX "users_expire_at_idx" ON "users"("expire_at");

-- CreateIndex
CREATE INDEX "users_deleted_at_idx" ON "users"("deleted_at");

-- CreateIndex
CREATE INDEX "users_telegram_id_idx" ON "users"("telegram_id");

-- CreateIndex
CREATE INDEX "users_email_idx" ON "users"("email");

-- CreateIndex
CREATE INDEX "users_custom_routing_preset_id_idx" ON "users"("custom_routing_preset_id");

-- CreateIndex
CREATE INDEX "user_traffic_last_connected_node_id_idx" ON "user_traffic"("last_connected_node_id");

-- CreateIndex
CREATE INDEX "user_traffic_online_at_idx" ON "user_traffic"("online_at");

-- CreateIndex
CREATE INDEX "amneziawg_peers_user_id_idx" ON "amneziawg_peers"("user_id");

-- CreateIndex
CREATE UNIQUE INDEX "amneziawg_peers_profile_id_ip_key" ON "amneziawg_peers"("profile_id", "ip");

-- CreateIndex
CREATE UNIQUE INDEX "amneziawg_peers_profile_id_user_id_key" ON "amneziawg_peers"("profile_id", "user_id");

-- CreateIndex
CREATE INDEX "hwid_user_devices_user_id_idx" ON "hwid_user_devices"("user_id");

-- CreateIndex
CREATE UNIQUE INDEX "hwid_user_devices_user_id_hwid_key" ON "hwid_user_devices"("user_id", "hwid");

-- AddForeignKey
ALTER TABLE "admin_audit_events" ADD CONSTRAINT "admin_audit_events_actor_id_fkey" FOREIGN KEY ("actor_id") REFERENCES "admin_users"("id") ON DELETE SET NULL ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "api_tokens" ADD CONSTRAINT "api_tokens_created_by_admin_id_fkey" FOREIGN KEY ("created_by_admin_id") REFERENCES "admin_users"("id") ON DELETE SET NULL ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "cascades" ADD CONSTRAINT "cascades_entry_policy_id_fkey" FOREIGN KEY ("entry_policy_id") REFERENCES "route_policies"("id") ON DELETE RESTRICT ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "cascade_hops" ADD CONSTRAINT "cascade_hops_cascade_id_fkey" FOREIGN KEY ("cascade_id") REFERENCES "cascades"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "cascade_hops" ADD CONSTRAINT "cascade_hops_node_id_fkey" FOREIGN KEY ("node_id") REFERENCES "nodes"("id") ON DELETE RESTRICT ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "cascade_positions" ADD CONSTRAINT "cascade_positions_cascade_id_fkey" FOREIGN KEY ("cascade_id") REFERENCES "cascades"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "cascade_position_nodes" ADD CONSTRAINT "cascade_position_nodes_position_id_fkey" FOREIGN KEY ("position_id") REFERENCES "cascade_positions"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "cascade_position_nodes" ADD CONSTRAINT "cascade_position_nodes_node_id_fkey" FOREIGN KEY ("node_id") REFERENCES "nodes"("id") ON DELETE RESTRICT ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "cascade_directions" ADD CONSTRAINT "cascade_directions_outbound_id_fkey" FOREIGN KEY ("outbound_id") REFERENCES "named_outbounds"("id") ON DELETE RESTRICT ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "cascade_directions" ADD CONSTRAINT "cascade_directions_cascade_id_fkey" FOREIGN KEY ("cascade_id") REFERENCES "cascades"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "cascade_direction_nodes" ADD CONSTRAINT "cascade_direction_nodes_direction_id_fkey" FOREIGN KEY ("direction_id") REFERENCES "cascade_directions"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "cascade_direction_nodes" ADD CONSTRAINT "cascade_direction_nodes_node_id_fkey" FOREIGN KEY ("node_id") REFERENCES "nodes"("id") ON DELETE RESTRICT ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "cascade_links" ADD CONSTRAINT "cascade_links_cascade_id_fkey" FOREIGN KEY ("cascade_id") REFERENCES "cascades"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "cascade_links" ADD CONSTRAINT "cascade_links_from_node_id_fkey" FOREIGN KEY ("from_node_id") REFERENCES "nodes"("id") ON DELETE RESTRICT ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "cascade_links" ADD CONSTRAINT "cascade_links_to_node_id_fkey" FOREIGN KEY ("to_node_id") REFERENCES "nodes"("id") ON DELETE RESTRICT ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "cascade_tunnels" ADD CONSTRAINT "cascade_tunnels_cascade_id_fkey" FOREIGN KEY ("cascade_id") REFERENCES "cascades"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "cascade_tunnels" ADD CONSTRAINT "cascade_tunnels_from_node_id_fkey" FOREIGN KEY ("from_node_id") REFERENCES "nodes"("id") ON DELETE RESTRICT ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "cascade_tunnels" ADD CONSTRAINT "cascade_tunnels_to_node_id_fkey" FOREIGN KEY ("to_node_id") REFERENCES "nodes"("id") ON DELETE RESTRICT ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "node_core_installations" ADD CONSTRAINT "node_core_installations_node_id_fkey" FOREIGN KEY ("node_id") REFERENCES "nodes"("id") ON DELETE CASCADE ON UPDATE NO ACTION;

-- AddForeignKey
ALTER TABLE "geo_sets" ADD CONSTRAINT "geo_sets_current_version_id_fkey" FOREIGN KEY ("current_version_id") REFERENCES "geo_set_versions"("id") ON DELETE SET NULL ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "geo_set_versions" ADD CONSTRAINT "geo_set_versions_geo_set_id_fkey" FOREIGN KEY ("geo_set_id") REFERENCES "geo_sets"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "geo_set_versions" ADD CONSTRAINT "geo_set_versions_sha256_fkey" FOREIGN KEY ("sha256") REFERENCES "geo_blobs"("sha256") ON DELETE RESTRICT ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "node_geo_pins" ADD CONSTRAINT "node_geo_pins_node_id_fkey" FOREIGN KEY ("node_id") REFERENCES "nodes"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "node_geo_pins" ADD CONSTRAINT "node_geo_pins_geo_set_id_fkey" FOREIGN KEY ("geo_set_id") REFERENCES "geo_sets"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "node_geo_pins" ADD CONSTRAINT "node_geo_pins_version_id_fkey" FOREIGN KEY ("version_id") REFERENCES "geo_set_versions"("id") ON DELETE NO ACTION ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "node_policy_rules" ADD CONSTRAINT "node_policy_rules_policy_id_fkey" FOREIGN KEY ("policy_id") REFERENCES "node_policies"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "node_policy_rules" ADD CONSTRAINT "node_policy_rules_action_direction_id_fkey" FOREIGN KEY ("action_direction_id") REFERENCES "cascade_directions"("id") ON DELETE RESTRICT ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "nodes" ADD CONSTRAINT "nodes_region_id_fkey" FOREIGN KEY ("region_id") REFERENCES "regions"("id") ON DELETE SET NULL ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "nodes" ADD CONSTRAINT "nodes_policy_id_fkey" FOREIGN KEY ("policy_id") REFERENCES "node_policies"("id") ON DELETE SET NULL ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "node_bootstrap_tokens" ADD CONSTRAINT "node_bootstrap_tokens_node_id_fkey" FOREIGN KEY ("node_id") REFERENCES "nodes"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "node_user_usage_history" ADD CONSTRAINT "node_user_usage_history_node_id_fkey" FOREIGN KEY ("node_id") REFERENCES "nodes"("id") ON DELETE RESTRICT ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "node_user_usage_history" ADD CONSTRAINT "node_user_usage_history_user_id_fkey" FOREIGN KEY ("user_id") REFERENCES "users"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "node_usage_history" ADD CONSTRAINT "node_usage_history_node_id_fkey" FOREIGN KEY ("node_id") REFERENCES "nodes"("id") ON DELETE RESTRICT ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "node_minute_traffic" ADD CONSTRAINT "node_minute_traffic_node_id_fkey" FOREIGN KEY ("node_id") REFERENCES "nodes"("id") ON DELETE CASCADE ON UPDATE NO ACTION;

-- AddForeignKey
ALTER TABLE "node_stats_poll_cursors" ADD CONSTRAINT "node_stats_poll_cursors_node_id_fkey" FOREIGN KEY ("node_id") REFERENCES "nodes"("id") ON DELETE CASCADE ON UPDATE NO ACTION;

-- AddForeignKey
ALTER TABLE "torrent_samples" ADD CONSTRAINT "torrent_samples_node_id_fkey" FOREIGN KEY ("node_id") REFERENCES "nodes"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "torrent_samples" ADD CONSTRAINT "torrent_samples_user_id_fkey" FOREIGN KEY ("user_id") REFERENCES "users"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "profile_revisions" ADD CONSTRAINT "profile_revisions_profile_id_fkey" FOREIGN KEY ("profile_id") REFERENCES "profiles"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "profile_node_bindings" ADD CONSTRAINT "profile_node_bindings_profile_id_fkey" FOREIGN KEY ("profile_id") REFERENCES "profiles"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "profile_node_bindings" ADD CONSTRAINT "profile_node_bindings_node_id_fkey" FOREIGN KEY ("node_id") REFERENCES "nodes"("id") ON DELETE RESTRICT ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "hosts" ADD CONSTRAINT "hosts_binding_id_fkey" FOREIGN KEY ("binding_id") REFERENCES "profile_node_bindings"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "group_profiles" ADD CONSTRAINT "group_profiles_group_id_fkey" FOREIGN KEY ("group_id") REFERENCES "groups"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "group_profiles" ADD CONSTRAINT "group_profiles_profile_id_fkey" FOREIGN KEY ("profile_id") REFERENCES "profiles"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "group_hosts" ADD CONSTRAINT "group_hosts_group_id_fkey" FOREIGN KEY ("group_id") REFERENCES "groups"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "group_hosts" ADD CONSTRAINT "group_hosts_host_id_fkey" FOREIGN KEY ("host_id") REFERENCES "hosts"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "groups" ADD CONSTRAINT "groups_custom_routing_preset_id_fkey" FOREIGN KEY ("custom_routing_preset_id") REFERENCES "routing_presets"("id") ON DELETE RESTRICT ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "group_members" ADD CONSTRAINT "group_members_group_id_fkey" FOREIGN KEY ("group_id") REFERENCES "groups"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "group_members" ADD CONSTRAINT "group_members_user_id_fkey" FOREIGN KEY ("user_id") REFERENCES "users"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "group_cascade_exits" ADD CONSTRAINT "group_cascade_exits_group_id_fkey" FOREIGN KEY ("group_id") REFERENCES "groups"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "group_cascade_exits" ADD CONSTRAINT "group_cascade_exits_cascade_id_fkey" FOREIGN KEY ("cascade_id") REFERENCES "cascades"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "group_cascade_exits" ADD CONSTRAINT "group_cascade_exits_direction_id_fkey" FOREIGN KEY ("direction_id") REFERENCES "cascade_directions"("id") ON DELETE SET NULL ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "group_cascade_exits" ADD CONSTRAINT "group_cascade_exits_exit_node_id_fkey" FOREIGN KEY ("exit_node_id") REFERENCES "nodes"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "group_cascades_off" ADD CONSTRAINT "group_cascades_off_group_id_fkey" FOREIGN KEY ("group_id") REFERENCES "groups"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "group_cascades_off" ADD CONSTRAINT "group_cascades_off_cascade_id_fkey" FOREIGN KEY ("cascade_id") REFERENCES "cascades"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "group_route_policies" ADD CONSTRAINT "group_route_policies_group_id_fkey" FOREIGN KEY ("group_id") REFERENCES "groups"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "group_route_policies" ADD CONSTRAINT "group_route_policies_policy_id_fkey" FOREIGN KEY ("policy_id") REFERENCES "route_policies"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "subscription_events" ADD CONSTRAINT "subscription_events_user_id_fkey" FOREIGN KEY ("user_id") REFERENCES "users"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "subscription_events" ADD CONSTRAINT "subscription_events_performed_by_admin_id_fkey" FOREIGN KEY ("performed_by_admin_id") REFERENCES "admin_users"("id") ON DELETE SET NULL ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "subscription_request_history" ADD CONSTRAINT "subscription_request_history_user_id_fkey" FOREIGN KEY ("user_id") REFERENCES "users"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "users" ADD CONSTRAINT "users_custom_routing_preset_id_fkey" FOREIGN KEY ("custom_routing_preset_id") REFERENCES "routing_presets"("id") ON DELETE RESTRICT ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "user_traffic" ADD CONSTRAINT "user_traffic_user_id_fkey" FOREIGN KEY ("user_id") REFERENCES "users"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "user_traffic" ADD CONSTRAINT "user_traffic_last_connected_node_id_fkey" FOREIGN KEY ("last_connected_node_id") REFERENCES "nodes"("id") ON DELETE SET NULL ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "amneziawg_peers" ADD CONSTRAINT "amneziawg_peers_profile_id_fkey" FOREIGN KEY ("profile_id") REFERENCES "profiles"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "amneziawg_peers" ADD CONSTRAINT "amneziawg_peers_user_id_fkey" FOREIGN KEY ("user_id") REFERENCES "users"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "hwid_user_devices" ADD CONSTRAINT "hwid_user_devices_user_id_fkey" FOREIGN KEY ("user_id") REFERENCES "users"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "xray_catalog_versions" ADD CONSTRAINT "xray_catalog_versions_catalog_id_fkey" FOREIGN KEY ("catalog_id") REFERENCES "xray_catalog_policies"("catalog_id") ON DELETE CASCADE ON UPDATE CASCADE;
