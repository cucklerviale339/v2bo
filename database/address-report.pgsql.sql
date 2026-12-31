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

-- A business source has an immutable identity. No second roster is kept:
-- moves, splits and promotions still change only the original membership.
CREATE TABLE IF NOT EXISTS v2_entry_source (
 id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 origin TEXT NOT NULL UNIQUE CHECK (origin NOT IN ('','*'))
);
-- An existing column needs no ACCESS EXCLUSIVE lock. A partial schema
-- can still be missing the foreign key, so check it independently.
DO $entry_source_column$
BEGIN
 IF NOT EXISTS(SELECT FROM pg_attribute WHERE attrelid='v2_dispatch_investigation_member'::regclass
    AND attname='source_id' AND NOT attisdropped) THEN
  ALTER TABLE v2_dispatch_investigation_member ADD COLUMN source_id BIGINT;
 END IF;
 IF NOT EXISTS(SELECT FROM pg_constraint c
    JOIN pg_attribute m ON m.attrelid=c.conrelid AND c.conkey=ARRAY[m.attnum]
    JOIN pg_attribute s ON s.attrelid=c.confrelid AND c.confkey=ARRAY[s.attnum]
    WHERE c.contype='f' AND c.conrelid='v2_dispatch_investigation_member'::regclass
    AND m.attname='source_id' AND c.confrelid='v2_entry_source'::regclass AND s.attname='id') THEN
  ALTER TABLE v2_dispatch_investigation_member ADD FOREIGN KEY(source_id) REFERENCES v2_entry_source(id);
 END IF;
END $entry_source_column$;
CREATE TABLE IF NOT EXISTS v2_entry_branch (
 selector TEXT NOT NULL,
 slot INTEGER NOT NULL CHECK(slot>=0),
 source_id BIGINT NOT NULL REFERENCES v2_entry_source(id),
 definition TEXT NOT NULL,
 PRIMARY KEY(selector,slot)
);
-- Backfill and edits validate origin changes. Batches of new members get
-- their source in a single INSERT ... SELECT in the enrolment transaction.
-- Avoid one SQL lookup and a second row write per account at discovery.
CREATE OR REPLACE FUNCTION set_entry_source() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE expected bigint;
BEGIN
 SELECT id INTO expected FROM v2_entry_source WHERE origin=NEW.origin_host;
 IF NEW.origin_host IS DISTINCT FROM OLD.origin_host THEN
   NEW.source_id := expected;
 END IF;
 IF NEW.source_id IS DISTINCT FROM expected OR
   (expected IS NULL AND EXISTS(SELECT FROM v2_entry_migrations WHERE name='member_paths_v1')) THEN
   RAISE EXCEPTION '分配来源与原成员关系不一致';
 END IF;
 RETURN NEW;
END $$;
CREATE OR REPLACE FUNCTION validate_entry_enrolment() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NOT EXISTS(SELECT FROM v2_entry_migrations WHERE name='member_paths_v1') THEN RETURN NULL; END IF;
 IF EXISTS(SELECT FROM (SELECT DISTINCT origin_host,source_id FROM incoming_members) m
           LEFT JOIN v2_entry_source s ON s.origin=m.origin_host
           WHERE s.id IS NULL OR (m.source_id IS NOT NULL AND m.source_id<>s.id)) THEN
   RAISE EXCEPTION '未登记的成员来源，已取消本批接收';
 END IF;
 -- A previous backend may still be finishing an admission during a rolling
 -- update. A known source can be filled once without touching other members.
 IF EXISTS(SELECT FROM incoming_members WHERE source_id IS NULL) THEN
   UPDATE v2_dispatch_investigation_member m SET source_id=s.id FROM incoming_members n
   JOIN v2_entry_source s ON s.origin=n.origin_host
   WHERE n.source_id IS NULL AND (m.user_id,m.link_id)=(n.user_id,n.link_id);
 END IF;
 RETURN NULL;
END $$;
DO $install_paths$
BEGIN
 IF EXISTS(SELECT FROM pg_trigger WHERE tgrelid='v2_dispatch_investigation_member'::regclass AND tgname='entry_source_identity' AND (tgtype::integer & 4)<>0) THEN
  DROP TRIGGER entry_source_identity ON v2_dispatch_investigation_member;
 END IF;
 IF NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid='v2_dispatch_investigation_member'::regclass AND tgname='entry_source_identity') THEN
  CREATE TRIGGER entry_source_identity BEFORE UPDATE OF origin_host,source_id ON v2_dispatch_investigation_member
  FOR EACH ROW EXECUTE FUNCTION set_entry_source();
 END IF;
 IF NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid='v2_dispatch_investigation_member'::regclass AND tgname='entry_source_batch') THEN
  CREATE TRIGGER entry_source_batch AFTER INSERT ON v2_dispatch_investigation_member
  REFERENCING NEW TABLE AS incoming_members FOR EACH STATEMENT EXECUTE FUNCTION validate_entry_enrolment();
 END IF;
END $install_paths$;

-- Keep the editor, bulk replacement and direct database changes consistent.
-- Move only unchanged alternatives of the very same node. Never search a
-- different node or a source by its hostname. Removing a selector is final,
-- even if its numeric ID or its old value is reused later.
CREATE OR REPLACE FUNCTION maintain_entry_branches() RETURNS trigger LANGUAGE plpgsql AS $body$
DECLARE
 k text := TG_ARGV[0] || OLD.id::text;
 previous text := btrim(coalesce(OLD.host,''),E' \t\n\r');
 replacement text;
