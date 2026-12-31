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
