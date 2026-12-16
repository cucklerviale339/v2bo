CREATE TABLE IF NOT EXISTS v2_address_audit(
 id BIGSERIAL PRIMARY KEY,group_id BIGINT NOT NULL,actor BIGINT NOT NULL,
 action TEXT NOT NULL,at BIGINT NOT NULL,snapshot JSONB NOT NULL);
CREATE INDEX IF NOT EXISTS address_audit_idx ON v2_address_audit(group_id,id DESC);
CREATE TABLE IF NOT EXISTS v2_address_delivery(
 id BIGSERIAL PRIMARY KEY,user_id BIGINT NOT NULL,at BIGINT NOT NULL,hosts JSONB NOT NULL);
CREATE INDEX IF NOT EXISTS address_delivery_idx ON v2_address_delivery(user_id,id DESC);
-- Versioned rule management. Idempotent on both fresh and v2 installs.
DO $migration$
BEGIN
 IF NOT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid='v2_node_address_rule'::regclass AND attname='archived_at' AND NOT attisdropped) THEN
  ALTER TABLE v2_node_address_rule ADD COLUMN archived_at BIGINT NOT NULL DEFAULT 0;
 END IF;
END $migration$;
ALTER TABLE v2_address_audit ADD COLUMN IF NOT EXISTS result JSONB;
ALTER TABLE v2_address_audit ADD COLUMN IF NOT EXISTS rule_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE v2_address_delivery ADD COLUMN IF NOT EXISTS evidence JSONB NOT NULL DEFAULT '[]';
CREATE INDEX IF NOT EXISTS address_delivery_range ON v2_address_delivery (user_id,at DESC,id DESC);
CREATE TABLE IF NOT EXISTS v2_address_rule_daily (
 group_id BIGINT NOT NULL,rule_id BIGINT NOT NULL,day BIGINT NOT NULL,
 hits BIGINT NOT NULL DEFAULT 0,directs BIGINT NOT NULL DEFAULT 0,
 last_hit BIGINT NOT NULL DEFAULT 0,last_direct BIGINT NOT NULL DEFAULT 0,
 PRIMARY KEY(group_id,rule_id,day));
CREATE TABLE IF NOT EXISTS v2_address_observation (
 id INT PRIMARY KEY CHECK(id=1),started_at BIGINT NOT NULL);
INSERT INTO v2_address_observation(id,started_at)
 VALUES (1,EXTRACT(EPOCH FROM clock_timestamp())::BIGINT) ON CONFLICT DO NOTHING;
CREATE TABLE IF NOT EXISTS v2_address_probe_carrier (
 probe_id BIGINT PRIMARY KEY,carrier TEXT NOT NULL CHECK(carrier IN ('电信','联通','移动','其他')),
 actor BIGINT NOT NULL,updated_at BIGINT NOT NULL);

-- Private audit data: only aggregate summaries are returned to the console.
CREATE TABLE IF NOT EXISTS v2_entry_change(
 id BIGSERIAL PRIMARY KEY, actor BIGINT NOT NULL, request_id TEXT NOT NULL,
 request_hash TEXT NOT NULL, command TEXT NOT NULL, group_id BIGINT NOT NULL,
 source_event BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL,
 summary JSONB NOT NULL, detail JSONB NOT NULL, UNIQUE(actor, request_id));
CREATE INDEX IF NOT EXISTS entry_change_group_idx ON v2_entry_change(group_id,id DESC);
CREATE TABLE IF NOT EXISTS v2_entry_incident(
 event_id BIGINT PRIMARY KEY, group_id BIGINT NOT NULL, host TEXT NOT NULL,
 monitor_id BIGINT NOT NULL, created_at BIGINT NOT NULL, snapshot JSONB NOT NULL,
 marked_at BIGINT NOT NULL DEFAULT 0, closed_at BIGINT NOT NULL DEFAULT 0,
 restored JSONB NOT NULL DEFAULT '[]');