BEGIN
 IF TG_OP='DELETE' THEN
  DELETE FROM v2_entry_branch WHERE selector=k;
  RETURN OLD;
 END IF;
 replacement := btrim(coalesce(NEW.host,''),E' \t\n\r');
 IF previous=replacement OR NOT EXISTS(SELECT FROM v2_entry_branch WHERE selector=k) THEN
  RETURN NEW;
 END IF;
 IF TG_ARGV[0]='rule/' THEN
  DELETE FROM v2_entry_branch WHERE selector=k;
  RETURN NEW;
 END IF;
 -- Match repeated tokens by occurrence. The complete token includes the
 -- predicate. Slot zero represents an untouched raw value and expires here.
 WITH old_parts AS (
   SELECT n,btrim(t,E' \t\n\r') token,row_number() OVER(PARTITION BY btrim(t,E' \t\n\r') ORDER BY n) seq
   FROM unnest(string_to_array(previous,',')) WITH ORDINALITY AS x(t,n)
 ), new_parts AS (
   SELECT n,btrim(t,E' \t\n\r') token,row_number() OVER(PARTITION BY btrim(t,E' \t\n\r') ORDER BY n) seq
   FROM unnest(string_to_array(replacement,',')) WITH ORDINALITY AS x(t,n)
 ), removed AS (
   DELETE FROM v2_entry_branch WHERE selector=k RETURNING slot,source_id,definition
 )
 INSERT INTO v2_entry_branch(selector,slot,source_id,definition)
 SELECT k,b.n::integer,r.source_id,replacement FROM removed r
 JOIN old_parts a ON r.slot=a.n JOIN new_parts b USING(token,seq)
 WHERE r.definition=previous;
 RETURN NEW;
END $body$;
DO $install_editors$
DECLARE kind text; tbl text; prefix text;
BEGIN
 FOREACH kind IN ARRAY ARRAY['rule','vmess','vless','shadowsocks','trojan','hysteria','tuic','anytls','v2node'] LOOP
  tbl := CASE WHEN kind='rule' THEN 'v2_node_address_rule' ELSE 'v2_server_'||kind END;
  prefix := CASE WHEN kind='rule' THEN 'rule/' ELSE kind||'-' END;
  IF to_regclass(tbl) IS NOT NULL AND NOT EXISTS(
   SELECT FROM pg_trigger WHERE tgrelid=to_regclass(tbl) AND tgname='entry_branch_editor') THEN
   EXECUTE format('CREATE TRIGGER entry_branch_editor AFTER DELETE OR UPDATE OF host ON %I FOR EACH ROW EXECUTE FUNCTION maintain_entry_branches(%L)',tbl,prefix);
  END IF;
 END LOOP;
END $install_editors$;

-- No activation during startup: conversion and publication run in one explicit transaction.
CREATE TABLE IF NOT EXISTS v2_entry_routing (
 id integer PRIMARY KEY CHECK(id=1), enabled boolean NOT NULL DEFAULT false, epoch bigint NOT NULL DEFAULT 1,
 switched_at bigint NOT NULL DEFAULT 0, auto_enabled boolean NOT NULL DEFAULT false,
 insider_version bigint NOT NULL DEFAULT 1, node_version bigint NOT NULL DEFAULT 1,
 revision bigint NOT NULL DEFAULT 1, report jsonb NOT NULL DEFAULT '{}'
);
INSERT INTO v2_entry_routing(id) VALUES(1) ON CONFLICT DO NOTHING;
ALTER TABLE v2_entry_routing ADD COLUMN IF NOT EXISTS roles_adopted boolean NOT NULL DEFAULT false;
ALTER TABLE v2_entry_routing ADD COLUMN IF NOT EXISTS promotion_paused boolean NOT NULL DEFAULT false;
ALTER TABLE v2_entry_routing ADD COLUMN IF NOT EXISTS promotion_observation_only boolean NOT NULL DEFAULT false;
ALTER TABLE v2_insider_rule ADD COLUMN IF NOT EXISTS exclude_independent boolean NOT NULL DEFAULT false;
ALTER TABLE v2_node_address_binding ADD COLUMN IF NOT EXISTS version bigint NOT NULL DEFAULT 1;
ALTER TABLE v2_dispatch_investigation_group ADD COLUMN IF NOT EXISTS address_id integer NOT NULL DEFAULT 0;
CREATE UNIQUE INDEX IF NOT EXISTS entry_group_address_unique ON v2_dispatch_investigation_group(address_id,id);
CREATE TABLE IF NOT EXISTS v2_entry_assignment(
 address_id integer NOT NULL REFERENCES v2_node_address_group(id), user_id bigint NOT NULL CHECK (user_id>0),
 group_id bigint, version bigint NOT NULL DEFAULT 1, updated_at bigint NOT NULL, source text NOT NULL,
 PRIMARY KEY(address_id,user_id),
 FOREIGN KEY(address_id,group_id) REFERENCES v2_dispatch_investigation_group(address_id,id) DEFERRABLE INITIALLY DEFERRED
);
-- A migrated address may only have applied on one branch of an existing
-- node expression. There is still just one assignment per account and scope.
ALTER TABLE v2_entry_assignment ADD COLUMN IF NOT EXISTS default_hosts text NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS entry_assignment_by_user ON v2_entry_assignment(user_id,address_id);
CREATE INDEX IF NOT EXISTS entry_assignment_by_group ON v2_entry_assignment(group_id,address_id,user_id) WHERE group_id IS NOT NULL;
CREATE TABLE IF NOT EXISTS v2_entry_scope_policy(
 address_id integer PRIMARY KEY REFERENCES v2_node_address_group(id), receive_group bigint NOT NULL DEFAULT 0,
 armed_at bigint NOT NULL DEFAULT 0,enabled boolean NOT NULL DEFAULT false
);
ALTER TABLE v2_entry_scope_policy ADD COLUMN IF NOT EXISTS promotion_paused boolean NOT NULL DEFAULT false;

-- One manual overlay per account. Never replace its independent scoped links.
CREATE TABLE IF NOT EXISTS v2_entry_feedback_member (
 user_id bigint PRIMARY KEY CHECK(user_id>0),
 group_id bigint NOT NULL REFERENCES v2_dispatch_investigation_group(id),
 version bigint NOT NULL DEFAULT 1,updated_at bigint NOT NULL
);
CREATE INDEX IF NOT EXISTS entry_feedback_by_group ON v2_entry_feedback_member(group_id,user_id);

