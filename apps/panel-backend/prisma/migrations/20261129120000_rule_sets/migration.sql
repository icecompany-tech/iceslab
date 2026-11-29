ALTER TABLE "geo_sets"
  ADD COLUMN "rule_name" VARCHAR(100),
  ADD COLUMN "rule_entries" TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  ADD COLUMN "rule_revision" INTEGER NOT NULL DEFAULT 0,
  DROP CONSTRAINT "geo_sets_source_type_check",
  ADD CONSTRAINT "geo_sets_source_type_check" CHECK (
    ("source_type" IN ('builtin','url','upload') AND "rule_name" IS NULL) OR
    ("source_type" IN ('rule-manual','rule-url') AND "rule_name" IS NOT NULL)
  );
CREATE UNIQUE INDEX "geo_sets_rule_name_key" ON "geo_sets"("rule_name");

-- References live in the engine's existing arrays and JSON. Lock managed lists
-- before publishing those references so deletion or a kind change can recheck
-- the owners under FOR UPDATE. Ordinary geo references retain their old grammar.
CREATE FUNCTION verify_editable_rule_references() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  entries jsonb;
  ref text;
BEGIN
  CASE TG_TABLE_NAME
    WHEN 'node_policy_rules' THEN entries := to_jsonb(NEW.match_domain || NEW.match_ip);
    WHEN 'route_policies' THEN entries := to_jsonb(NEW.direct_domains || NEW.block_domains);
    WHEN 'nodes' THEN entries := jsonb_path_query_array(NEW.dns, '$.servers[*].domains[*]')
                              || jsonb_path_query_array(NEW.dns, '$.servers[*].expectIps[*]');
    WHEN 'routing_presets' THEN entries := jsonb_path_query_array(NEW.rules, '$[*].match[*]');
  END CASE;
  FOR ref IN SELECT DISTINCT btrim(value) FROM jsonb_array_elements_text(entries)
             WHERE btrim(value) ~ '^ext(-ip|-domain)?:rs-[a-f0-9]{26}:'
             ORDER BY 1
  LOOP
    PERFORM 1 FROM geo_sets
      WHERE name = split_part(ref, ':', 2)
        AND (rule_name IS NULL OR (
          lower(split_part(ref, ':', 3)) = 'list'
          AND kind = CASE WHEN ref LIKE 'ext-ip:%' THEN 'geoip' ELSE 'geosite' END
        ))
      FOR SHARE;
    IF NOT FOUND THEN
      RAISE EXCEPTION 'Referenced rule list is missing or incompatible'
        USING ERRCODE = 'foreign_key_violation', CONSTRAINT = 'editable_rule_reference';
    END IF;
  END LOOP;
  RETURN NEW;
END
$$;
CREATE TRIGGER check_node_policy_rule_lists BEFORE INSERT OR UPDATE OF match_domain, match_ip ON node_policy_rules
  FOR EACH ROW EXECUTE FUNCTION verify_editable_rule_references();
CREATE TRIGGER check_route_policy_lists BEFORE INSERT OR UPDATE OF direct_domains, block_domains ON route_policies
  FOR EACH ROW EXECUTE FUNCTION verify_editable_rule_references();
CREATE TRIGGER check_dns_rule_lists BEFORE INSERT OR UPDATE OF dns ON nodes
  FOR EACH ROW EXECUTE FUNCTION verify_editable_rule_references();
CREATE TRIGGER check_device_rule_lists BEFORE INSERT OR UPDATE OF rules ON routing_presets
  FOR EACH ROW EXECUTE FUNCTION verify_editable_rule_references();