CREATE INDEX IF NOT EXISTS entry_incident_open_idx ON v2_entry_incident(host,created_at) WHERE closed_at=0;
CREATE TABLE IF NOT EXISTS v2_entry_maintenance(
 group_id BIGINT PRIMARY KEY, actor BIGINT NOT NULL, host TEXT NOT NULL, monitor_id BIGINT NOT NULL,
 original JSONB NOT NULL, started_at BIGINT NOT NULL, review_at BIGINT NOT NULL,
 source_event BIGINT NOT NULL DEFAULT 0, note TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS entry_maintenance_source ON v2_entry_maintenance(source_event);
CREATE TABLE IF NOT EXISTS v2_entry_cooldown(
 host TEXT PRIMARY KEY, released_at BIGINT NOT NULL, until_at BIGINT NOT NULL);
CREATE TABLE IF NOT EXISTS v2_entry_exit(
 root_id BIGINT NOT NULL, origin_host TEXT NOT NULL, user_id BIGINT NOT NULL,
 actor BIGINT NOT NULL, at BIGINT NOT NULL, PRIMARY KEY(root_id,origin_host,user_id));
CREATE INDEX IF NOT EXISTS entry_exit_origin ON v2_entry_exit(origin_host,user_id);
-- A relation that left a group and later returned is a new assignment, even
-- when the visible roster and group ID match the earlier snapshot.
CREATE SEQUENCE IF NOT EXISTS v2_entry_relation_seq;
ALTER TABLE v2_dispatch_investigation_member ADD COLUMN IF NOT EXISTS entry_version BIGINT NOT NULL DEFAULT 0;
ALTER TABLE v2_dispatch_global_member ADD COLUMN IF NOT EXISTS entry_version BIGINT NOT NULL DEFAULT 0;
CREATE OR REPLACE FUNCTION stamp_entry_relation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='INSERT' OR NEW.group_id IS DISTINCT FROM OLD.group_id OR NEW.user_id IS DISTINCT FROM OLD.user_id THEN
  NEW.entry_version := nextval('v2_entry_relation_seq');
 ELSIF TG_TABLE_NAME='v2_dispatch_investigation_member' THEN
  IF (NEW.root_id,NEW.origin_host) IS DISTINCT FROM (OLD.root_id,OLD.origin_host) THEN
   NEW.entry_version := nextval('v2_entry_relation_seq');
  END IF;
 ELSIF NEW.joined_at IS DISTINCT FROM OLD.joined_at THEN
  NEW.entry_version := nextval('v2_entry_relation_seq');
 END IF;
 RETURN NEW;
END $$;
DO $$ DECLARE t text;
BEGIN
 FOREACH t IN ARRAY ARRAY['v2_dispatch_investigation_member','v2_dispatch_global_member'] LOOP
  -- Upgrade the former group-only trigger once. Changing the owner or
  -- returning to a former relationship must invalidate a prior receipt.
  IF EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid=t::regclass AND tgname='entry_relation_version' AND cardinality(tgattr::smallint[])>0) THEN
   EXECUTE format('DROP TRIGGER entry_relation_version ON %I',t);
  END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid=t::regclass AND tgname='entry_relation_version') THEN
   EXECUTE format('CREATE TRIGGER entry_relation_version BEFORE INSERT OR UPDATE ON %I FOR EACH ROW EXECUTE FUNCTION stamp_entry_relation()',t);
  END IF;
 END LOOP;
END $$;

-- V6: the permanent destination is never overwritten by a maintenance switch.
ALTER TABLE v2_dispatch_investigation_group ADD COLUMN IF NOT EXISTS temporary_host TEXT NOT NULL DEFAULT '';
ALTER TABLE v2_dispatch_investigation_group ADD COLUMN IF NOT EXISTS temporary_monitor_id BIGINT NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS entry_temporary_host_idx ON v2_dispatch_investigation_group(temporary_host) WHERE active AND temporary_host<>'';
-- One current obligation per subscriber and node. Older changes remain in the
-- private audit log. A later change supersedes only the nodes it actually moves.
CREATE TABLE IF NOT EXISTS v2_entry_expected(
 user_id BIGINT NOT NULL,node TEXT NOT NULL,change_id BIGINT NOT NULL,route JSONB NOT NULL,
 PRIMARY KEY(user_id,node));
CREATE INDEX IF NOT EXISTS entry_expected_change_idx ON v2_entry_expected(change_id);
CREATE TABLE IF NOT EXISTS v2_entry_observation(
 user_id BIGINT NOT NULL,node TEXT NOT NULL,group_id BIGINT NOT NULL,generation BIGINT NOT NULL,
 root_id BIGINT NOT NULL,origin_host TEXT NOT NULL,address_id BIGINT NOT NULL,host TEXT NOT NULL,
 ordinary_revision BIGINT NOT NULL,relation_version BIGINT NOT NULL,delivered_at BIGINT NOT NULL,
 PRIMARY KEY(user_id,node));