CREATE TABLE IF NOT EXISTS v2_entry_restriction(
 user_id bigint NOT NULL,source_group bigint NOT NULL,confirmed_at bigint NOT NULL,released_at bigint NOT NULL DEFAULT 0,
 PRIMARY KEY(user_id,source_group)
);
CREATE TABLE IF NOT EXISTS v2_entry_receipt(
 id bigserial PRIMARY KEY, user_id bigint NOT NULL, node text NOT NULL DEFAULT '', address_id integer NOT NULL DEFAULT 0,
 group_id bigint NOT NULL DEFAULT 0, relation_version bigint NOT NULL DEFAULT 0, generation bigint NOT NULL DEFAULT 0,
 binding_version bigint NOT NULL DEFAULT 0, epoch bigint NOT NULL DEFAULT 0, insider_version bigint NOT NULL DEFAULT 0,
 node_version bigint NOT NULL DEFAULT 0, source text NOT NULL DEFAULT 'unknown', host text NOT NULL DEFAULT '',
 port integer NOT NULL DEFAULT 0, delivered_at bigint NOT NULL, precise boolean NOT NULL DEFAULT false
);
ALTER TABLE v2_entry_receipt ADD COLUMN IF NOT EXISTS rule_id bigint NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS entry_receipt_recent ON v2_entry_receipt(delivered_at DESC);
CREATE INDEX IF NOT EXISTS entry_receipt_node ON v2_entry_receipt(user_id,node,delivered_at DESC);
CREATE INDEX IF NOT EXISTS entry_receipt_by_group ON v2_entry_receipt(group_id,generation,user_id,delivered_at) WHERE precise;
CREATE INDEX IF NOT EXISTS entry_receipt_by_address ON v2_entry_receipt(host,delivered_at DESC,user_id);
CREATE TABLE IF NOT EXISTS v2_entry_receipt_issue(id integer PRIMARY KEY CHECK(id=1),failure_at bigint NOT NULL DEFAULT 0);
INSERT INTO v2_entry_receipt_issue(id) VALUES(1) ON CONFLICT DO NOTHING;
ALTER TABLE v2_entry_timeline ADD COLUMN IF NOT EXISTS address_id integer NOT NULL DEFAULT 0;
ALTER TABLE v2_entry_change ADD COLUMN IF NOT EXISTS address_id integer NOT NULL DEFAULT 0;
ALTER TABLE v2_entry_change ADD COLUMN IF NOT EXISTS routing_epoch bigint NOT NULL DEFAULT 0;
ALTER TABLE v2_entry_change ADD COLUMN IF NOT EXISTS marked_at bigint NOT NULL DEFAULT 0;
ALTER TABLE v2_entry_change ADD COLUMN IF NOT EXISTS closed_at bigint NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS entry_scoped_changes ON v2_entry_change(routing_epoch,address_id,id DESC);
CREATE TABLE IF NOT EXISTS v2_entry_change_member(
 change_id bigint NOT NULL REFERENCES v2_entry_change(id),address_id integer NOT NULL,user_id bigint NOT NULL,
 previous_group bigint NOT NULL,following_group bigint NOT NULL,previous_version bigint NOT NULL,following_version bigint NOT NULL,
 restored_by bigint NOT NULL DEFAULT 0,PRIMARY KEY(change_id,address_id,user_id)
);
CREATE INDEX IF NOT EXISTS entry_member_changes ON v2_entry_change_member(address_id,user_id,change_id DESC);
CREATE TABLE IF NOT EXISTS v2_entry_origin_map(
 address_id integer NOT NULL,user_id bigint NOT NULL,original_group bigint NOT NULL,original_root bigint NOT NULL,
 origin_host text NOT NULL, group_id bigint NOT NULL, reason text NOT NULL,
 PRIMARY KEY(address_id,user_id,original_group,original_root,origin_host)
);
CREATE INDEX IF NOT EXISTS entry_origin_group ON v2_entry_origin_map(address_id,group_id,original_root);
CREATE TABLE IF NOT EXISTS v2_entry_route_backup (
 epoch bigint PRIMARY KEY,created_at bigint NOT NULL, baseline jsonb NOT NULL
);
-- A numeric account ID can be imported again. Keep the historical records
-- immutable while preventing a later holder from inheriting their attribution.
CREATE TABLE IF NOT EXISTS v2_entry_retired_account(
 user_id bigint PRIMARY KEY, retired_at bigint NOT NULL, last_receipt bigint NOT NULL,
 epoch bigint NOT NULL
);

-- The retired rosters, confirmations and incidents identify a historical
-- group, even after the corresponding business group is gone. Only those
-- four single-column FKs follow the permanent number. Live assignments
-- keep their composite FK to the real group above.
CREATE TABLE IF NOT EXISTS v2_entry_group_identity(
 id bigint PRIMARY KEY, deleted_at bigint NOT NULL DEFAULT 0,
 address_id integer NOT NULL DEFAULT 0, epoch bigint NOT NULL DEFAULT 0
);
CREATE OR REPLACE FUNCTION track_entry_group_identity() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE current_epoch bigint;
BEGIN
 IF TG_OP='INSERT' THEN
  -- Fail on attempted reuse of a deleted number, including explicit imports.
  INSERT INTO v2_entry_group_identity(id) VALUES(NEW.id);
 ELSIF TG_OP='UPDATE' THEN
  IF OLD.id IS DISTINCT FROM NEW.id THEN RAISE EXCEPTION '分组编号不可修改'; END IF;
 ELSE
  SELECT epoch INTO current_epoch FROM v2_entry_routing WHERE id=1 AND enabled FOR SHARE;
  IF NOT FOUND THEN
   -- Before cutover the original four constraints must still block deletion.
   DELETE FROM v2_entry_group_identity WHERE id=OLD.id;
  ELSE
   IF current_setting('forest.route_delete_empty',true) IS DISTINCT FROM 'on'
    OR NOT ((OLD.address_id>0 AND OLD.route_scope='business') OR
     (OLD.address_id=0 AND OLD.route_scope='global' AND OLD.lifecycle_role='ordinary' AND OLD.kind<>'confirmed'
      AND OLD.manual_only AND OLD.roster_frozen AND OLD.policy='fixed'))
    OR OLD.temporary_host<>''
    OR EXISTS(SELECT FROM v2_entry_feedback_member WHERE group_id=OLD.id)
    OR EXISTS(SELECT FROM v2_entry_scope_policy WHERE receive_group=OLD.id)
    OR EXISTS(SELECT FROM v2_entry_maintenance WHERE group_id=OLD.id)
    OR EXISTS(SELECT FROM v2_entry_assignment WHERE group_id=OLD.id)
   THEN RAISE EXCEPTION '请核对空组、接收设置与维护状态后再删除'; END IF;
   UPDATE v2_entry_group_identity SET deleted_at=extract(epoch FROM clock_timestamp())::bigint,
    address_id=OLD.address_id,epoch=current_epoch WHERE id=OLD.id AND deleted_at=0;
   IF NOT FOUND THEN RAISE EXCEPTION '分组历史编号缺失或已删除'; END IF;
  END IF;
 END IF;
 RETURN NULL;
