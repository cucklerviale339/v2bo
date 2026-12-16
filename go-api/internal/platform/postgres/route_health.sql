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