CREATE INDEX IF NOT EXISTS entry_observation_group_idx ON v2_entry_observation(group_id,generation,user_id);
CREATE TABLE IF NOT EXISTS v2_entry_migrations(name TEXT PRIMARY KEY);
DO $backfill$
BEGIN
 INSERT INTO v2_entry_migrations(name) VALUES ('expected_v6') ON CONFLICT DO NOTHING;
 IF FOUND THEN
  INSERT INTO v2_entry_expected(user_id,node,change_id,route)
  SELECT DISTINCT ON ((r->>'User')::bigint,r->>'Node') (r->>'User')::bigint,r->>'Node',c.id,r
  FROM v2_entry_change c CROSS JOIN LATERAL jsonb_array_elements(
   CASE WHEN jsonb_typeof(c.detail->'Expected')='array' THEN c.detail->'Expected' ELSE '[]'::jsonb END) r
  WHERE r->>'Node' IS NOT NULL AND r->>'User' IS NOT NULL
  ORDER BY (r->>'User')::bigint,r->>'Node',c.id DESC ON CONFLICT DO NOTHING;
 END IF;
END $backfill$;
CREATE INDEX IF NOT EXISTS entry_incident_group_idx ON v2_entry_incident(group_id,event_id);
CREATE INDEX IF NOT EXISTS entry_change_destination_idx ON v2_entry_change(((summary->>'Destination')::bigint),id DESC);

-- A compact per-relationship timeline. Store effective endpoints, never a
-- subscription, account profile, probe payload or connection credentials.
CREATE TABLE IF NOT EXISTS v2_entry_timeline(
 id BIGSERIAL PRIMARY KEY, user_id BIGINT NOT NULL, root_id BIGINT NOT NULL,
 origin_host TEXT NOT NULL, prior_group BIGINT NOT NULL, next_group BIGINT NOT NULL,
 prior_host TEXT NOT NULL, next_host TEXT NOT NULL, kind TEXT NOT NULL,
 at BIGINT NOT NULL DEFAULT floor(extract(epoch from statement_timestamp()))::bigint);
CREATE INDEX IF NOT EXISTS entry_timeline_user_idx ON v2_entry_timeline(user_id,id DESC);
-- Write one set per SQL statement. Bootstrap can add hundreds of thousands
-- of relations, so do not run a separate destination lookup for every row.
CREATE OR REPLACE FUNCTION log_entry_relation() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
 is_global boolean:=TG_TABLE_NAME='v2_dispatch_global_member';
 src text;
 target text;
BEGIN
 IF TG_OP='INSERT' THEN
  IF NOT EXISTS(SELECT 1 FROM added) THEN RETURN NULL; END IF;
  src:='SELECT NULL::bigint user_id,0::bigint group_id,0::bigint root_id, NULL::text origin_host WHERE false';
 ELSIF is_global THEN
  src:='SELECT user_id,group_id,0::bigint root_id,''*''::text origin_host FROM removed';
 ELSE
  src:='SELECT user_id,group_id,root_id,origin_host FROM removed';
 END IF;
 IF TG_OP='DELETE' THEN
  IF NOT EXISTS(SELECT 1 FROM removed) THEN RETURN NULL; END IF;
  target:='SELECT NULL::bigint user_id,0::bigint group_id,0::bigint root_id,NULL::text origin_host WHERE false';
 ELSIF is_global THEN
  target:='SELECT user_id,group_id,0::bigint root_id,''*''::text origin_host FROM added';
 ELSE
  target:='SELECT user_id,group_id,root_id,origin_host FROM added';
 END IF;
 EXECUTE format($stmt$
  WITH affected AS (
   SELECT coalesce(b.user_id,a.user_id) uid,coalesce(b.root_id,a.root_id) owner,
   coalesce(b.origin_host,a.origin_host) origin,coalesce(b.group_id,0) prev,coalesce(a.group_id,0) dest
   FROM (%s) b FULL JOIN (%s) a USING(user_id,root_id,origin_host)
   WHERE b.group_id IS DISTINCT FROM a.group_id)
  INSERT INTO v2_entry_timeline(user_id,root_id,origin_host,prior_group,next_group,prior_host,next_host,kind)
  SELECT uid,owner,origin,prev,dest,coalesce(nullif(f.ordinary_host,''),nullif(f.temporary_host,''),f.host,''),
  coalesce(nullif(t.ordinary_host,''),nullif(t.temporary_host,''),t.host,''),
  CASE WHEN prev=0 THEN '加入' WHEN dest=0 THEN '退出' ELSE '转组' END FROM affected x
  LEFT JOIN v2_dispatch_investigation_group f ON f.id=x.prev
  LEFT JOIN v2_dispatch_investigation_group t ON t.id=x.dest
 $stmt$,src,target);
 RETURN NULL;