END $$;
DO $$ DECLARE fk record;
BEGIN
 IF NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid='v2_dispatch_investigation_group'::regclass AND tgname='entry_group_identity') THEN
  INSERT INTO v2_entry_group_identity(id) SELECT id FROM v2_dispatch_investigation_group;
  CREATE TRIGGER entry_group_identity AFTER INSERT OR UPDATE OF id OR DELETE ON v2_dispatch_investigation_group
   FOR EACH ROW EXECUTE FUNCTION track_entry_group_identity();
 END IF;
 FOR fk IN
  SELECT c.conrelid::regclass AS relation,c.conname FROM pg_constraint c
  JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attname='group_id' AND c.conkey=ARRAY[a.attnum]
  JOIN pg_attribute b ON b.attrelid=c.confrelid AND b.attname='id' AND c.confkey=ARRAY[b.attnum]
  WHERE c.contype='f' AND c.confrelid='v2_dispatch_investigation_group'::regclass
    AND c.conrelid IN ('v2_dispatch_investigation_member'::regclass,'v2_dispatch_global_member'::regclass,
                       'v2_dispatch_investigation_confirmation'::regclass,'v2_dispatch_investigation_incident'::regclass)
    AND c.confdeltype='a' AND c.confupdtype='a' AND NOT c.condeferrable
 LOOP
  EXECUTE format('ALTER TABLE %s DROP CONSTRAINT %I',fk.relation,fk.conname);
  EXECUTE format('ALTER TABLE %s ADD CONSTRAINT %I FOREIGN KEY(group_id) REFERENCES v2_entry_group_identity(id)',fk.relation,fk.conname);
 END LOOP;
END $$;

-- A scoped exit keeps its own revision. A -> B -> A must not revalidate stale evidence.
CREATE OR REPLACE FUNCTION stamp_scoped_route() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 NEW.version:=nextval('v2_entry_relation_seq');
 RETURN NEW;
END $$;
CREATE OR REPLACE FUNCTION active_route_target() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE bad boolean;
BEGIN
 IF TG_TABLE_NAME='v2_entry_assignment' THEN
  IF NEW.group_id IS NULL THEN RETURN NULL; END IF;
  SELECT EXISTS(SELECT FROM v2_entry_assignment a
   LEFT JOIN v2_dispatch_investigation_group g ON g.id=a.group_id AND g.address_id=a.address_id
   WHERE a.address_id=NEW.address_id AND a.user_id=NEW.user_id AND a.group_id IS NOT NULL
     AND (g.id IS NULL OR NOT g.active OR g.host='' OR g.route_scope<>'business' OR g.address_id<=0))
    INTO bad;
 ELSE
  IF NEW.address_id=0 AND OLD.address_id=0 THEN RETURN NULL; END IF;
  SELECT EXISTS(SELECT FROM v2_dispatch_investigation_group g WHERE g.id=NEW.id
   AND (NOT g.active OR g.host='' OR g.route_scope<>'business' OR g.address_id<=0)
   AND (EXISTS(SELECT FROM v2_entry_assignment a WHERE a.group_id=g.id)
   OR EXISTS(SELECT FROM v2_entry_scope_policy p WHERE p.receive_group=g.id))) INTO bad;
 END IF;
 IF bad THEN RAISE EXCEPTION '成员目标缺失、已停用或不属于当前范围'; END IF;
 RETURN NULL;
END $$;
CREATE OR REPLACE FUNCTION check_feedback_target() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE target bigint;
BEGIN
 IF TG_TABLE_NAME='v2_entry_feedback_member' THEN
  target:=NEW.group_id;
 ELSE
  target:=NEW.id;
 END IF;
 IF EXISTS(SELECT FROM v2_entry_feedback_member f JOIN v2_dispatch_investigation_group g ON g.id=f.group_id
  WHERE f.group_id=target AND NOT(g.active AND g.address_id=0 AND g.route_scope='global'
   AND g.lifecycle_role='ordinary' AND g.kind<>'confirmed' AND g.manual_only AND g.roster_frozen
   AND g.policy='fixed' AND g.host<>'' AND g.temporary_host='' AND g.ordinary_host=''))
 THEN RAISE EXCEPTION '反馈名单只能指向启用的手动反馈组'; END IF;
 RETURN NULL;
END $$;
CREATE OR REPLACE FUNCTION freeze_retired_routes() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF (SELECT enabled FROM v2_entry_routing WHERE id=1 FOR SHARE) THEN
   RAISE EXCEPTION '旧分配已归档，请使用谁是卧底进行操作';
 END IF;
 IF TG_LEVEL='STATEMENT' THEN RETURN NULL; END IF;
 RETURN CASE WHEN TG_OP='DELETE' THEN OLD ELSE NEW END;
END $$;
CREATE OR REPLACE FUNCTION protect_scoped_writes() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE active boolean;
BEGIN
 SELECT enabled INTO active FROM v2_entry_routing WHERE id=1 FOR SHARE;
 IF active AND current_setting('forest.route_command',true) IS DISTINCT FROM 'on' THEN
   RAISE EXCEPTION '请通过变更预览提交';
 END IF;
 IF active AND TG_TABLE_NAME='v2_insider_rule' THEN
   UPDATE v2_entry_routing SET insider_version=insider_version+1 WHERE id=1;
 ELSIF active AND TG_TABLE_NAME='v2_node_address_binding' THEN
   UPDATE v2_entry_routing SET node_version=node_version+1 WHERE id=1;
 END IF;
 RETURN CASE WHEN TG_OP='DELETE' THEN OLD ELSE NEW END;
