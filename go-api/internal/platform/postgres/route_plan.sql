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