END $$;
CREATE OR REPLACE FUNCTION log_entry_destination() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE prev text:=COALESCE(NULLIF(OLD.ordinary_host,''),NULLIF(OLD.temporary_host,''),OLD.host);
 dest text:=COALESCE(NULLIF(NEW.ordinary_host,''),NULLIF(NEW.temporary_host,''),NEW.host);
 reason text:='换址';
BEGIN
 IF NEW.temporary_host<>'' AND OLD.temporary_host<>NEW.temporary_host THEN reason:='临时切换';
 ELSIF OLD.temporary_host<>'' AND NEW.temporary_host='' THEN
  reason:=CASE WHEN dest=OLD.temporary_host THEN '转为常用' ELSE '恢复常用' END;
 ELSIF prev=dest THEN RETURN NULL;
 END IF;
 IF EXISTS (SELECT FROM v2_entry_routing WHERE id=1 AND enabled) THEN
  INSERT INTO v2_entry_timeline(address_id,user_id,root_id,origin_host,prior_group,next_group,prior_host,next_host,kind)
  SELECT a.address_id,a.user_id,NEW.root_id,'',NEW.id,NEW.id,prev,dest,reason
  FROM v2_entry_assignment a WHERE a.group_id=NEW.id AND a.address_id=NEW.address_id
  UNION ALL
  SELECT 0,f.user_id,NEW.root_id,'*',NEW.id,NEW.id,prev,dest,reason
  FROM v2_entry_feedback_member f WHERE f.group_id=NEW.id AND NEW.address_id=0;
  RETURN NULL;
 END IF;
 INSERT INTO v2_entry_timeline(user_id,root_id,origin_host,prior_group,next_group,prior_host,next_host,kind)
 SELECT m.user_id,m.root_id,m.origin_host,NEW.id,NEW.id,prev,dest,reason FROM v2_dispatch_investigation_member m WHERE m.group_id=NEW.id
 UNION ALL SELECT w.user_id,0,'*',NEW.id,NEW.id,prev,dest,reason FROM v2_dispatch_global_member w WHERE w.group_id=NEW.id;
 RETURN NULL;
END $$;
DO $$ DECLARE t text;
BEGIN
 FOREACH t IN ARRAY ARRAY['v2_dispatch_investigation_member','v2_dispatch_global_member'] LOOP
  IF EXISTS(SELECT 1 FROM pg_trigger WHERE tgrelid=t::regclass AND tgname='entry_member_log') THEN
   EXECUTE format('DROP TRIGGER entry_member_log ON %I',t);
  END IF;
  IF NOT EXISTS(SELECT 1 FROM pg_trigger WHERE tgrelid=t::regclass AND tgname='entry_log_insert') THEN
   EXECUTE format('CREATE TRIGGER entry_log_insert AFTER INSERT ON %I REFERENCING NEW TABLE AS added FOR EACH STATEMENT EXECUTE FUNCTION log_entry_relation()',t);
  END IF;
  IF NOT EXISTS(SELECT 1 FROM pg_trigger WHERE tgrelid=t::regclass AND tgname='entry_log_delete') THEN
   EXECUTE format('CREATE TRIGGER entry_log_delete AFTER DELETE ON %I REFERENCING OLD TABLE AS removed FOR EACH STATEMENT EXECUTE FUNCTION log_entry_relation()',t);
  END IF;
  IF NOT EXISTS(SELECT 1 FROM pg_trigger WHERE tgrelid=t::regclass AND tgname='entry_log_update') THEN
   EXECUTE format('CREATE TRIGGER entry_log_update AFTER UPDATE ON %I REFERENCING OLD TABLE AS removed NEW TABLE AS added FOR EACH STATEMENT EXECUTE FUNCTION log_entry_relation()',t);
  END IF;
 END LOOP;
 IF NOT EXISTS(SELECT 1 FROM pg_trigger WHERE tgrelid='v2_dispatch_investigation_group'::regclass AND tgname='entry_destination_log') THEN
  CREATE TRIGGER entry_destination_log AFTER UPDATE OF host,temporary_host,ordinary_host ON v2_dispatch_investigation_group FOR EACH ROW EXECUTE FUNCTION log_entry_destination();
 END IF;
END $$;

ALTER TABLE v2_entry_incident ADD COLUMN IF NOT EXISTS parent_event BIGINT NOT NULL DEFAULT 0;
ALTER TABLE v2_entry_incident ADD COLUMN IF NOT EXISTS automatic_hold BOOLEAN NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS entry_incident_parent_idx ON v2_entry_incident(parent_event) WHERE parent_event>0;
ALTER TABLE v2_entry_maintenance ADD COLUMN IF NOT EXISTS automatic_event BIGINT NOT NULL DEFAULT 0;