END $$;
DO $$ DECLARE t text;
BEGIN
 FOREACH t IN ARRAY ARRAY['v2_entry_assignment','v2_entry_feedback_member','v2_node_address_binding'] LOOP
  IF NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid=t::regclass AND tgname='stamp_scoped_version') THEN
   EXECUTE format('CREATE TRIGGER stamp_scoped_version BEFORE INSERT OR UPDATE ON %I FOR EACH ROW EXECUTE FUNCTION stamp_scoped_route()',t);
  END IF;
 END LOOP;
 -- The mode guard reads no row data. Hold the same share lock until
 -- commit, once per enrolment INSERT instead of once per account.
 IF EXISTS(SELECT FROM pg_trigger WHERE tgrelid='v2_dispatch_investigation_member'::regclass
    AND tgname='retired_route_guard' AND (tgtype::integer & 4)<>0) THEN
   DROP TRIGGER retired_route_guard ON v2_dispatch_investigation_member;
 END IF;
 IF NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid='v2_dispatch_investigation_member'::regclass AND tgname='retired_route_guard') THEN
   CREATE TRIGGER retired_route_guard BEFORE UPDATE OR DELETE ON v2_dispatch_investigation_member
    FOR EACH ROW EXECUTE FUNCTION freeze_retired_routes();
 END IF;
 IF NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid='v2_dispatch_investigation_member'::regclass AND tgname='retired_enrolment_guard') THEN
   CREATE TRIGGER retired_enrolment_guard BEFORE INSERT ON v2_dispatch_investigation_member
    FOR EACH STATEMENT EXECUTE FUNCTION freeze_retired_routes();
 END IF;
 FOREACH t IN ARRAY ARRAY['v2_dispatch_global_member','v2_entry_scope_member','v2_node_address_rule'] LOOP
  IF NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid=t::regclass AND tgname='retired_route_guard') THEN
   EXECUTE format('CREATE TRIGGER retired_route_guard BEFORE INSERT OR UPDATE OR DELETE ON %I FOR EACH ROW EXECUTE FUNCTION freeze_retired_routes()',t);
  END IF;
 END LOOP;
 FOREACH t IN ARRAY ARRAY['v2_node_address_group','v2_node_address_binding','v2_insider_rule','v2_entry_assignment','v2_entry_feedback_member','v2_entry_scope_policy','v2_entry_restriction','v2_entry_maintenance'] LOOP
  IF NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid=t::regclass AND tgname='scoped_route_guard') THEN
   EXECUTE format('CREATE TRIGGER scoped_route_guard BEFORE INSERT OR UPDATE OR DELETE ON %I FOR EACH ROW EXECUTE FUNCTION protect_scoped_writes()',t);
  END IF;
 END LOOP;
 IF NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid='v2_entry_feedback_member'::regclass AND tgname='entry_feedback_fk_assignment') THEN
  CREATE CONSTRAINT TRIGGER entry_feedback_fk_assignment AFTER INSERT OR UPDATE ON v2_entry_feedback_member
   DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION check_feedback_target();
  CREATE CONSTRAINT TRIGGER entry_feedback_fk_target AFTER UPDATE OF active,address_id,route_scope,lifecycle_role,kind,manual_only,roster_frozen,policy,host,temporary_host,ordinary_host
   ON v2_dispatch_investigation_group DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
   -- Only a previous feedback target can invalidate an existing roster.
   -- Legacy business-group repairs must not queue a constraint event before
   -- their remaining ALTER TABLE statements. New roster rows are checked above.
   WHEN (OLD.address_id=0 AND OLD.route_scope='global' AND OLD.active AND OLD.manual_only
      AND OLD.roster_frozen AND OLD.policy='fixed' AND OLD.lifecycle_role='ordinary' AND OLD.kind<>'confirmed')
   EXECUTE FUNCTION check_feedback_target();
 END IF;
 IF NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid='v2_entry_assignment'::regclass AND tgname='entry_scope_fk_assignment') THEN
  CREATE CONSTRAINT TRIGGER entry_scope_fk_assignment AFTER INSERT OR UPDATE ON v2_entry_assignment
   DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION active_route_target();
 END IF;
 IF NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid='v2_dispatch_investigation_group'::regclass AND tgname='entry_scope_fk_target') THEN
  CREATE CONSTRAINT TRIGGER entry_scope_fk_target AFTER UPDATE OF active,host,address_id,route_scope ON v2_dispatch_investigation_group
   DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION active_route_target();
 END IF;
END $$;

-- The API checks before starting a write. Enforce the same invariant at
-- commit boundaries of older processes and scheduled administration jobs.
CREATE OR REPLACE FUNCTION protect_route_destinations() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF current_setting('forest.route_command',true) IS DISTINCT FROM 'on'
 AND (SELECT enabled FROM v2_entry_routing WHERE id=1 FOR SHARE) THEN
  RAISE EXCEPTION '节点和分组变更请通过下发预览提交';
 END IF;
 RETURN CASE WHEN TG_OP='DELETE' THEN OLD ELSE NEW END;
END $$;
CREATE OR REPLACE FUNCTION retire_deleted_assignments() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE previous text:=current_setting('forest.route_command',true);
BEGIN
 IF NOT EXISTS(SELECT FROM removed_users) OR NOT (SELECT enabled FROM v2_entry_routing WHERE id=1 FOR SHARE) THEN RETURN NULL; END IF;
 PERFORM set_config('forest.route_command','on',true);
 INSERT INTO v2_entry_retired_account(user_id,retired_at,last_receipt,epoch)
 SELECT d.id,extract(epoch FROM clock_timestamp())::bigint,
  COALESCE((SELECT max(id) FROM v2_entry_receipt),0),r.epoch
 FROM removed_users d CROSS JOIN v2_entry_routing r WHERE r.id=1
 ON CONFLICT(user_id) DO UPDATE SET retired_at=EXCLUDED.retired_at,last_receipt=EXCLUDED.last_receipt,epoch=EXCLUDED.epoch;
 -- Exact selectors describe individual accounts. ID ranges intentionally
 -- include future accounts, and therefore remain as originally configured.
 WITH parts AS (
  SELECT rule.id,trim(piece) AS uid,ordinal
  FROM v2_insider_rule rule
  CROSS JOIN LATERAL regexp_split_to_table(translate(rule.match_user_ids,'["'']',''),',') WITH ORDINALITY AS tokens(piece,ordinal)
  WHERE rule.match_user_ids NOT IN ('','[]','null')
 ), compared AS (
  SELECT p.*,d.id IS NOT NULL AS retired FROM parts p
  LEFT JOIN removed_users d ON d.id::text = regexp_replace(p.uid,'^[+]?0*','')
 ), kept AS (
  SELECT id,COALESCE(jsonb_agg(uid ORDER BY ordinal) FILTER (WHERE NOT retired AND uid<>''),'[]'::jsonb) AS ids
  FROM compared GROUP BY id HAVING bool_or(retired)
 )
 UPDATE v2_insider_rule rule SET match_user_ids=kept.ids::text,
  enabled=CASE WHEN kept.ids='[]'::jsonb AND trim(rule.match_user_id_ranges) IN ('','[]','null') THEN 0 ELSE rule.enabled END,
  updated_at=extract(epoch FROM clock_timestamp())::integer
 FROM kept WHERE kept.id=rule.id;
 DELETE FROM v2_entry_assignment a USING removed_users d WHERE a.user_id=d.id;
 DELETE FROM v2_entry_feedback_member a USING removed_users d WHERE a.user_id=d.id;
 DELETE FROM v2_entry_restriction r USING removed_users d WHERE r.user_id=d.id;
 UPDATE v2_entry_routing SET revision=revision+1 WHERE id=1;
 PERFORM set_config('forest.route_command',coalesce(previous,''),true);
 RETURN NULL;
END $$;
DO $$ DECLARE t text; cols text;
BEGIN
 IF NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid='v2_dispatch_investigation_group'::regclass AND tgname='entry_active_group_guard') THEN
  CREATE TRIGGER entry_active_group_guard BEFORE INSERT OR DELETE OR UPDATE OF address_id,active,host,temporary_host,ordinary_host,route_scope,policy,kind,monitor_id,manual_only
   ON v2_dispatch_investigation_group FOR EACH ROW EXECUTE FUNCTION protect_route_destinations();
 END IF;
 IF NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid='v2_entry_routing'::regclass AND tgname='entry_promotion_guard') THEN
  CREATE TRIGGER entry_promotion_guard BEFORE UPDATE OF promotion_paused,promotion_observation_only,roles_adopted
   ON v2_entry_routing FOR EACH ROW EXECUTE FUNCTION protect_route_destinations();
 END IF;
 IF NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid='v2_dispatch_investigation_group'::regclass AND tgname='entry_role_guard') THEN
  CREATE TRIGGER entry_role_guard BEFORE UPDATE OF lifecycle_role,roster_frozen,ordinary_address_group_id
   ON v2_dispatch_investigation_group FOR EACH ROW EXECUTE FUNCTION protect_route_destinations();
 END IF;
 IF EXISTS(SELECT FROM pg_attribute WHERE attrelid=to_regclass('v2_user') AND attname='id' AND NOT attisdropped)
 AND NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid=to_regclass('v2_user') AND tgname='entry_retire_user') THEN
  CREATE TRIGGER entry_retire_user AFTER DELETE ON v2_user REFERENCING OLD TABLE AS removed_users
   FOR EACH STATEMENT EXECUTE FUNCTION retire_deleted_assignments();
 END IF;
 FOREACH t IN ARRAY ARRAY['v2_server_shadowsocks','v2_server_vmess','v2_server_trojan','v2_server_tuic',
  'v2_server_hysteria','v2_server_vless','v2_server_anytls','v2_server_v2node'] LOOP
  IF to_regclass(t) IS NULL OR EXISTS(SELECT FROM pg_trigger WHERE tgrelid=to_regclass(t) AND tgname='entry_active_node_guard') THEN CONTINUE; END IF;
  SELECT string_agg(quote_ident(attname),',' ORDER BY attnum) INTO cols FROM pg_attribute
   WHERE attrelid=to_regclass(t) AND NOT attisdropped AND attname IN ('host','port','show','group_id','independent_entry');
  IF cols IS NOT NULL THEN
   EXECUTE format('CREATE TRIGGER entry_active_node_guard BEFORE INSERT OR DELETE OR UPDATE OF %s ON %I FOR EACH ROW EXECUTE FUNCTION protect_route_destinations()',cols,t);
  END IF;
 END LOOP;
END $$;

-- One bounded sample per local account. An empty UA is a known client;
-- NULL represents a successful response with no usable, safe UA sample.
CREATE TABLE IF NOT EXISTS v2_entry_client_sample (
 user_id bigint PRIMARY KEY CHECK (user_id > 0),
 epoch bigint NOT NULL CHECK (epoch > 0),
 delivered_at bigint NOT NULL,
 completed_ns bigint NOT NULL,
 receipt_id bigint NOT NULL,
 channel text NOT NULL CHECK (channel IN ('subscription','app','provider','nodes')),
 user_agent text CHECK (octet_length(user_agent) <= 512)
);
CREATE INDEX IF NOT EXISTS entry_client_sample_retention ON v2_entry_client_sample(delivered_at);

-- Some bootstrap and schema-only fixtures create the user table later.
-- Install referential cleanup as soon as its unique account key exists.
DO $$
BEGIN
 IF EXISTS (
  SELECT 1 FROM pg_index i JOIN pg_attribute a ON a.attrelid=i.indrelid AND a.attnum=i.indkey[0]
   WHERE i.indrelid=to_regclass('v2_user') AND a.attname='id' AND i.indisunique
    AND i.indisvalid AND i.indimmediate AND i.indnkeyatts=1 AND i.indpred IS NULL
 ) AND NOT EXISTS (
  SELECT 1 FROM pg_constraint WHERE conrelid='v2_entry_client_sample'::regclass AND conname='entry_client_sample_user'
 ) THEN
  ALTER TABLE v2_entry_client_sample ADD CONSTRAINT entry_client_sample_user
   FOREIGN KEY (user_id) REFERENCES v2_user(id) ON DELETE CASCADE;
 END IF;
END $$;