-- Ordinary nodes can follow an existing membership without selecting an IP.
-- A move changes group_id / entry_version, never the identity of this relation.
ALTER TABLE v2_dispatch_investigation_member ADD COLUMN IF NOT EXISTS link_id BIGINT GENERATED ALWAYS AS IDENTITY;
CREATE UNIQUE INDEX IF NOT EXISTS entry_scope_link_idx ON v2_dispatch_investigation_member(user_id,link_id);
CREATE TABLE IF NOT EXISTS v2_entry_scope (
 address_id INTEGER PRIMARY KEY REFERENCES v2_node_address_group(id),
 migrated_at BIGINT NOT NULL,
 previous_rules JSONB NOT NULL,
 previous_updated_at BIGINT NOT NULL,
 retained_rules JSONB NOT NULL DEFAULT '[]',
 evidence JSONB NOT NULL DEFAULT '{}'
);
CREATE TABLE IF NOT EXISTS v2_entry_scope_member (
 address_id INTEGER NOT NULL REFERENCES v2_entry_scope(address_id),
 user_id BIGINT NOT NULL,
 link_id BIGINT NOT NULL,
 old_rule_id BIGINT NOT NULL,
 PRIMARY KEY(address_id,user_id),
 FOREIGN KEY(user_id,link_id) REFERENCES v2_dispatch_investigation_member(user_id,link_id) DEFERRABLE INITIALLY DEFERRED
);
CREATE INDEX IF NOT EXISTS entry_scope_by_user ON v2_entry_scope_member(user_id,link_id,address_id);

-- Detect a dangling destination at commit. A merge may reassign members and
-- retire their old group within the same transaction, in either order.
CREATE OR REPLACE FUNCTION check_entry_scope_target() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE invalid_target boolean;
BEGIN
 IF EXISTS(SELECT FROM v2_entry_routing WHERE id=1 AND enabled) THEN RETURN NULL; END IF;
 IF TG_TABLE_NAME='v2_dispatch_investigation_group' THEN
  SELECT EXISTS(SELECT 1 FROM v2_dispatch_investigation_group g
   JOIN v2_dispatch_investigation_member m ON m.group_id=g.id
   JOIN v2_entry_scope_member s USING(user_id,link_id)
   WHERE g.id=NEW.id AND (NOT g.active OR g.route_scope<>'business' OR g.host=''
     OR (g.ordinary_host<>'' AND g.ordinary_address_group_id>0 AND g.ordinary_address_group_id<>s.address_id)))
   INTO invalid_target;
 ELSE
  -- Separate point lookup so a cached generic plan never scans all links
  -- for every new member in a bulk move.
  SELECT EXISTS(SELECT 1 FROM v2_entry_scope_member s
    JOIN v2_dispatch_investigation_member m USING(user_id,link_id)
    JOIN v2_dispatch_investigation_group g ON m.group_id=g.id
    WHERE s.user_id=NEW.user_id AND s.link_id=NEW.link_id
    AND (NOT g.active OR g.route_scope<>'business' OR g.host=''
      OR (g.ordinary_host<>'' AND g.ordinary_address_group_id>0 AND g.ordinary_address_group_id<>s.address_id)))
    INTO invalid_target;
 END IF;
 IF invalid_target THEN
    RAISE EXCEPTION '仍有地址组归属依赖此分配，请先转移成员';
 END IF;
 RETURN NULL;
END $$;
DO $$
BEGIN
 IF NOT EXISTS(SELECT 1 FROM pg_trigger WHERE tgname='entry_scope_guard_group' AND tgrelid='v2_dispatch_investigation_group'::regclass) THEN
 CREATE CONSTRAINT TRIGGER entry_scope_guard_group AFTER UPDATE OF active,host,ordinary_host,ordinary_address_group_id,route_scope ON v2_dispatch_investigation_group
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION check_entry_scope_target();
 END IF;
 IF NOT EXISTS(SELECT 1 FROM pg_trigger WHERE tgname='entry_scope_guard_move' AND tgrelid='v2_dispatch_investigation_member'::regclass) THEN
 CREATE CONSTRAINT TRIGGER entry_scope_guard_move AFTER UPDATE OF group_id ON v2_dispatch_investigation_member
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION check_entry_scope_target();
 END IF;
 IF NOT EXISTS(SELECT 1 FROM pg_trigger WHERE tgname='entry_scope_guard_binding' AND tgrelid='v2_entry_scope_member'::regclass) THEN
 CREATE CONSTRAINT TRIGGER entry_scope_guard_binding AFTER INSERT OR UPDATE ON v2_entry_scope_member
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION check_entry_scope_target();
 END IF;
END $$;