-- The observation clock is independent of group properties. Recomputing it can
-- never edit a subscriber or invalidate an administrator's routing preview.
CREATE TABLE IF NOT EXISTS v2_entry_auto_checkpoint (
  group_id bigint PRIMARY KEY, address_id integer NOT NULL, generation bigint NOT NULL,
  scope_key text NOT NULL, from_at bigint NOT NULL DEFAULT 0, checked_at bigint NOT NULL,
  samples jsonb NOT NULL DEFAULT '[]', reason text NOT NULL DEFAULT ''
);
-- checked_at is the oldest probe report across required endpoints, not a
-- worker heartbeat. Keep both times so stale probes cannot look current.
ALTER TABLE v2_entry_auto_checkpoint ADD COLUMN IF NOT EXISTS evaluated_at bigint NOT NULL DEFAULT 0;
CREATE TABLE IF NOT EXISTS v2_entry_first_qualification (
  epoch bigint NOT NULL, user_id bigint NOT NULL, registered_at bigint NOT NULL,
  qualified_at bigint NOT NULL, PRIMARY KEY(epoch,user_id)
);
ALTER TABLE v2_entry_first_qualification ADD COLUMN IF NOT EXISTS plan_id bigint NOT NULL DEFAULT 0;
ALTER TABLE v2_entry_first_qualification ADD COLUMN IF NOT EXISTS expires_at bigint NOT NULL DEFAULT 0;
ALTER TABLE v2_entry_first_qualification ADD COLUMN IF NOT EXISTS cancelled boolean NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS entry_first_qual_time
  ON v2_entry_first_qualification(epoch,qualified_at,user_id);
CREATE INDEX IF NOT EXISTS entry_first_qual_user ON v2_entry_first_qualification(user_id);
-- One row per subscriber whose entitlement has been interrupted. The routing
-- relation itself is preserved, but past evidence cannot cross the boundary.
CREATE TABLE IF NOT EXISTS v2_entry_eligibility_cutoff (
  user_id bigint PRIMARY KEY,changed_at bigint NOT NULL
);
-- The existing entry_receipt_by_group index supports a bounded first receipt
-- lookup for each member. Avoid a second write-heavy copy of that index.
CREATE TABLE IF NOT EXISTS v2_entry_auto_evidence (
  change_id BIGINT PRIMARY KEY REFERENCES v2_entry_change(id),digest text NOT NULL,checked_at bigint NOT NULL,
  source_group bigint NOT NULL DEFAULT 0,failure_at bigint NOT NULL DEFAULT 0,
  isolated boolean NOT NULL DEFAULT false,role text NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS entry_auto_fault
  ON v2_entry_auto_evidence(source_group,failure_at DESC) WHERE failure_at>0 AND isolated;
ALTER TABLE v2_entry_routing ADD COLUMN IF NOT EXISTS auto_armed_at bigint NOT NULL DEFAULT 0;
ALTER TABLE v2_entry_routing ADD COLUMN IF NOT EXISTS auto_session bigint NOT NULL DEFAULT 0;
ALTER TABLE v2_entry_scope_policy ADD COLUMN IF NOT EXISTS auto_session bigint NOT NULL DEFAULT 0;
-- The pre-existing armed_at also moves when the newcomer destination changes.
-- A receiver edit alone does not interrupt monitoring in every other group.
ALTER TABLE v2_entry_scope_policy ADD COLUMN IF NOT EXISTS observation_armed_at bigint NOT NULL DEFAULT 0;

CREATE OR REPLACE FUNCTION arm_scoped_automation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_TABLE_NAME='v2_entry_routing' THEN
  IF (OLD.enabled, OLD.auto_enabled, OLD.epoch) IS DISTINCT FROM (NEW.enabled, NEW.auto_enabled, NEW.epoch) THEN
   NEW.auto_armed_at:=floor(extract(epoch FROM clock_timestamp()))::bigint;
   NEW.auto_session:=OLD.auto_session+1;
   DELETE FROM v2_entry_auto_checkpoint;
  END IF;
 ELSE
  IF TG_OP='INSERT' THEN
   NEW.auto_session:=1;
   NEW.observation_armed_at:=NEW.armed_at;
  ELSIF OLD.enabled IS DISTINCT FROM NEW.enabled OR
     (OLD.receive_group=NEW.receive_group AND OLD.armed_at IS DISTINCT FROM NEW.armed_at) THEN
   NEW.auto_session:=OLD.auto_session+1;
   NEW.observation_armed_at:=NEW.armed_at;
   DELETE FROM v2_entry_auto_checkpoint WHERE address_id=NEW.address_id;
  ELSE
   NEW.auto_session:=OLD.auto_session;
   NEW.observation_armed_at:=COALESCE(NULLIF(OLD.observation_armed_at,0),OLD.armed_at);
  END IF;
 END IF;
 RETURN NEW;
END $$;

-- A hold and release can happen within one second. Timestamp comparison alone
-- cannot tell this apart from uninterrupted observation. Invalidate only the
-- affected group, including when a policy is changed and changed back.
CREATE OR REPLACE FUNCTION reset_held_observation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_TABLE_NAME='v2_entry_maintenance' THEN
  IF TG_OP='DELETE' THEN
   DELETE FROM v2_entry_auto_checkpoint WHERE group_id=OLD.group_id;
  ELSE
   DELETE FROM v2_entry_auto_checkpoint WHERE group_id=NEW.group_id;
  END IF;
 ELSE
  DELETE FROM v2_entry_auto_checkpoint WHERE group_id=NEW.id;
 END IF;
 RETURN NULL;
END $$;

-- Only a real first activation is a reception event. A subsequent quota reset,
-- unban, plan change or renewal on the same account is never a second event.
CREATE OR REPLACE FUNCTION capture_first_entry_qualification() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE activated bigint; cutover bigint; cur_epoch bigint;
BEGIN
 IF TG_OP='UPDATE' AND COALESCE(OLD.plan_id,0)>0 THEN RETURN NULL; END IF;
 IF COALESCE(NEW.plan_id,0)<=0 OR COALESCE(NEW.banned,1)<>0 OR COALESCE(NEW.transfer_enable,0)<=0
    OR COALESCE(NEW.u,0)::numeric+COALESCE(NEW.d,0)>=NEW.transfer_enable THEN
   RETURN NULL;
 END IF;
 SELECT epoch,switched_at INTO cur_epoch,cutover FROM v2_entry_routing WHERE id=1 AND enabled;
 IF NOT FOUND OR COALESCE(NEW.created_at,0)<=cutover THEN RETURN NULL; END IF;
 activated:=floor(extract(epoch FROM clock_timestamp()))::bigint;
 IF NEW.created_at>activated OR (NEW.expired_at>0 AND NEW.expired_at<=activated) THEN RETURN NULL; END IF;
 INSERT INTO v2_entry_first_qualification(epoch,user_id,registered_at,qualified_at,plan_id,expires_at)
 VALUES(cur_epoch,NEW.id,NEW.created_at,activated,NEW.plan_id,COALESCE(NEW.expired_at,0)) ON CONFLICT DO NOTHING;
 RETURN NULL;
END $$;

CREATE OR REPLACE FUNCTION reset_entry_eligibility() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE at_time bigint:=floor(extract(epoch FROM clock_timestamp()))::bigint;
BEGIN
 IF TG_OP='DELETE' THEN
  DELETE FROM v2_entry_eligibility_cutoff WHERE user_id=OLD.id;
  DELETE FROM v2_entry_first_qualification WHERE user_id=OLD.id;
  RETURN NULL;
 END IF;
 IF TG_OP='UPDATE' AND (OLD.group_id,OLD.plan_id,OLD.banned) IS NOT DISTINCT FROM (NEW.group_id,NEW.plan_id,NEW.banned)
  AND (OLD.expired_at IS NULL OR OLD.expired_at<=0 OR OLD.expired_at>at_time)
  AND (NEW.expired_at IS NULL OR NEW.expired_at<=0 OR NEW.expired_at>at_time)
  AND (OLD.u::numeric+OLD.d<OLD.transfer_enable)=(NEW.u::numeric+NEW.d<NEW.transfer_enable)
 THEN RETURN NULL; END IF;
 IF NOT EXISTS(SELECT FROM v2_entry_routing WHERE id=1 AND enabled) THEN RETURN NULL; END IF;
 -- Since the reset trigger runs before the initial qualification trigger,
 -- only a pre-existing qualification can be revoked. A later unban in this
 -- same second must not turn a pending activation into an admission.
 UPDATE v2_entry_first_qualification SET cancelled=true WHERE user_id=NEW.id AND NOT cancelled;
 INSERT INTO v2_entry_eligibility_cutoff(user_id,changed_at) VALUES(NEW.id,at_time)
 ON CONFLICT(user_id) DO UPDATE SET changed_at=GREATEST(EXCLUDED.changed_at,v2_entry_eligibility_cutoff.changed_at);
 RETURN NULL;
END $$;

DO $$ BEGIN
 IF NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid='v2_entry_routing'::regclass AND tgname='entry_auto_session') THEN
  CREATE TRIGGER entry_auto_session BEFORE UPDATE OF enabled,auto_enabled,epoch ON v2_entry_routing
    FOR EACH ROW EXECUTE FUNCTION arm_scoped_automation();
 END IF;
 IF NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid='v2_entry_scope_policy'::regclass AND tgname='entry_auto_session') THEN
  CREATE TRIGGER entry_auto_session BEFORE INSERT OR UPDATE ON v2_entry_scope_policy
    FOR EACH ROW EXECUTE FUNCTION arm_scoped_automation();
 END IF;
 IF NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid='v2_entry_maintenance'::regclass AND tgname='entry_pause_observation') THEN
  CREATE TRIGGER entry_pause_observation AFTER INSERT OR DELETE ON v2_entry_maintenance
    FOR EACH ROW EXECUTE FUNCTION reset_held_observation();
 END IF;
 IF NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid='v2_dispatch_investigation_group'::regclass AND tgname='entry_reset_observation') THEN
  CREATE TRIGGER entry_reset_observation AFTER UPDATE OF address_id,active,policy,manual_only,lifecycle_role,generation,epoch_at
    ON v2_dispatch_investigation_group FOR EACH ROW WHEN (
     (OLD.address_id,OLD.active,OLD.policy,OLD.manual_only,OLD.lifecycle_role,OLD.generation,OLD.epoch_at)
     IS DISTINCT FROM
     (NEW.address_id,NEW.active,NEW.policy,NEW.manual_only,NEW.lifecycle_role,NEW.generation,NEW.epoch_at))
    EXECUTE FUNCTION reset_held_observation();
 END IF;
 IF (SELECT count(*) FROM pg_attribute WHERE attrelid=to_regclass('v2_user') AND NOT attisdropped
   AND attname IN ('id','created_at','plan_id','banned','transfer_enable','expired_at','u','d'))=8
   AND NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid=to_regclass('v2_user') AND tgname='entry_qualification') THEN
  CREATE TRIGGER entry_qualification AFTER INSERT OR UPDATE OF plan_id ON v2_user
    FOR EACH ROW EXECUTE FUNCTION capture_first_entry_qualification();
 END IF;
 IF (SELECT count(*) FROM pg_attribute WHERE attrelid=to_regclass('v2_user') AND NOT attisdropped
   AND attname IN ('id','group_id','plan_id','banned','transfer_enable','expired_at','u','d'))=8
   AND NOT EXISTS(SELECT FROM pg_trigger WHERE tgrelid=to_regclass('v2_user') AND tgname='entry_eligibility_reset') THEN
  -- No trigger function, queries or writes on an ordinary traffic counter change.
  CREATE TRIGGER entry_eligibility_reset AFTER UPDATE OF plan_id,group_id,banned,expired_at,transfer_enable,u,d ON v2_user
   FOR EACH ROW WHEN (
    (OLD.group_id,OLD.plan_id,OLD.banned,OLD.expired_at) IS DISTINCT FROM (NEW.group_id,NEW.plan_id,NEW.banned,NEW.expired_at)
    OR (OLD.u::numeric+OLD.d<OLD.transfer_enable) IS DISTINCT FROM (NEW.u::numeric+NEW.d<NEW.transfer_enable))
   EXECUTE FUNCTION reset_entry_eligibility();
  CREATE TRIGGER entry_eligibility_delete AFTER DELETE ON v2_user FOR EACH ROW EXECUTE FUNCTION reset_entry_eligibility();
 END IF;
END $$;
